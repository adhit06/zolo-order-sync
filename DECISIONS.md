# Decisions

The five that matter most:

1. **Postgres is the queue.** Workers claim with `SKIP LOCKED` and hold each job under a 30 second lease.
   [More](#queue-and-claiming)
2. **One job per order, enforced by a unique constraint.** A double click cannot create a second one.
   [More](#idempotency)
3. **The time limits are one chain**: ERP timeout < drain < lease, and drain < stop timeout. The worker
   refuses to start if they do not fit. [More](#shutdown)
4. **Migrations only add, and hold up claiming for 2 seconds at a time at most.** So old workers keep
   working on the new schema, and a rollback does not touch the database. [More](#migrations)
5. **A replay is stricter than a retry.** If an attempt ended without a clear answer, a person has to
   look in the ERP first. [More](#retries-and-replays)

And the biggest weakness: **when an answer from the ERP is lost, exactly once depends on the ERP
recognising a repeated order id.** No queue can remove that. Next in line: there is no circuit
breaker, so an ERP that is down gets many useless calls.

Contents: [Queue](#queue-and-claiming) · [Idempotency](#idempotency) ·
[Retries and replays](#retries-and-replays) · [Shutdown](#shutdown) · [Health checks](#health-checks) ·
[A third tenant](#a-third-tenant) · [Infrastructure](#infrastructure) · [Secrets](#secrets) ·
[Migrations](#migrations) · [Postgres evidence](#postgres-evidence) · [CI/CD](#cicd) ·
[Rollback](#rollback) · [SLO](#slo) · [Cost](#cost) · [Mock ERP](#mock-erp-changes) ·
[What I cut](#what-i-cut-and-why) · [Known limits](#known-limits)

## Queue and claiming

`sync_jobs` is the queue and the idempotency record in one table. It holds the current state and the last
error; the history of attempts is in the logs and traces. The code is in
`internal/adapter/postgres/queue.go`.

- **Claim.** One statement picks due jobs with `FOR UPDATE SKIP LOCKED` and marks them `in_flight`. A
  second worker passes over rows that another one is claiming, so the two never wait for each other and
  never get the same job. The transaction ends before the ERP is called: no lock or connection is held
  during a slow call.
- **Lease.** A claim is valid for 30 seconds and carries a random token. Every result that a worker
  writes must name the token. A worker that was away too long finds its token gone, and cannot overwrite
  what the next owner did.
- **Recovery.** Every worker looks for expired leases every 5 seconds and puts those jobs back, or marks
  them `dead` if no attempts are left. Nobody has to notice that a worker died.
- **Poison jobs.** An attempt is counted when it is claimed, not when it fails. A job that crashes its
  worker every time still runs out of attempts.
- **Time** is always the database's, so clocks that differ between workers do not matter.

States: `pending` → `in_flight` → `succeeded`, `failed` (rejected, no retry), `dead` (out of attempts),
or back to `pending`. An operator can send a `failed` or `dead` job again, or mark it as synced. Check
constraints in `0001_init.sql` guarantee that a job has a lease exactly while it is in flight.

**Would a broker be better?** Not here. Enqueueing is one insert into a database we need anyway, and
operators can query the queue. With SQS FIFO, "save the job" and "send the message" are two systems, so
an outbox table would still be needed, and its deduplication covers only 5 minutes. I would move to SQS
when several teams consume the same events, or when the queue's writes become a real share of the
database's load. One worker does about 1,600 jobs a second against a mock that answers at once, on my
laptop, so that is not soon.

## Idempotency

There are two different problems, and two places where they are solved.

**The same order submitted twice: `UNIQUE (order_id)` on `sync_jobs`.** The API inserts with `ON CONFLICT
DO NOTHING` and returns the job that exists. Not in the API's memory, because there are two API tasks.
Not by an `Idempotency-Key` header, because two order takers would send different ones. The order id says
what must not happen twice. A finished job stays in the table, so it also holds a year later.

**The same job sent twice: leases, and then the ERP.** Retries of calls that the ERP refused, and orderly
restarts, never repeat a booked order. But an order is sent again whenever the ERP booked it and we did
not record that:

- The worker dies in between, or hangs for longer than its lease. The token protects our table, not the
  ERP.
- The call times out, the connection breaks, or a proxy answers 502 or 504. The provided mock books
  orders after the caller has given up in `slow` mode.
- The database is away from the booking until the lease ends.
- The ERP answers `500` although it booked the order.

We cannot know which happened. The choice is to send again and risk a duplicate, or not to and risk a
lost order. I chose to send again, because every attempt carries the same `X-Order-Id` and an ERP can
recognise it. `MOCK_DEDUP=on`, the default in compose, plays such an ERP.

This was tested both ways. In the [game day](GAMEDAY.md) 1,761 orders were booked exactly once. In a
short run with the ERP's deduplication switched off, all 4 orders that `kill -9` cut off were booked
twice. For an ERP that cannot recognise a repeat, the opposite is right: stop, and let a person look.
That is not built, and is a question to ask each customer before going live.

## Retries and replays

- **Retried:** 5xx, 408, 425, 429, timeouts and connection errors. Also 401, 403, 404 and 405, because
  those mean that our address or credentials are wrong, not the order.
- **Not retried:** every other 4xx, and orders that we cannot map. A 409 counts as a rejection too, but
  as an unclear one: it can mean that the ERP has the order already.
- **25 attempts** with random pauses. Their upper limit grows from 1 second to 2 minutes ("full jitter"),
  so a thousand orders do not come back in the same second. That lasts about 18 minutes on average, and 8
  for the unluckiest order of the game day. It was 20 attempts, until a calculation showed that 6.5% of
  orders would be dead before a ten minute outage is over. A test now keeps it below 0.5%.

Each job remembers whether any attempt ended **without a clear answer**: a timeout, a broken connection,
a 409, a 502 or 504, a dead worker. A `500` or `503` counts as "not booked". That is an assumption about
the ERP, and a wrong one would allow a duplicate on replay.

An automatic retry ignores this mark, because it follows within minutes. A replay can come days later,
when the ERP may have forgotten the order id. So `opsctl replay`:

- is a dry run unless told otherwise, and records the name that the operator gives (nobody checks it);
- refuses such a job until the operator confirms that the order is not in the ERP;
- takes a code that stands for what the operator saw. If anybody touched the job since, it refuses;
- sends the order as it is now, so that a corrected order goes through, and says so if it changed.

Bulk replay stops at 100 and never includes an unclear job.

## Shutdown

On `SIGTERM` a worker stops claiming, lets running calls finish, writes the results and exits.

| | Value | Why |
|---|---|---|
| ERP timeout | 10 s | |
| Drain | 20 s | Two ERP calls, so every running call can end. If one does not, it is cut off and the job released |
| Lease | 30 s | More than an ERP call + 10 s to write its result, and more than the drain, or another worker would take a job that is still being sent |
| Stop timeout (ECS, compose) | 30 s | More than drain + 5 s to write + 3 s to flush traces, or `SIGKILL` comes first |

`config.LoadWorker` checks the chain at start, and OpenTofu checks it before a deploy. In compose the
worker cannot see `stop_grace_period`, so that one has to be kept in step by hand.

Writing a result is repeated until the database takes it or the lease ends. An earlier version tried
three times within milliseconds: a short database outage lost the note that an order was booked, and it
was sent again. An AI review found that, not a test. Now there is a test for it.

**ECS settings.** The API keeps 100% of its tasks healthy during a deploy, because somebody is waiting.
Workers may drop to 50%, because the queue waits. The circuit breaker rolls back a release whose tasks
never become healthy.

## Health checks

- **`/healthz`: is the process alive?** It does not touch the database. ECS uses it for the worker,
  compose for both. If it asked the database, a database outage would restart every worker and help nobody.
- **`/readyz`: can it do useful work now?** It takes a connection from the pool that requests use, and
  gives up after one second. An exhausted pool therefore fails it. The load balancer uses it for the API.

The price: after 5 failures, 15 seconds apart, ECS starts to replace API tasks, so a database outage of
about a minute also restarts them. A new task migrates first, so it cannot start until the database is
back. The API then returns a little later than the database. No order is lost by that.

## A third tenant

One new file, `internal/adapter/erp/tenant_gamma.go`: a type with a `Build` method that returns path and
body, and one `register("tenant_gamma", ...)`. Nothing else in Go changes. The dispatch loop looks the
adapter up by name, and the metrics list registered tenants by themselves.

**What is missing:** there is one `ERP_BASE_URL` for all tenants, as with the mock. Real customers have
their own address and credentials. That needs changes in the ERP client, the configuration and OpenTofu,
and comes first before a real third customer.

Money is counted in whole cents with exact decimal arithmetic, never in floats. A price with fractions of
a cent is refused rather than rounded. Line totals and tax are rounded once each, half up.

## Infrastructure

`infra/` takes the network, the image repository and the certificate as inputs, and builds the rest.
**`modules/service` is used three times:** API, worker, and the operator's tool, which has a task
definition but no running service.

**Least privilege**

- Each has its own two roles: one for ECS to start the task, one for the program itself.
- The ERP address can only be read by the worker's start role. The database secret can be read by all
  three programs, because all three need it.
- Only the API is reachable, and only from the load balancer. The worker has no ingress at all.
- The load balancer is internal by default, because the API has no login of its own.

`tofu test` checks with a mock provider that the worker has no ingress and who can read which secret. A
test can only look at what it knows, so `check-guardrails.sh` also refuses ingress rules or policies
written anywhere else.

**How I would run it for several environments** (described, not built)

- State in S3, versioned and encrypted, with a lock file. One state per environment, and a separate one
  for the network, which another team owns.
- A small Terragrunt file for staging and one for production. Both point to this code at a git tag and
  differ only in inputs. Production then gets exactly what staging had.
- One AWS account per environment, so a mistake in staging cannot reach production.

## Secrets

**The database password rotates without a redeploy.** RDS manages it in Secrets Manager. The program
reads it there whenever it opens a connection, and keeps it for one minute. Connections that are open
stay open, because Postgres checks the password only at login. If ECS injected the password as an
environment variable, every rotation would need a restart, and RDS rotates every 7 days by default. **The
price:** new connections can fail for up to a minute after a rotation, while the old one is cached.

**The ERP address is injected at start**, because it changes rarely. Changing it in OpenTofu also changes
the task definition, so the workers restart by themselves.

**Not good enough yet:** the programs log in as the database's master user. Next would be one user per
program: the API may insert jobs, the worker may update them, and `opsctl inspect` may only read. That
also needs a user for migrations only, and services that no longer migrate when they start.

## Migrations

**Two processes at the same time.** Every process migrates when it starts. One gets a Postgres advisory
lock, the others wait and then find nothing to do. They ask for the lock repeatedly instead of blocking:
a blocked query would hold a snapshot, `CREATE INDEX CONCURRENTLY` waits for old snapshots, and the two
would wait for each other. If the process dies, its lock goes with its connection. Postgres is told to
look every 2 seconds whether the client is still there, or it would finish a long index build first.

On AWS the release runs `opsctl migrate` as a task of its own first. A long index build would otherwise
be killed when the new tasks do not become healthy in time.

| Step | Lock | Why it is safe |
|---|---|---|
| `0002` adds `erp_reference NOT NULL DEFAULT ''` | `ACCESS EXCLUSIVE`, for an instant | Since Postgres 11 a constant default is stored once in the catalogue. No row is read or rewritten |
| `0003` index on `(tenant_id, status)` | `SHARE UPDATE EXCLUSIVE` | Reads and writes go on. It scans the table twice and waits for older transactions |
| `0004` adds three columns for replays | `ACCESS EXCLUSIVE`, for an instant | The same as `0002` |
| `0005` index on `created_at` | `SHARE UPDATE EXCLUSIVE` | The same as `0003` |
| Backfill, `opsctl backfill-erp-reference` | Row locks, 1,000 rows at a time | Each batch commits. It can be stopped and repeated |

- **`lock_timeout` is 2 seconds** for the steps with a strong lock. Without it, a migration waiting
  behind one long query makes everybody queue behind the migration. It gives up and tries again, up to 15
  times. For concurrent builds it is off: they block no reads or writes, and giving up throws the work
  away.
- **`CONCURRENTLY` cannot run in a transaction**, because it commits in between to let other sessions see
  the unfinished index. Such a file is marked `-- no-transaction`. If the build fails, it leaves an
  invalid index behind, which the next run removes first.
- **`NOT NULL` without a default** would be the longer way: add the column nullable, backfill, add `CHECK
  (... IS NOT NULL) NOT VALID`, `VALIDATE` it under a weak lock, then `SET NOT NULL`, which uses the
  check instead of scanning. The constant default avoids all that. The price is that `''` now means "no
  reference yet".

**Proof:** `make migrate-under-load` lets two workers of the previous release work through 3,000 jobs,
with 100,000 finished ones in the table, while the schema changes. On my machine the migrations took 0.4
seconds with 2,892 jobs still waiting. Meanwhile a probe claimed one row at a time in the same way as a
worker: the slowest of 114 took 3 ms. Samples every 50 ms saw no session waiting for a lock. The backfill
filled 100,397 rows in 2.6 seconds.

It varies. Over 14 more runs the migrations took between 0.3 and 1.9 seconds, and the slowest claim of
all was 22 ms. The time goes into the index builds, which also wait for older transactions, in one run
for the query with which the test itself watches the locks. That is how `CONCURRENTLY` works: it waits,
the claims go on.

One thing can still hold up claims for about a second. If autovacuum is working on the table when `0002`
or `0004` starts, the `ALTER TABLE` waits for it, and claims wait behind the `ALTER TABLE`. Postgres
cancels the autovacuum after one second (`deadlock_timeout`). I did not see it happen; `lock_timeout`
bounds it.

The index builds too fast here to show that `CONCURRENTLY` matters. `TestIndexBuildDoesNotBlockWrites`
shows that.

## Postgres evidence

The claim query with 100,000 finished and 1,000 waiting jobs, shortened. The whole plan is in
[docs/explain-claim.txt](docs/explain-claim.txt), and `make explain` makes it again.

```
Update on sync_jobs j (actual time=0.440..0.545 rows=4 loops=1)
  Buffers: shared hit=83 dirtied=2 written=1
  CTE next
    ->  Limit (actual time=0.022..0.033 rows=4 loops=1)
          ->  LockRows (actual time=0.022..0.031 rows=4 loops=1)
                ->  Index Scan using sync_jobs_claim_idx on sync_jobs (actual time=0.016..0.021 rows=4 loops=1)
                      Index Cond: (run_after <= now())
                      Buffers: shared hit=4
  ->  Nested Loop (actual time=0.067..0.105 rows=4 loops=1)
        ->  CTE Scan on next (rows=4 loops=1)
        ->  Index Scan using sync_jobs_pkey on sync_jobs j (rows=1 loops=4)
Execution Time: 0.759 ms
```

**Why the index fits.** `sync_jobs_claim_idx` is on `(run_after, id) WHERE status = 'pending'`. It holds
only waiting jobs, so the 100,000 finished ones cost nothing. It is already in the order in which jobs
are claimed, so there is no sort: the scan reads 4 rows and stops. That is the best case, a freshly
loaded table. Under load, entries of jobs already claimed gather at the front of this index, and the scan
has to pass them until vacuum removes them.

**Bloat.** Every job is updated twice, on claim and on finish. `status` is in several indexes, so
Postgres can never use its cheap in-page update. Measured with 5,000 jobs: 10,000 updates, none of them
"HOT", 10,000 dead rows. There are seven indexes; a claim writes to six of them and a success to four,
because three hold only some of the jobs.

- Finished jobs stay: they are the idempotency record and the history.
- Autovacuum starts at 20% dead rows in plain Postgres and, by the AWS documentation, at 10% on RDS. With
  a million jobs in the table that is 100,000 or 50,000 orders, too late for a queue. I would set
  `autovacuum_vacuum_scale_factor = 0.01` for this table.
- A forgotten open transaction stops all cleanup. The runbook shows how to find one.

**At 100 times the load**, in this order:

1. The autovacuum setting above, and check whether `sync_jobs_tenant_status_idx` earns its cost.
2. Move finished jobs to a history table partitioned by month, and drop old months instead of deleting
   rows. The unique order id has to stay behind in a small table, because a unique constraint cannot span
   partitions without their key.
3. More calls at once per worker, and a share of them for each tenant. Claims stay small on purpose: a
   job that waits in a worker's memory uses up its lease.
4. Collect the queue gauges in one place. With a million *waiting* jobs they take 0.5 seconds, and now
   every process asks on every scrape.
5. A larger database, and PgBouncer once there are many tasks, because each has its own connections.

Before all of that, the ERP would be the limit. How many orders per second each one accepts is the first
thing I would ask.

## CI/CD

Lint, tests and infrastructure checks run on every pull request. On `main` the image is built once,
scanned, pushed, and the same digest goes to staging and then to production. The published image is never
built again.

**It takes about 6 minutes** (5:57 for the last run on `main`): checks 4:01, image 1:48, staging a few
seconds. **What makes it faster:** image layers are cached between runs, so unchanged dependencies are
not downloaded again, and the three groups of checks run side by side: 4:01 instead of 5:12. The next
step would be to stop building the image twice, once for the compose test and once to publish, which
costs about a minute.

**What is real and what is not:** tests against real Postgres, the scan, and the promotion of one digest
to staging are real. The deploy commands are printed, because there is no AWS account. **Production is
switched off and has never run.** It may be switched on (`PRODUCTION_APPROVAL`) only after a required
reviewer is set up in GitHub, because the workflow itself cannot check that.

**An older commit cannot replace a newer one.** Checks may finish in the wrong order, so each deploy first
asks whether its commit is still the newest on `main`. If not, it fails, and that run stays red. A
rollback names its commit in a repository variable, so it is a decision and not an accident.

## Rollback

**Without a migration:** deploy the previous digest. It is still in the registry, nothing is built.

**With a migration:** the same steps. I roll back the program and leave the schema. This works because
migrations only add things, with defaults that the old program does not need to know about. `make
migrate-under-load` shows it for `erp_reference` on every pull request: old workers keep running while
the schema changes under them. Starting an old release on the new schema is not tested.

**What cannot be rolled back**

- Orders that the bad release already sent to the ERP.
- Data that it wrote wrongly. That needs a fix forward, or a restore to a point in time, which also loses
  the good orders since then, and sends again what was waiting at that moment.
- A column that was removed. So removing takes two releases: first stop using it, and drop it only when
  no release that we might return to still needs it.

The one limit: workers from before `0004` do not record an unclear outcome. Do not replay orders while
they may be running, during the rollout or after a rollback.

## SLO

**99% of submitted orders reach the ERP within 5 minutes, over 30 days.** A late order is what a customer
notices, and five minutes leave room for retries in a short ERP hiccup. 99% allows about 7 hours of total
outage a month at steady traffic. We depend on ERPs that are not ours, so a stricter promise would not be
honest. The numbers are my proposal; the business has to agree.

Two rules page on it, each with a long and a short window; a third and fourth page when it cannot be
measured and when the API is down, because then no order exists that could be late. See
`ops/prometheus/rules.yml` and the [runbook](RUNBOOK.md).

- **Late orders are counted in the database**, not from a histogram of finished orders. While the ERP is
  down nothing finishes, and the histogram would stand still.
- **Rejected orders count as late.** So a broken mapping in a release is noticed, and so is a customer
  that sends bad data, which is not our fault but does need somebody.
- **A total outage of 10 minutes does not page.** With steady traffic before, it costs 1.3% of the
  month's budget; longer ones page after about 16 minutes. In the game day it did page, because
  Prometheus had only 8 minutes of history.

## Cost

About **155 USD a month** per environment in Singapore, at list prices of January 2027 and 730 hours.

| | USD |
|---|---|
| RDS `db.t4g.small`, two zones, 20 GB | 80 |
| Four Fargate tasks with 0.25 vCPU and 0.5 GB | 45 |
| Load balancer, with one capacity unit at all times (estimate) | 24 |
| Logs, 10 GB (estimate) | 7 |
| Secret | under 1 |

Not included: NAT gateway or VPC endpoints, which belong to the network, data transfer, and backups
beyond the free amount.

**What I would make smaller first:** the database of staging. One zone is enough there and saves 40 USD,
a quarter of the bill. In production I would keep both zones: the queue is in there. The tasks are
already the smallest that Fargate offers.

## Mock ERP changes

One addition: `MOCK_DEDUP=on` lets the mock recognise an order id that it has already booked. It then
answers with the first reference, and lists the request as `deduplicated`. Off by default in the mock, on
in compose. Two tests and a section in `mock-erp/README.md` came with it. The rest is as provided.

## What I cut, and why

- **Circuit breaker.** The game day showed 13,816 useless calls to an ERP that was down. The fix is state
  shared between workers, and needs as much testing as the queue itself. First on the list.
- **MCP server.** A stretch goal. It would expose `queue-stats` and `inspect` over the read-only
  connection that they use already, and have no tool that replays. An agent could then only propose a
  command. To enforce that, and not just ask for it, its database user must not be able to write: an
  agent with a shell and our credentials could simply run `opsctl`.
- **Delivering alerts, and metrics and traces on AWS.** The rules are tested, and fired in a local
  Prometheus. Nothing scrapes the services on AWS, and nothing sends the page.
- **A real deploy.** There is no AWS account, so `tofu apply` has never run, and the step to production
  has not either.
- **A ticket for slow burn over days**, and dashboards.

## Known limits

- **Tenants share the workers.** If one ERP hangs, its calls occupy all 8 places for 10 seconds each, and
  the other customers wait. More workers help a little; a share per tenant would solve it.
- **No login on the API.** It has to stay in a private network, or behind something that checks who
  calls.
- **The database connection is encrypted, but the server's certificate is not checked**
  (`sslmode=require`). Inside the VPC I accept that for now. `verify-full` needs the RDS certificates in
  the image.
- **A crowd after an outage.** When the ERP returned, it got 41 orders in one second. Only the random
  pauses and the number of workers spread the backlog out.
