# Slices

How the work is divided, what is done and what comes next. The original table was lost with a
laptop. Slices 1-8 are restored from the commits and `AI_USAGE.md`; **slices 9-13 are a new
breakdown** of what the exercise still asks for, and may differ from the original plan.

| Slice | What it is about | Exercise | Commits | Status |
|---|---|---|---|---|
| 1 | Skeleton: API and worker processes, schema, migrations that survive two replicas starting together, compose, mock ERP | Parts 1, 2 | `f025883` | Done |
| 2 | API: submit an order and poll its state, idempotent enqueue, validation, liveness and readiness | Parts 1, 2 | `d8849df` | Done |
| 3 | Worker: claiming, leases with fencing, retries, dead letters, SIGTERM drain, one adapter per tenant | Part 1 | `5fe5ca5` | Done |
| 4 | End-to-end tests of the concurrency and failure guarantees | Deliverables | `2228689` | Done |
| 5 | Observability: one trace per order, JSON logs with `trace_id`, Prometheus metrics | Part 2 | `d9ad389` | Done |
| 6 | OpenTofu for ECS, RDS, ALB, IAM and secrets, with tests; password rotation without a redeploy | 3a | `6eac19b`, `5f4ed90` | Done |
| 7 | CI/CD: checks, one image build, scan, promotion by digest | 3d | `f5c5110` | Done, production approval not switched on |
| 8 | Online migration under load, backfill, claim query plan | 3b, 3c | `27a57f7` | Done, explanation in DECISIONS.md open |
| - | Clean-up, audit and independent review of slices 1-8 | | `0a6f4ad` onwards | Done |
| 9 | Ops CLI: `queue-stats`, `inspect`, guarded `replay` and `mark-synced`, and a task definition to run it on AWS | 3g | `0004_replay.sql`, `cmd/opsctl/` | Done |
| 10 | SLO, burn-rate alert as code, Prometheus in compose, `RUNBOOK.md` | 3e | `ops/prometheus/`, `0005_created_index.sql` | Done, proven locally only |
| 11 | `make chaos` and `GAMEDAY.md` | 3f | `ops/chaos/` | Done |
| 12 | `DECISIONS.md` | Deliverables | | Next, headings only |
| 13 | `README.md` with screenshots, `ROADMAP.md`, production approval, final check | General instructions, 3d | | Open |

The order matters: the game day (11) uses the ops CLI (9), the alert and the runbook (10), and
`DECISIONS.md` (12) reports what it found. The MCP server, a stretch goal, is proposed as a cut.

## Where to find slices 1-11

1. `cmd/`, `internal/adapter/postgres/migrate.go` (advisory lock), `migrations/0001_init.sql`, `compose.yaml`
2. `internal/adapter/httpapi/`, `internal/usecase/enqueue.go`, `internal/adapter/postgres/jobs.go` (`UNIQUE (order_id)`)
3. `internal/adapter/postgres/queue.go` (`SKIP LOCKED`, lease token), `internal/usecase/worker.go`, `internal/usecase/dispatch.go`, `internal/adapter/erp/`, `internal/domain/money.go`
4. `internal/e2e/`, `internal/testsupport/`
5. `internal/platform/telemetry/` (traces, logs), `internal/adapter/metrics/`
6. `infra/`, `internal/adapter/secrets/`
7. `.github/workflows/ci.yml`
8. `migrations/0002` and `0003`, `internal/adapter/postgres/backfill.go`, `internal/e2e/migrate_load_test.go`, `docs/explain-claim.txt`
9. `cmd/opsctl/`, `internal/usecase/ops.go`, `internal/domain/ops.go`, `internal/adapter/postgres/ops.go`, `migrations/0004`, `module "ops"` in `infra/services.tf`
10. `ops/prometheus/` (rules and made-up incidents), `internal/adapter/postgres/stats.go`, `internal/adapter/metrics/`, `RUNBOOK.md`
11. `ops/chaos/`, `GAMEDAY.md`, the "chaos" step in `ci.yml`

## Found on the way, to handle later

- **12:** to explain, from the game day: no circuit breaker, so an ERP that is down gets ever more
  calls; a total outage pages after about 16 minutes, and one of 10 minutes does not page at all.
- **12:** to explain: nothing scrapes `/metrics` or receives traces on AWS, so the alert is proven
  locally only; no Alertmanager delivers the page; no ticket for a slow burn over days.
- **12:** to explain: rejected orders count as late, so bad order data from a customer can page.
- **12:** to explain: an automatic retry relies on the ERP recognising the order id, a replay does
  not. It asks the operator to look in the ERP when an attempt ended without an answer. A `500` or
  `503` counts as "not booked", which is an assumption about the ERP.
- **12:** to explain: tenants share one queue, so a hanging ERP of one delays the others.
- **12:** to explain: do not replay while a release is rolling out. Workers from before migration
  0004 do not record an unknown outcome.
- **12:** to explain: after `kill -9` or a timeout the order is sent again, and only the ERP's
  deduplication prevents a second booking; a `409` is treated as a permanent failure; the API has no
  authentication of its own; the application logs in as the RDS master user; `sslmode=require` does
  not verify the server certificate.
