package erp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"order-sync/internal/domain"
)

// The example order from the exercise: 18.50 x 0.90 x 10 = 16650 cents.
const items = `"items":[
	{"sku":"MILO","qty":10,"unit_price":18.5,"discount_percent":10},
	{"sku":"NESTUM","qty":5,"unit_price":12.0,"discount_percent":0}]`

func claim(tenant, customer string) domain.Claim {
	return domain.Claim{OrderID: "ord_1", TenantID: tenant, Payload: []byte(
		`{"order_id":"ord_1","currency":"MYR","customer":` + customer + `,` + items + `}`)}
}

func TestMapping(t *testing.T) {
	var path, header, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, header, body = r.URL.Path, r.Header.Get("X-Order-Id"), string(b)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"erp_reference":"ERP-1"}`)
	}))
	defer srv.Close()
	client := NewClient(srv.URL, time.Second, 1)

	for _, tc := range []struct{ tenant, customer, path, body string }{
		{"tenant_alpha", `{"external_ref":"CUST-882","phone":"+60 1"}`, "/api/v1/sap-adapter/orders",
			`{"order_id":"ord_1","Customer_ID":"CUST-882","currency":"MYR","items":[{"sku":"MILO","qty":10,"line_total_cents":16650},{"sku":"NESTUM","qty":5,"line_total_cents":6000}],"total_cents":22650}`},
		{"tenant_alpha", `{"phone":"+60 12 345"}`, "/api/v1/sap-adapter/orders",
			`{"order_id":"ord_1","Customer_ID":"6012345","currency":"MYR","items":[{"sku":"MILO","qty":10,"line_total_cents":16650},{"sku":"NESTUM","qty":5,"line_total_cents":6000}],"total_cents":22650}`},
		{"tenant_beta", `{"external_ref":"CUST-882"}`, "/api/v2/odoo-adapter/sales-order",
			`{"order_id":"ord_1","partner_id":882,"currency":"MYR","order_lines":[{"sku":"MILO","qty":10,"price_subtotal_cents":16650},{"sku":"NESTUM","qty":5,"price_subtotal_cents":6000}],"amount_untaxed_cents":22650,"amount_tax_cents":1812,"amount_total_cents":24462}`},
	} {
		if _, err := client.Send(context.Background(), claim(tc.tenant, tc.customer)); err != nil {
			t.Fatalf("%s: %v", tc.tenant, err)
		}
		if path != tc.path || header != "ord_1" || body != tc.body {
			t.Errorf("%s: got %s %s\n%s", tc.tenant, path, header, body)
		}
	}
}

func TestBadOrdersNeverReachTheERP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the ERP was called")
	}))
	defer srv.Close()
	client := NewClient(srv.URL, time.Second, 1)

	for name, c := range map[string]domain.Claim{
		"beta without number":    claim("tenant_beta", `{"external_ref":"CUST-ABC"}`),
		"beta ambiguous number":  claim("tenant_beta", `{"external_ref":"CUST-8-82"}`),
		"alpha without customer": claim("tenant_alpha", `{}`),
		"unknown tenant":         claim("tenant_gamma", `{}`),
	} {
		_, err := client.Send(context.Background(), c)
		var failure *domain.DispatchError
		if !errors.As(err, &failure) || !failure.Permanent {
			t.Errorf("%s: got %v, want permanent", name, err)
		}
	}
}

func TestWhichFailuresAreRetried(t *testing.T) {
	for _, tc := range []struct {
		status    int // 0 drops the connection
		body      string
		permanent bool
	}{
		{0, "", false}, {500, "", false}, {503, "", false}, {429, "", false}, {408, "", false},
		{401, "", false}, {403, "", false}, {404, "", false},
		{302, "", false}, {405, "", false}, {425, "", false},
		{400, "", true}, {409, "", true}, {422, "", true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.status == 0 {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}))
		_, err := NewClient(srv.URL, time.Second, 1).Send(context.Background(), claim("tenant_alpha", `{"external_ref":"C-1"}`))
		srv.Close()
		var failure *domain.DispatchError
		if !errors.As(err, &failure) || failure.Permanent != tc.permanent {
			t.Errorf("status %d: got %v, want permanent=%v", tc.status, err, tc.permanent)
		}
	}
}

func TestAnySuccessStatusMeansBooked(t *testing.T) {
	for _, body := range []string{"", "<html>ok</html>"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, body)
		}))
		answer, err := NewClient(srv.URL, time.Second, 1).Send(context.Background(), claim("tenant_alpha", `{"external_ref":"C-1"}`))
		srv.Close()
		if err != nil || answer != nil {
			t.Errorf("body %q: got %q, %v", body, answer, err)
		}
	}
}

// 5 cents less 10% is 4.5 a unit. The line rounds once (45), not per unit (50).
func TestDiscountIsRoundedPerLine(t *testing.T) {
	_, body, err := alpha{}.Build(domain.Order{
		Customer: domain.Customer{ExternalRef: "C-1"},
		Items:    []domain.Item{{SKU: "A", Qty: 10, UnitPrice: "0.05", DiscountPercent: "10"}},
	})
	if err != nil || body.(alphaOrder).Total != 45 {
		t.Fatalf("got %+v, %v; want total 45", body, err)
	}
}

// SST is computed once on the header total. Per line, two lines of 0.19 would
// pay 2 + 2 cents; on the total of 38 cents it is 3.
func TestSSTIsNotRoundedPerLine(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()

	c := claim("tenant_beta", `{"external_ref":"CUST-1"}`)
	c.Payload = []byte(`{"order_id":"ord_1","tenant_id":"tenant_beta","currency":"MYR","customer":{"external_ref":"CUST-1"},
		"items":[{"sku":"A","qty":1,"unit_price":0.19},{"sku":"B","qty":1,"unit_price":0.19}]}`)
	if _, err := NewClient(srv.URL, time.Second, 1).Send(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"amount_tax_cents":3,"amount_total_cents":41`) {
		t.Errorf("sent %s", body)
	}
}

// A replay may skip the look in the ERP only when the ERP clearly has nothing.
func TestWhichFailuresLeaveTheOutcomeUnknown(t *testing.T) {
	send := func(url string) bool {
		t.Helper()
		_, err := NewClient(url, 100*time.Millisecond, 1).Send(context.Background(), claim("tenant_alpha", `{"external_ref":"C-1"}`))
		var failure *domain.DispatchError
		if !errors.As(err, &failure) {
			t.Fatalf("got %v", err)
		}
		return failure.OutcomeUnknown
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		unknown bool
	}{
		"500":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, false},
		"503":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, false},
		"400":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(400) }, false},
		"502":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }, true},
		"501":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(501) }, false},
		"524":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(524) }, true}, // Cloudflare gave up waiting
		"409":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(409) }, true}, // it may have the order
		"504":         {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(504) }, true},
		"dropped":     {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, true},
		"late answer": {func(http.ResponseWriter, *http.Request) { time.Sleep(200 * time.Millisecond) }, true},
	} {
		srv := httptest.NewServer(tc.handler)
		if got := send(srv.URL); got != tc.unknown {
			t.Errorf("%s: unknown = %v, want %v", name, got, tc.unknown)
		}
		srv.Close()
	}
	closed := httptest.NewServer(nil)
	closed.Close()
	if send(closed.URL) {
		t.Error("connection refused: nothing was sent")
	}

	// A host that takes the connection and then goes silent, before TLS is up.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	if send("https://" + silent.Addr().String()) {
		t.Error("no TLS connection: nothing was sent")
	}
}
