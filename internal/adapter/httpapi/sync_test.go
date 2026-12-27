package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
