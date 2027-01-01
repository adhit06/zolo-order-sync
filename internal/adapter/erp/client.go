package erp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"order-sync/internal/domain"
)

const maxResponse = 1 << 20

// Client implements usecase.ERP.
type Client struct {
	baseURL string
	http    *http.Client
}

// maxInFlight is the caller's concurrency: that many connections are kept open.
func NewClient(baseURL string, timeout time.Duration, maxInFlight int) Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = maxInFlight // the default is 2
	return Client{baseURL: baseURL, http: &http.Client{
		Timeout: timeout,
		// A span per ERP call, and the traceparent header towards the ERP.
		Transport: otelhttp.NewTransport(transport),
		// A redirected POST can turn into a GET, which would look like success.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func permanent(public string, detail error) error {
	return &domain.DispatchError{Permanent: true, Public: public, Detail: detail}
}

func transient(public string, detail error) error {
	return &domain.DispatchError{Public: public, Detail: detail}
}

// Send posts the order and returns the ERP's JSON answer.
func (c Client) Send(ctx context.Context, claim domain.Claim) ([]byte, error) {
	req, err := c.newRequest(ctx, claim)
	if err != nil {
		return nil, err
	}
	// Without a connection (refused, silent host, DNS, TLS) nothing was sent. Any
	// later transport error says nothing about whether the ERP booked the order.
	var connected atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}))
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &domain.DispatchError{Public: "the ERP could not be reached", Detail: err, OutcomeUnknown: connected.Load()}
	}
	defer res.Body.Close()
	answer, readErr := io.ReadAll(io.LimitReader(res.Body, maxResponse))

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, rejection(res.StatusCode, answer)
	}
	// The ERP has the order. Sending it again because we cannot read the
	// answer would book it twice.
	if readErr != nil || !json.Valid(answer) {
		slog.WarnContext(ctx, "ERP accepted the order but its answer is unreadable",
			"order_id", claim.OrderID, "status", res.StatusCode, "error", readErr)
		return nil, nil
	}
	return answer, nil
}

// newRequest maps the order to its tenant's request. Its errors mean that the
// ERP was not called.
func (c Client) newRequest(ctx context.Context, claim domain.Claim) (*http.Request, error) {
	adapter, ok := adapters[claim.TenantID]
	if !ok {
		return nil, permanent("this customer has no ERP connection", fmt.Errorf("unknown tenant %q", claim.TenantID))
	}
	var order domain.Order
	if err := json.Unmarshal(claim.Payload, &order); err != nil {
		return nil, permanent("order data is malformed", err)
	}
	if err := order.Validate(); err != nil {
		return nil, permanent(err.Error(), err)
	}
	path, body, err := adapter.Build(order)
	if err != nil {
		return nil, permanent(err.Error(), err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, permanent("order data is malformed", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(encoded))
	if err != nil {
		return nil, transient("the ERP is not configured correctly", err)
	}
	req.Header.Set("Content-Type", "application/json")
	// The same on every attempt, so the ERP can recognise a repeat.
	req.Header.Set("X-Order-Id", claim.OrderID)
	return req, nil
}

// rejection decides whether an answer other than 2xx is worth a retry.
func rejection(code int, answer []byte) error {
	detail := fmt.Errorf("ERP answered %d: %.500s", code, answer)
	switch {
	// Wrong credentials or address (including a redirect): our configuration,
	// not the order. Once it is fixed the same order succeeds.
	case code < http.StatusBadRequest, code == http.StatusUnauthorized, code == http.StatusForbidden,
		code == http.StatusNotFound, code == http.StatusMethodNotAllowed:
		return transient("the ERP is not accepting requests", detail)
	// The ERP's own word that it did not book the order.
	case code == http.StatusRequestTimeout, code == http.StatusTooEarly, code == http.StatusTooManyRequests,
		code == http.StatusInternalServerError, code == http.StatusNotImplemented, code == http.StatusServiceUnavailable:
		return transient("the ERP is having problems", detail)
	// Mostly a proxy that gave up on the ERP behind it, which may still have
	// booked the order.
	case code >= 500:
		return &domain.DispatchError{Public: "the ERP is having problems", Detail: detail, OutcomeUnknown: true}
	// A conflict can mean that it has the order already.
	case code == http.StatusConflict:
		return &domain.DispatchError{Permanent: true, Public: "the ERP rejected the order", Detail: detail, OutcomeUnknown: true}
	default:
		return permanent("the ERP rejected the order", detail)
	}
}
