package postgres_test

import (
	"testing"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/testsupport"
)

func TestLateOrders(t *testing.T) {
	pool, _ := testsupport.NewDB(t)
	for _, tc := range []struct {
		name, status, submitted, changed string // both are ages
		replayed                         bool
		due, late                        int
	}{
		{"in time", "succeeded", "6m", "5m50s", false, 1, 0},
		{"just in time", "succeeded", "9m", "4m1s", false, 1, 0},
		{"too late", "succeeded", "9m", "3m", false, 1, 1},
		{"waiting", "pending", "6m", "6m", false, 1, 1},
		{"in flight", "in_flight", "6m", "1s", false, 1, 1},
		{"dead", "dead", "6m", "5m30s", false, 1, 1},
		{"rejected", "failed", "6m", "5m59s", false, 1, 1},
		{"still has time", "pending", "4m", "4m", false, 0, 0},
		{"counted before", "dead", "11m", "6m", false, 0, 0},
		{"replayed and booked", "succeeded", "9m", "1m", true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testsupport.AddOrder(t, pool, tc.name)
			if _, err := pool.Exec(t.Context(), `DELETE FROM sync_jobs`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `
				INSERT INTO sync_jobs (order_id, tenant_id, payload, status, max_attempts, created_at, updated_at, replayed_at, lease_token, lease_until)
				SELECT order_id, tenant_id, payload, $2, 3, now() - $3::interval, now() - $4::interval,
					CASE WHEN $5 THEN now() - interval '2 minutes' END,
					CASE WHEN $2 = 'in_flight' THEN gen_random_uuid() END, CASE WHEN $2 = 'in_flight' THEN now() + interval '1 minute' END
				FROM orders WHERE order_id = $1`, tc.name, tc.status, tc.submitted, tc.changed, tc.replayed); err != nil {
				t.Fatal(err)
			}
			s, err := postgres.Queue{Pool: pool}.Stats(t.Context())
			if err != nil || s.Due != tc.due || s.Late != tc.late {
				t.Errorf("due %d, late %d, %v; want %d and %d", s.Due, s.Late, err, tc.due, tc.late)
			}
		})
	}
}
