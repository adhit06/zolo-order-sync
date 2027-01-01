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
| - | Clean-up and audit of slices 1-8 | | `0a6f4ad` onwards | Done |
| 9 | Ops CLI: `queue-stats`, `inspect`, guarded `replay`, and a way to run it on AWS | 3g | | Next |
| 10 | SLO, burn-rate alert as code, Prometheus in compose, `RUNBOOK.md` | 3e | | Open |
| 11 | `make chaos` and `GAMEDAY.md` | 3f | | Open |
| 12 | `DECISIONS.md` | Deliverables | | Open, headings only |
| 13 | `README.md` with screenshots, `ROADMAP.md`, production approval, final check | General instructions, 3d | | Open |

The order matters: the game day (11) uses the ops CLI (9), the alert and the runbook (10), and
`DECISIONS.md` (12) reports what it found. The MCP server, a stretch goal, is proposed as a cut.

## Where to find slices 1-8

1. `cmd/`, `internal/adapter/postgres/migrate.go` (advisory lock), `migrations/0001_init.sql`, `compose.yaml`
2. `internal/adapter/httpapi/`, `internal/usecase/enqueue.go`, `internal/adapter/postgres/jobs.go` (`UNIQUE (order_id)`)
3. `internal/adapter/postgres/queue.go` (`SKIP LOCKED`, lease token), `internal/usecase/worker.go`, `internal/usecase/dispatch.go`, `internal/adapter/erp/`, `internal/domain/money.go`
4. `internal/e2e/`, `internal/testsupport/`
5. `internal/platform/telemetry/` (traces, logs), `internal/adapter/metrics/`
6. `infra/`, `internal/adapter/secrets/`
7. `.github/workflows/ci.yml`
8. `migrations/0002` and `0003`, `internal/adapter/postgres/backfill.go`, `internal/e2e/migrate_load_test.go`, `docs/explain-claim.txt`

## Found in the audit, to handle later

- **9:** `opsctl` cannot be run on AWS yet. The image has no shell, and ECS `run-task` can override a
  command but not an entry point, so it needs its own task definition.
- **9:** the age of the oldest job counts from `created_at`. A replayed old order would look like a
  stalled queue at once, and could page someone.
- **10:** nothing scrapes `/metrics` on AWS, so a Prometheus alert is proven locally only.
- **12:** to explain: after `kill -9` or a timeout the order is sent again, and only the ERP's
  deduplication prevents a second booking; a `409` is treated as a permanent failure; the API has no
  authentication of its own; the application logs in as the RDS master user; `sslmode=require` does
  not verify the server certificate.
