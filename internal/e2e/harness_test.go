// Package e2e_test proves the hard parts with the real pieces: the API router,
// the worker binary as separate processes, Postgres and the provided mock ERP.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/adapter/erp"
	"order-sync/internal/adapter/httpapi"
	"order-sync/internal/adapter/metrics"
	"order-sync/internal/adapter/postgres"
	"order-sync/internal/platform/telemetry"
	"order-sync/internal/testsupport"
	"order-sync/internal/usecase"
)

var workerBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "e2e")
	if err != nil {
		panic(err)
	}
	code := func() int {
		defer os.RemoveAll(dir)
		if os.Getenv("TEST_ERP_URL") != "" {
			workerBinary = filepath.Join(dir, "worker")
			build := exec.Command("go", "build", "-race", "-o", workerBinary, "order-sync/cmd/worker")
			build.Stdout, build.Stderr = os.Stdout, os.Stderr
			if err := build.Run(); err != nil {
				fmt.Println("build worker:", err)
				return 1
			}
		}
		return m.Run()
	}()
	os.Exit(code)
}

// system is one isolated database, an API in front of it and the mock ERP.
// The mock's mode is global, so these tests must not run in parallel.
type system struct {
	t     *testing.T
	pool  *pgxpool.Pool
	dbURL string
	erp   string
	api   string
}

// Traces are created, not exported: trace ids are what the tests look at.
var setupTracing = sync.OnceValue(func() error {
	_, err := telemetry.SetupTracing(context.Background(), "e2e")
	return err
})

func newSystem(t *testing.T) *system {
	t.Helper()
	return newSystemOn(t, testsupport.NewDB)
}

func newSystemOn(t *testing.T, database func(*testing.T) (*pgxpool.Pool, string)) *system {
	t.Helper()
	if err := setupTracing(); err != nil {
		t.Fatal(err)
	}
	erpURL := testsupport.Env(t, "TEST_ERP_URL")
	pool, dbURL := database(t)
	recorder := metrics.New(postgres.Queue{Pool: pool}.Stats, erp.Tenants())
	router := httpapi.NewRouter(usecase.Sync{
		Orders: postgres.Orders{Pool: pool}, Jobs: postgres.Jobs{Pool: pool}, Metrics: recorder,
	}, pool, recorder.Handler())
	api := httptest.NewServer(router)
	t.Cleanup(api.Close)

	s := &system{t: t, pool: pool, dbURL: dbURL, erp: erpURL, api: api.URL}
	s.control("reset", "")
	t.Cleanup(func() { s.control("reset", "") })
	return s
}

func (s *system) control(action, body string) {
	s.t.Helper()
	res, err := http.Post(s.erp+"/_control/"+action, "application/json", strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		s.t.Fatalf("mock %s: %d", action, res.StatusCode)
	}
}

type erpRequest struct {
	Outcome string          `json:"outcome"`
	Body    json.RawMessage `json:"body"`
}

// requests returns every call the ERP received for an order. Counting these,
// not just the mock's duplicates list, exposes a re-send even when the mock
// deduplicates it.
func (s *system) requests(orderID string) []erpRequest {
	s.t.Helper()
	res, err := http.Get(s.erp + "/_control/received?order_id=" + orderID)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Requests []erpRequest `json:"requests"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		s.t.Fatal(err)
	}
	return out.Requests
}

// submit presses "Confirm & Sync Order".
func (s *system) submit(orderID string) {
	s.t.Helper()
	res, err := http.Post(s.api+"/orders/"+orderID+"/sync", "application/json", nil)
	if err != nil {
		s.t.Error(err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(res.Body)
		s.t.Errorf("submit %s: %d %s", orderID, res.StatusCode, body)
	}
}

func (s *system) order(ids ...string) {
	s.t.Helper()
	for _, id := range ids {
		testsupport.AddOrder(s.t, s.pool, id)
		s.submit(id)
	}
}

func (s *system) status(orderID string) string {
	s.t.Helper()
	var status string
	if err := s.pool.QueryRow(s.t.Context(), `SELECT status FROM sync_jobs WHERE order_id = $1`, orderID).Scan(&status); err != nil {
		s.t.Fatal(err)
	}
	return status
}

func (s *system) eventually(what string, ok func() bool) {
	s.t.Helper()
	s.within(30*time.Second, what, ok)
}

func (s *system) within(limit time.Duration, what string, ok func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(limit); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (s *system) waitStatus(orderID, want string) {
	s.t.Helper()
	s.eventually(orderID+" to be "+want, func() bool { return s.status(orderID) == want })
}

// output collects a process's logs while it is still writing them.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

type worker struct {
	cmd    *exec.Cmd
	logs   *output
	exited chan error
	ended  bool
}

// startWorker runs the real binary. extra overrides the settings.
func (s *system) startWorker(extra ...string) *worker {
	s.t.Helper()
	return s.startBinary(workerBinary, extra...)
}

func (s *system) startBinary(binary string, extra ...string) *worker {
	s.t.Helper()
	w := &worker{cmd: exec.Command(binary), logs: &output{}, exited: make(chan error, 1)}
	w.cmd.Env = append([]string{
		"DATABASE_URL=" + s.dbURL, "ERP_BASE_URL=" + s.erp,
		"ERP_TIMEOUT=2s", "DRAIN_GRACE=3s", "LEASE=13s",
		"HTTP_ADDR=127.0.0.1:0", // a free port, several workers run at once
	}, extra...)
	w.cmd.Stdout, w.cmd.Stderr = w.logs, w.logs
	if err := w.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	go func() { w.exited <- w.cmd.Wait() }()
	// Signal handling is installed once it says it is ready.
	s.eventually("worker start", func() bool { return strings.Contains(w.logs.String(), `"msg":"ready"`) })

	s.t.Cleanup(func() {
		if !w.ended {
			w.stop(s.t)
		}
		if logs := w.logs.String(); strings.Contains(logs, "DATA RACE") || s.t.Failed() {
			s.t.Log(logs)
			if strings.Contains(logs, "DATA RACE") {
				s.t.Error("data race in worker")
			}
		}
	})
	return w
}

// stop sends SIGTERM, as a deploy does, and expects a clean exit.
func (w *worker) stop(t *testing.T) {
	t.Helper()
	w.ended = true
	if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Error(err)
		return
	}
	select {
	case err := <-w.exited:
		if err != nil {
			t.Errorf("worker exit: %v\n%s", err, w.logs)
		}
	case <-time.After(30 * time.Second):
		w.cmd.Process.Kill()
		t.Error("worker did not stop within the stop timeout")
	}
}

func (w *worker) kill(t *testing.T) {
	t.Helper()
	w.ended = true
	if err := w.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-w.exited
}

// metrics scrapes the worker.
func (w *worker) metrics(s *system) string {
	s.t.Helper()
	addr := regexp.MustCompile(`"addr":"([^"]+)"`).FindStringSubmatch(w.logs.String())
	if addr == nil {
		s.t.Fatal("worker did not log its address")
	}
	res, err := http.Get("http://" + addr[1] + "/metrics")
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(body)
}

func (s *system) apiMetrics() string {
	s.t.Helper()
	res, err := http.Get(s.api + "/metrics")
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(body)
}
