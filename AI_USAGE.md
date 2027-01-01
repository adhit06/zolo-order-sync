# AI usage

Notes are added per slice while working, not reconstructed at the end.

## Planning
- Claude (desktop chat) drafted a first design; Claude Code checked it against the exercise README.
- Errors found in that draft: a poison job that kills its worker would loop forever; an
  `erp_reference` check cannot prevent duplicates after a timeout; `erp_reference` was already in
  the first migration, leaving nothing to migrate online.

## Slice 1: skeleton, migrations, compose
- Claude Code wrote the code and added MOCK_DEDUP to the mock ERP.
- Checked: go vet, go build, API plus two workers starting together on a temporary Postgres.
- Verified later with podman: compose up from a clean copy (API, 2 workers), 12 mock ERP tests on Node 24.
- Review pass fixed: API stop grace period, ports bound to localhost, HTTP server timeouts, request log, mock dedup docs and tests.
- Restructured into a lean clean architecture (adapter, platform; domain and usecase arrive with slice 2).

## Slice 2: API
- Claude Code wrote domain, use cases, Postgres repositories, Echo handlers, seed data and tests.
- Checked: go test -race against Postgres (20 concurrent inserts create one job), curl through
  compose for 202, 404, 409, readiness 503 with the database stopped.
- Not yet checked over HTTP: 422 (covered by unit tests on validation only).
- A second review (separate agent) found: integration tests shared the live queue database, no
  request deadline, payload tenant not checked against the row, unbounded startup wait, and no
  database constraint tying status to the lease. Fixed before the worker.

## Slice 3: worker
- Claude Code wrote claiming, leases, reaper, backoff, drain, tenant adapters and tests.
- The first version of one test had a data race (shared variables across subtests); the race
  detector caught it.
- The earlier draft design rounded the discounted unit price before multiplying by quantity;
  replaced by rounding the line total once.
- Checked: go test -race, and through compose: error_500, validation_400, refuse, slow past the
  client timeout, SIGTERM mid-dispatch, kill -9 mid-dispatch.
- The timeout and kill -9 cases rely on the mock's deduplication (MOCK_DEDUP=on).
- A second review found: an unreadable 2xx was retried (would double-book), an unstorable ERP
  answer could leave a booked job in flight, 401/403/404 failed orders permanently, the drain
  timer started late, and retry/fail paths had no tests. Fixed; this reversed an earlier choice.

## Slice 4: tests for the hard parts
- Claude Code wrote end-to-end tests that run the real worker binary, Postgres and the mock ERP.
- Some guarantees were broken on purpose (no row lock at all, no drain, no dead-letter, retried
  400, no lease reclaim) to confirm a test goes red.
- That exercise exposed a timing-dependent test written by the model: a mock mode with
  `for_seconds` could expire before the first call, so it failed for the wrong reason.
  Modes are now switched based on what the ERP has received.
- A second review showed the tests were weaker than claimed: removing only SKIP LOCKED,
  ignoring run_after, dropping exponential growth, or float money math all stayed green, and the
  double-submit test never raced the first insert. Added tests and re-broke the code for each.

## Slice 5: observability
- Claude Code wrote tracing, trace ids in logs, Prometheus metrics and worker probes.
- Checked: one trace in Jaeger from the API request through four worker attempts; new tests go
  red when the stored trace context is ignored or dead letters are not counted.
- Found while checking: compose tried to pull the locally built image and printed an error;
  Jaeger v2 serves its query API under /api/v3.
- A review before infrastructure work found: failure counters were absent from /metrics until the
  first failure, nothing tested the reaper's span and counter, and the reap query had no deadline.

## Slice 6: infrastructure and secret rotation
- Claude Code wrote the OpenTofu configuration, its tests and the Secrets Manager password source.
- The review before this slice found the design could not rotate the database password without a
  redeploy, which the exercise asks to explain; the application now reads it at login.
- Checked: tofu fmt, validate and test with a mocked provider; each guardrail turned red when the
  rule it protects was broken. Nothing was applied to AWS.
- A full review of slices 1-6 by two separate agents found bugs in code and tests the model had
  reported as done: a redirect from a mistyped ERP URL failed every order for good; a hanging
  Secrets Manager call would have blocked all new database connections; several tests could not
  fail (per-line SST, missing counters, a worker ingress rule added as its own resource, a second
  IAM statement). Fixed, and each check was then broken on purpose to see it turn red.
- Known and not fixed: nothing on AWS scrapes /metrics or receives traces.
- A further review before CI found: go.mod asked for a Go patch release with known standard
  library vulnerabilities, two infra guardrails could be bypassed, and some tests could read logs
  and counters before they were written. A new test also caught the model's first fix of the ERP
  port pattern, which still read a numeric password as the port.

## Slice 7: CI/CD
- Claude Code wrote the GitHub Actions workflow: checks, one image build, scan, promotion by digest.
- It found that required reviewers are not offered for private repositories on this plan, so the
  production job does not run until the repository is public and a reviewer is configured.

## Slice 8: online migration and query plan
- Claude Code wrote the two migrations, the lock retry, the backfill command, the load test and the
  claim query plan. I chose to fill `erp_reference` in Go code rather than with a trigger.
- The first version of the model's load helper did not run (untyped SQL parameters).
- The load test stayed green with a blocking `CREATE INDEX`, because at 100k rows the build takes
  milliseconds, so a separate lock test was added.
- Checked: each new test was made to fail once; make test, migrate-under-load and explain.
- A review of slices 1-8 by the same model, not an independent one, found: the backfill never ended
  while new orders kept arriving, the load test could time out on a slow runner, the worker migrated
  the schema before validating its settings, and CI never ran the full `docker compose up`. Fixed.

## Clean-up before slice 9
- Work moved to another laptop. Claude Code read the exercise and the repository again, then
  reviewed the code against clean architecture and clean code. No behaviour was meant to change.
- Found and fixed: the metrics recorder implements a use case port but lived in `platform`; it is
  now an adapter. `Dispatch`, the worker loop, the ERP client and the worker's start-up were split
  into smaller functions, and two misplaced comments were moved.
- The model's first version of the start-up split imported Echo into `cmd/worker`, although Echo is
  meant to stay inside `httpapi`. It was caught when reading the diff.
- Left on purpose: use cases call the OpenTelemetry API (not its SDK), and the order types carry
  JSON tags. Wrapping either would add a layer without a second implementation to justify it.

## Audit of slices 1-8
- Claude Code audited its own earlier work, so this was not an independent review.
- Found by simulation: the retry budget of 20 attempts did not outlast a ten minute ERP outage for
  about 6% of the first jobs to fail. It is now 25, with a test that was red at 20.
- CI started compose with `--build`, which a reviewer running `docker compose up` would not.
- Checked without Docker, on a temporary Postgres 17 and the mock ERP: the whole test suite,
  migrate-under-load and tofu-check. Four guarantees were broken on purpose after the clean-up (no
  drain, no dead-letter, a retried 400, leaked worker slots) and a test went red for each.
- The plan that listed the slices was lost; `docs/SLICES.md` restores it, with 9-13 newly drawn up.

## Independent review of slices 1-8
- Two separate agents, not told what the earlier audit had concluded, reviewed the service and the
  infrastructure. They found what that audit had missed.
- Worst one: if the database went away for a few seconds right after the ERP booked an order, all
  three writes failed within milliseconds and the order was sent again. Reproduced with a proxy that
  cuts the database connection (the ERP received two requests), then fixed.
- Also fixed: a concurrent index build started over behind a long transaction; escaped order ids
  gave a 404; a price of `18.5000` was refused; the lease check ignored a slow claim; jobs reaped
  during shutdown were not counted; a new ERP address did not restart the workers; CI promoted an
  image from a registry the tasks may not pull from; a run waiting for approval would have blocked
  later ones; two infrastructure guardrails could be bypassed.
- Every Go fix started from a test that failed. Queue statistics were measured with a million pending
  jobs: 85 ms.
- Not fixed, a known limit: tenants share one queue, so a hanging ERP of one delays the others.

## Slice 9: ops CLI
- Claude Code wrote the commands, the replay rules, migration 0004, the tests and the task definition.
- The exercise asks that a replay never books an order twice. The first idea, to rely on the ERP's
  deduplication as retries do, was rejected: a replay can come days later. Jobs now remember that an
  attempt ended without an answer, and such a job needs a look in the ERP first.
- Checked: nine guards were broken on purpose, each turned a test red; the commands were run against
  a live queue, from a dead order to a booked one.
- Cost of the new age calculation: queue statistics with a million pending jobs take 490 ms instead
  of 85 ms, because the index no longer holds all it needs. Accepted, the limit is 2 s.
- Cut: the MCP server.
- The new claim query broke the migration load test, whose probe ran it before the migration. The
  model pushed before it had read that result; the probe now uses only the first schema.

## Second independent review, of slices 1-9
A fresh reviewer found no severe bug, three medium and four small ones, nearly all in the slice 9
code the model had just called safe:
- The check that a job had not changed covered the milliseconds inside one command, not the minutes
  between the dry run and `--execute`. Two operators could still book an order twice. Commands now
  carry a code of what the operator saw.
- An ERP that did not answer at all was recorded as "may have the order", because the client's own
  timeout hid the failed connection. Now the connection itself is observed.
- The release would have started the migration task before its network rules existed.
Each fix has a test, and each was broken on purpose to see that test fail.

## Slice 10: SLO, alert, runbook
- Claude Code wrote the metrics, the rules, their tests and the runbook.
- The existing histogram of finished orders looked like the obvious source and was rejected: while
  the ERP is down nothing finishes, so it stands still when it matters. Late orders are counted in
  the database instead.
- Where the model was wrong: it expected the page 14 minutes into an outage, the rule test said 16.
  Its first runbook said retries go on for two hours with pauses of up to 10 minutes; the code says
  some 20 minutes and 2 minutes. Somebody on call would have waited instead of replaying.
- Checked: made-up incidents with `promtool`, and one live with the API, two workers and Prometheus.
  For that one the windows were shortened and the orders made older in the database. The count of
  late orders took 134 ms on a million jobs, and 2 ms with the new index.

## Third independent review, of slice 10
Two medium and three small findings. The model had written alerts for late orders and for missing
numbers, and missed the plainest failure: with the API down nobody can submit an order, so none is
late and no alert fires. Its runbook sent people to a log line that did not exist.

## Slice 11: game day
- Claude Code wrote the chaos program, ran it, played the person on call and wrote `GAMEDAY.md` from
  the recorded output. There was no Docker on the machine, so containers are only proven by CI.
- The run found what three reviews had not: 13,816 calls to an ERP that was down. It also showed two
  wrong statements in the model's own runbook.
- Checked that the check works: with the ERP's deduplication off, the same run has to fail, and does.

## Fourth independent review, of slices 10-11 and the core again
Nothing severe. The chaos check would have passed with orders that we gave up on, so a broken retry
rule would have gone unnoticed in CI. `GAMEDAY.md` claimed that "the other worker" took over, which
nobody had checked. Both are corrected.

## Slice 12: DECISIONS.md
- Claude Code wrote the document from the code, the earlier measurements and the official AWS prices.
  Dead rows and index updates were measured for it with 5,000 jobs.
- A separate agent then compared every sentence with the code and the exercise, and found 20 places
  that were wrong or claimed too much. The worst: only two cases were listed in which an order can be
  sent twice, and there are more. The model had also written that migrations "never block claiming",
  while its own table showed two that can for a moment.
- Checked again in the code: the findings that changed a statement about lost or repeated orders,
  the locks, the indexes and the production step.

## Fifth independent review, of slices 1-12
No way to lose or double an order that was not written down. Nine smaller findings, among them a deploy
that could replace a newer one, a runbook step that needs `psql` where there is none, and a killed
migrator that kept the migration lock. Each change in the Go code has a test that
failed before.

One finding was a wrong explanation: the reviewer and the model both blamed autovacuum for a slow
migration run. Recording who waits for whom over 14 runs never showed that. The index build takes
longer at times, and waits for older transactions, once for the test's own query.

## Slice 13: README and roadmap
- Claude Code wrote both, and took the screenshots from running programs. Why I chose the exercise and
  my feedback on it are my answers.
- Checked by running the demo. The `curl` commands went to the real programs, the `docker compose` ones
  to a stand-in, because there is no Docker on this machine. That showed that the first status
  query comes too early and says "pending", so the demo now waits two seconds.
- A separate agent read the README as a stranger. It found that any re-run switched off the new guard
  against deploying an old commit, and that the runbook called `opsctl migrate` harmless.
