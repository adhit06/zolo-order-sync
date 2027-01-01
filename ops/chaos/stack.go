package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/adapter/postgres"
)

// stack is the running system, reached the way compose publishes it.
type stack struct {
	db            *pgxpool.Pool
	api, erp, prm string
	compose       []string // "docker compose"
	prefix        string   // of this run's order ids
	accepted      atomic.Int64
	refused       atomic.Int64
}

func connect(ctx context.Context) (*stack, error) {
	s := &stack{
		api:     cmp.Or(os.Getenv("API_URL"), "http://127.0.0.1:8080"),
		erp:     cmp.Or(os.Getenv("TEST_ERP_URL"), "http://127.0.0.1:8081"),
		prm:     cmp.Or(os.Getenv("PROMETHEUS_URL"), "http://127.0.0.1:9090"),
		compose: strings.Fields(cmp.Or(os.Getenv("COMPOSE"), "docker compose")),
		prefix:  fmt.Sprintf("chaos_%d_", began.Unix()),
	}
	var err error
	s.db, err = postgres.NewPool(ctx, os.Getenv("TEST_DATABASE_URL"), nil)
	return s, err
}

// command runs docker, or whatever COMPOSE starts with.
func (s *stack) command(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *stack) engine(ctx context.Context, args ...string) (string, error) {
	return s.command(ctx, append([]string{s.compose[0]}, args...)...)
}

func (s *stack) workers(ctx context.Context) ([]string, error) {
	out, err := s.command(ctx, slices.Concat(s.compose, []string{"ps", "-q", "worker"})...)
	return strings.Fields(out), err
}

// stream submits orders, as a shop would, until ctx ends.
func (s *stack) stream(ctx context.Context) {
	tick := time.NewTicker(*pace)
	defer tick.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// An order that is begun is finished: the verdict counts on it.
		if err := s.submit(context.WithoutCancel(ctx), fmt.Sprintf("%s%d", s.prefix, n)); err != nil {
			s.refused.Add(1)
			say("   order refused: %v", err)
			continue
		}
		s.accepted.Add(1)
	}
}

func (s *stack) submit(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO orders (order_id, tenant_id, confirmed_at, payload)
		VALUES ($1, 'tenant_alpha', now(), jsonb_build_object(
			'order_id', $1::text, 'tenant_id', 'tenant_alpha', 'currency', 'MYR',
			'customer', jsonb_build_object('external_ref', 'CUST-1'),
			'items', jsonb_build_array(jsonb_build_object('sku', 'A', 'qty', 1, 'unit_price', 1))))`, id)
	if err != nil {
		return err
	}
	return call(ctx, http.MethodPost, s.api+"/orders/"+id+"/sync", "", nil)
}

func (s *stack) setERP(ctx context.Context, mode string, delay time.Duration) error {
	return call(ctx, http.MethodPost, s.erp+"/_control/mode", fmt.Sprintf(`{"mode":%q,"delay_ms":%d}`, mode, delay.Milliseconds()), nil)
}

// call expects a 2xx answer, and decodes it into out unless that is nil.
func call(ctx context.Context, method, url, body string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s", method, url, res.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

const unfinished = `status IN ('pending', 'in_flight') AND starts_with(order_id, $1)`

// settle waits until no order older than age is still on its way.
func (s *stack) settle(ctx context.Context, age time.Duration) error {
	return wait(ctx, settleTimeout, "orders to finish", func() (bool, error) {
		var n int
		err := s.db.QueryRow(ctx, `SELECT count(*) FROM sync_jobs WHERE `+unfinished+` AND created_at <= now() - $2::interval`, s.prefix, age).Scan(&n)
		return n == 0, err
	})
}

// killBusyWorker returns the orders that were cut off.
func (s *stack) killBusyWorker(ctx context.Context) (orders []string, err error) {
	var owner string
	err = wait(ctx, 30*time.Second, "a worker that is sending", func() (bool, error) {
		// Just begun: the slow ERP leaves time to hit it.
		err := s.db.QueryRow(ctx, `SELECT lease_owner FROM sync_jobs WHERE `+unfinished+`
			AND status = 'in_flight' AND updated_at > now() - interval '0.5 s' LIMIT 1`, s.prefix).Scan(&owner)
		if err == pgx.ErrNoRows {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	// The owner is <host name>/<pid>, and a container's host name is its short id.
	container, _, _ := strings.Cut(owner, "/")
	if _, err := s.engine(ctx, "kill", "--signal", "KILL", container); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT order_id FROM sync_jobs WHERE `+unfinished+` AND lease_owner = $2 ORDER BY id`, s.prefix, owner)
	if err != nil {
		return nil, err
	}
	orders, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err == nil && len(orders) == 0 {
		err = fmt.Errorf("%s was not sending anything when it was killed", owner)
	}
	return orders, err
}

func (s *stack) finished(ctx context.Context, orders []string) error {
	return wait(ctx, 2*time.Minute, "the killed worker's orders", func() (bool, error) {
		var n int
		err := s.db.QueryRow(ctx, `SELECT count(*) FROM sync_jobs WHERE order_id = ANY($1) AND status = 'succeeded'`, orders).Scan(&n)
		return n == len(orders), err
	})
}

// replaceWorkers is what ECS does on its own when a task dies.
func (s *stack) replaceWorkers(ctx context.Context, workers []string) error {
	if _, err := s.command(ctx, slices.Concat(s.compose, []string{"up", "-d", "--no-deps", "--no-recreate", "worker"})...); err != nil {
		return err
	}
	for _, id := range workers {
		if err := s.healthy(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// restart sends SIGTERM and allows the stop_grace_period of the compose file.
func (s *stack) restart(ctx context.Context, id string) error {
	if _, err := s.engine(ctx, "restart", id); err != nil {
		return err
	}
	return s.healthy(ctx, id)
}

func (s *stack) healthy(ctx context.Context, id string) error {
	return wait(ctx, time.Minute, "worker "+id+" to be healthy", func() (bool, error) {
		out, err := s.engine(ctx, "inspect", "--format", "{{.State.Health.Status}}", id)
		return out == "healthy", err
	})
}

// watch reports the queue every 30 seconds, and alerts as they come and go.
func (s *stack) watch(ctx context.Context) {
	firing := map[string]bool{}
	for n := 0; ; n++ {
		var answer struct {
			Data struct {
				Alerts []struct {
					State  string            `json:"state"`
					Labels map[string]string `json:"labels"`
				} `json:"alerts"`
			} `json:"data"`
		}
		if err := call(ctx, http.MethodGet, s.prm+"/api/v1/alerts", "", &answer); err == nil {
			now := map[string]bool{}
			for _, a := range answer.Data.Alerts {
				if name := a.Labels["alertname"]; a.State == "firing" {
					now[name] = true
					if !firing[name] {
						say("   ALERT %s fires", name)
					}
				}
			}
			for name := range firing {
				if !now[name] {
					say("   alert %s is over", name)
				}
			}
			firing = now
		}
		if n%6 == 0 {
			if q, err := (postgres.Queue{Pool: s.db}).Stats(ctx); err == nil {
				say("   queue: %d pending, %d in flight, %d dead, oldest %s, late %d of %d",
					q.Jobs["pending"], q.Jobs["in_flight"], q.Jobs["dead"], q.OldestAge.Round(time.Second), q.Late, q.Due)
			}
		}
		if sleep(ctx, 5*time.Second) != nil {
			return
		}
	}
}
