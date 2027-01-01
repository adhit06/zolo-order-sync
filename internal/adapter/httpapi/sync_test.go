package httpapi_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"order-sync/internal/adapter/httpapi"
	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

type brokenDB struct{}

func (brokenDB) Get(context.Context, string) (domain.Job, error) {
	return domain.Job{}, errors.New("dial tcp 10.0.0.1:5432: password authentication failed")
}
func (brokenDB) Enqueue(context.Context, domain.OrderRecord) (bool, error) { return false, nil }
func (brokenDB) Ping(context.Context) error                                { return errors.New("pool exhausted") }

func TestInternalErrorsAreHiddenAndReadinessFails(t *testing.T) {
	router := httpapi.NewRouter(usecase.Sync{Jobs: brokenDB{}}, brokenDB{}, nil)
	call := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}

	rec := call(http.MethodGet, "/orders/x/sync")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "password") {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
	if code := call(http.MethodGet, "/readyz").Code; code != http.StatusServiceUnavailable {
		t.Errorf("readyz = %d, want 503", code)
	}
	if code := call(http.MethodGet, "/healthz").Code; code != http.StatusOK {
		t.Errorf("healthz = %d, want 200", code)
	}
}

type badOrder struct{}

func (badOrder) Get(context.Context, string) (domain.OrderRecord, error) {
	now := time.Now()
	return domain.OrderRecord{ID: "x", ConfirmedAt: &now,
		Payload: []byte(`{"order_id":"x","currency":"MYR","items":[]}`)}, nil
}

type noJobs struct{ brokenDB }

func (noJobs) Get(context.Context, string) (domain.Job, error) {
	return domain.Job{}, domain.ErrJobNotFound
}

func TestInvalidOrderIsUnprocessable(t *testing.T) {
	router := httpapi.NewRouter(usecase.Sync{Orders: badOrder{}, Jobs: noJobs{}}, brokenDB{}, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/orders/x/sync", nil))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no items") {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// The repositories are nil: reaching them would panic into a 500.
// The runbook looks here for orders that were never accepted.
func TestRefusedOrdersAreLoggedWithTheirID(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))

	router := httpapi.NewRouter(usecase.Sync{Orders: badOrder{}, Jobs: noJobs{}}, brokenDB{}, nil)
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/orders/shop%3A1/sync", nil))
	if line := log.String(); !strings.Contains(line, `"order_id":"shop:1"`) || !strings.Contains(line, `"status":422`) {
		t.Errorf("logged %s", line)
	}
}

func TestUnusableOrderIDIsNotFound(t *testing.T) {
	router := httpapi.NewRouter(usecase.Sync{}, brokenDB{}, nil)
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		for _, id := range []string{"a%00b", "%ff"} {
			req := httptest.NewRequest(method, "/orders/x/sync", nil)
			// Echo routes on RawPath and leaves it encoded, so set the decoded form.
			decoded, err := url.PathUnescape(id)
			if err != nil {
				t.Fatal(err)
			}
			req.URL.Path, req.URL.RawPath = "/orders/"+decoded+"/sync", ""
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d %s", method, id, rec.Code, rec.Body)
			}
		}
	}
}

type knownJob string

func (k knownJob) Get(_ context.Context, id string) (domain.Job, error) {
	if id != string(k) {
		return domain.Job{}, domain.ErrJobNotFound
	}
	return domain.Job{OrderID: id, Status: domain.StatusPending}, nil
}
func (knownJob) Enqueue(context.Context, domain.OrderRecord) (bool, error) { return false, nil }

// Clients escape ids: encodeURIComponent("shop:1/2") is "shop%3A1%2F2".
func TestEscapedOrderIDIsDecodedOnce(t *testing.T) {
	for path, id := range map[string]string{"shop%3A1%2F2": "shop:1/2", "100%25": "100%", "a%2525%2F": "a%25/", "ord_1": "ord_1"} {
		router := httpapi.NewRouter(usecase.Sync{Jobs: knownJob(id)}, brokenDB{}, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/"+path+"/sync", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}
