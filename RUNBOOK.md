# Runbook

For whoever is on call and did not write this. Orders come in through the API, wait in the Postgres
table `sync_jobs`, and workers send them to the customer's ERP.

**The promise (SLO): 99% of submitted orders reach the ERP within 5 minutes, over 30 days.** A late
order is what a customer notices; CPU or HTTP errors are not. Five minutes leave room for retries
during a short ERP hiccup. Dead and rejected orders count as late: they are not in the ERP either.

| Alert | It means | Go to |
|---|---|---|
| `OrderSyncBudgetBurnFast` | More than 14% of orders are late: the month's budget is gone in two days | [Orders are piling up](#orders-are-piling-up-in-pending) |
| `OrderSyncBudgetBurnSlow` | More than 6% of orders are late, for hours | [Orders are piling up](#orders-are-piling-up-in-pending) |
| `OrderSyncSLONotMeasured` | No numbers, so the other two cannot fire | [The SLO is not measured](#the-slo-is-not-measured) |
| `OrderSyncAPIDown` | Nobody can submit orders | [The API is down](#the-api-is-down) |

Nothing is lost while you read: orders wait in the database. During a total ERP outage the page comes
about 16 minutes after it began, 5 of which are the time an order has.

## Tools

| | Local | AWS |
|---|---|---|
| Operator tool | `docker compose run --rm ops <command>` | [as an ECS task](#the-operator-tool-on-aws) |
| Logs | `docker compose logs --since 15m worker` | `aws logs tail /ecs/<name>-worker --since 15m` |
| Alerts, metrics | http://127.0.0.1:9090/alerts | not set up yet |
| Traces | http://127.0.0.1:16686 | not set up yet |

Below, `opsctl` stands for the operator tool. `queue-stats`, `inspect` and `blockers` only
read. `replay` and `mark-synced` change nothing without `--execute`. Run all of these freely. `migrate` and
`backfill-erp-reference` are for releases and act at once.

## Orders are piling up in PENDING

Start here. The first two answers decide where to look:

```
opsctl queue-stats
docker compose ps worker        # AWS: aws ecs describe-services --cluster <name> --services <name>-worker
```

Take the steps in order and stop at the first that fits.

### 1. Are workers running?

**No, or they keep restarting** (also: `expired leases` stays above 0, since any living worker takes
those back within seconds). Read the last lines of the log:

- `"worker stopped"` with an `error`: it says what is wrong, mostly a setting or the database.
- `"migration could not get its lock"`: a long transaction blocks the schema change, see step 4.
- It began with a release: [roll back](#roll-back).

Once workers are back they resume on their own. An order that was being sent when a worker died is
sent again after its lease of 30 seconds.

### 2. Is the ERP answering?

```
docker compose logs --since 5m worker | grep '"level":"WARN"'
opsctl queue-stats              # MAYBE IN ERP, STATUS, REASON
```

| The log's `error` | Cause | Do |
|---|---|---|
| `ERP answered 500`, `503`, `429` | The ERP is failing or overloaded | Tell the customer. Do not restart anything |
| `connection refused`, `no such host`, `dial tcp` | Not reachable | Same. Also check `ERP_BASE_URL` and the network |
| `Client.Timeout`, `EOF`, `connection reset by peer`, `ERP answered 502`, `504` | Too slow, or it broke off while it had the order | Same. It may have booked some: these become "maybe", and a bulk replay leaves them out |
| `ERP answered 401`, `403`, `404` | Our credentials or address | Correct the setting, it restarts the workers |
| `ERP answered 400`, `422`, jobs are `failed` | It rejects the orders | After a release: [roll back](#roll-back). Otherwise the order data is wrong |

Retries are automatic, with growing pauses of up to 2 minutes, so waiting orders go out within about
2 minutes of the ERP's return. After 25 attempts an order becomes `dead` and needs a
[replay](#replay-an-order). That takes about 20 minutes, but the pauses are random: expect the first
ones after 8. Replay them once the ERP is back, not before.

`Attempts per minute` in the alert can be ten times the number of orders. Those are the retries.

### 3. Is it one customer?

The reason table of `queue-stats` names the tenant. Customers share the workers, so an ERP that hangs
delays the others too. There is no switch to pause one customer: add workers (step 5) so that the
others get through.

### 4. Is the database slow?

Signs: `"claim failed"` in the worker log, `/readyz` answers 503, `queue-stats` is slow itself. Look
for what blocks:

```
opsctl blockers
```

It lists transactions that are open for more than 10 seconds, and who waits for whom. A transaction
open for many minutes blocks migrations and cleanup. Find its owner. As a last resort end it with
`SELECT pg_terminate_backend(<pid>)`; `opsctl` cannot, because it only reads:

- locally: `docker compose exec postgres psql -U app ordersync`
- on AWS: with `psql` from a host that the security group of the database lets in. We have not built
  one. If the blocker is one of our own tasks, stopping that task is enough.

On AWS also check CPU, storage and connections of the RDS instance.

### 5. Is it just a lot of orders?

Workers are up, attempts succeed, and `pending` still grows. Each worker sends 4 orders at a time.
Add workers, as long as the ERP can take it:

```
docker compose up -d --no-recreate --scale worker=4      # AWS: set worker_count and apply
```

### When is it over?

`oldest waiting` falls, and `late orders` in `queue-stats` goes to 0. The fast alert clears about 10
minutes after orders are on time again, the slow one can take half an hour longer.

## Replay an order

For `dead` (gave up after all attempts) and `failed` (rejected by the ERP) jobs. First make sure the
cause is gone, or it fails again.

```
opsctl inspect ord_123
```

It ends with what to do next. There are two cases:

**`in the ERP: no`.** See what would happen, then run the command that it prints:

```
opsctl replay ord_123
opsctl replay ord_123 --seen <code> --execute --by <your name>
```

**`in the ERP: maybe`.** An attempt ended without a clear answer, and the ERP may have booked the
order. **Sending it again could book it twice.** Look for the order in the ERP, or ask the customer:

- It is there: `opsctl mark-synced ord_123 --seen <code> --erp-reference <its reference>`
- It is not there: `opsctl replay ord_123 --seen <code> --erp-checked`

Both first show what they would do, and print the command that does it. Use the code from the
`inspect` **before** you looked in the ERP: if anything happened since, the command refuses, and you
have to look again.

**Many at once**, after an outage. At most 100 per round, and never the "maybe" ones:

```
opsctl replay --tenant tenant_alpha --error "ERP answered 500"
```

Do not replay while a release is rolling out: old workers do not record a "maybe".

## Follow one order

1. `opsctl inspect ord_123` shows status, attempts, the last error and the `trace id`.
2. The trace shows every attempt and how long the ERP took: `http://127.0.0.1:16686/trace/<trace id>`
3. The logs of both processes carry the same id:
   `docker compose logs api worker | grep <trace id>`
4. What a customer sees: `curl http://127.0.0.1:8080/orders/ord_123/sync`. The detailed error is not
   in there on purpose.

`order has not been submitted for sync` means that no job was created. The API log has every
attempt to submit it, `docker compose logs api | grep ord_123`, and the `status` says why: 404 unknown
order, 409 not confirmed, 422 not valid, 500 our fault. No line: the request never reached us.

## The SLO is not measured

Prometheus gets no numbers about late orders. Assume orders are affected until you know better.

1. http://127.0.0.1:9090/targets: everything down means the services, or the network to them, are
   down. Check `docker compose ps` and the logs.
2. Targets up: the processes run but cannot read the database. They log `"queue stats unavailable"`
   with the error. Continue with [step 4](#4-is-the-database-slow).

## The API is down

Orders already submitted still go out, if workers are up. New ones are refused.

1. `docker compose ps api`, `docker compose logs --tail 50 api`. On AWS: `aws ecs describe-services
   --cluster <name> --services <name>-api`, and the log group `/ecs/<name>-api`.
2. `"api stopped"` with an `error` says what is wrong, mostly a setting or the database. If workers are
   down too, continue with [step 4](#4-is-the-database-slow).
3. It began with a release: [roll back](#roll-back).

## Roll back

1. In the repository settings on GitHub, set the Actions variable `ROLLBACK_TO` to the full SHA of the
   last good commit. Without it the pipeline refuses to replace a newer commit by an older one.
2. Open the run of that commit on `main` and re-run its `staging` job only. `production` follows after
   approval. This deploys the image of that run; "Re-run all jobs" would build a new one. GitHub allows
   it for 30 days. For an older release run the commands that the job prints, with the digest from the
   registry.
3. Reject the approval of the bad release if it still waits, and revert the bad commit on `main`.
   Otherwise the next merge brings it back. Then delete `ROLLBACK_TO`.

On AWS a release whose tasks do not become healthy rolls back by itself.

The database is not rolled back and does not need to be: migrations only add things, and the previous
release works with the newer schema. Workers finish what they are sending before they stop.

## The operator tool on AWS

It runs inside the network, as a task that ends by itself. `tofu output ops_task` has the values.

```
aws ecs run-task --cluster <cluster> --task-definition <family> --launch-type FARGATE \
  --network-configuration 'awsvpcConfiguration={subnets=[<subnet>],securityGroups=[<security group>]}' \
  --overrides '{"containerOverrides":[{"name":"<family>","command":["inspect","ord_123"]}]}'
aws logs tail /ecs/<family> --since 5m
```
