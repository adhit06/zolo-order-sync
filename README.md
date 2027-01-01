# Order sync

A dashboard user clicks "Confirm & Sync Order", and the order has to reach the customer's ERP: once,
also when the ERP is down, when somebody double-clicks, or when a deploy kills a worker.

This is my solution to the [Zolo platform exercise](https://github.com/zolomart-dev/hiring-exercises/tree/master/platform).

```
 POST /orders/:id/sync  ┌─────┐  insert   ┌──────────┐  claim, 30 s lease  ┌───────────┐  X-Order-Id  ┌─────┐
 ─────────────────────► │ API │ ────────► │ Postgres │ ◄────────────────── │ worker ×2 │ ───────────► │ ERP │
 GET  /orders/:id/sync  │     │ ◄──────── │ sync_jobs│ ◄────────────────── │           │ ◄─────────── │     │
                        └─────┘  state    └──────────┘  result, or retry   └───────────┘  reference   └─────┘
```

- **API and worker** in Go, with Postgres as the queue. `202` at once, the ERP is called in the background.
- **Infrastructure** for ECS Fargate, RDS and a load balancer in OpenTofu, tested without an AWS account.
- **Pipeline** that builds one image, scans it and promotes the same digest to staging and production.
- **Operations**: traces, metrics, a burn-rate alert, a runbook, a tool for operators, and a game day.

## Why this exercise

The problems interested me: what happens between the code and the infrastructure, when a process dies
in the middle, a schema changes under load, or somebody who did not write the code has to repair it.

## Run it

You need Docker. Ports 5433, 8080, 8081, 9090 and 16686 must be free.

```
docker compose up -d --wait
```

There is nothing else to do: the schema and five example orders are created at start.

## Five minute demo

**1. Submit an order twice, as a double click would.** Both answers are `202`.

```
curl -i -X POST http://127.0.0.1:8080/orders/ord_998123/sync
curl -i -X POST http://127.0.0.1:8080/orders/ord_998123/sync
sleep 2
curl http://127.0.0.1:8080/orders/ord_998123/sync
```

**2. Ask the ERP what it received.** The order is there once. The first line is 16650 cents: 18.50 × 10,
less 10%.

```
curl http://127.0.0.1:8081/_control/received
```

**3. Submit one that cannot work.** The customer number of this order has no digits. It fails at once,
with a reason that an order taker understands, and the ERP is never called.

```
curl -X POST http://127.0.0.1:8080/orders/ord_200002/sync
sleep 2
curl http://127.0.0.1:8080/orders/ord_200002/sync
```

**4. Break the ERP, submit, and repair it.** The order waits, and goes out by itself
once the ERP is back: the last answer says `succeeded`.

```
curl -X POST http://127.0.0.1:8081/_control/mode -H 'content-type: application/json' -d '{"mode":"error_500"}'
curl -X POST http://127.0.0.1:8080/orders/ord_200001/sync
sleep 10
docker compose run --rm ops inspect ord_200001
curl -X POST http://127.0.0.1:8081/_control/mode -H 'content-type: application/json' -d '{"mode":"ok"}'
sleep 35
curl http://127.0.0.1:8080/orders/ord_200001/sync
```

`inspect` shows what an operator needs, here while the ERP was down:

```
order         ord_200001
tenant        tenant_beta
status        pending
attempts      5 of 25
last error    the ERP is having problems
detail        ERP answered 500: {"error":"INTERNAL_ERROR","message":"simulated ERP failure"}
trace id      3da33d39e0667822310bd2ab13bb5837
submitted     2027-01-01T14:19:43Z
last change   2027-01-01T14:19:50Z
next attempt  2027-01-01T14:20:00Z
in the ERP    no
```

**5. Follow it.** Search for that trace id in Jaeger, http://127.0.0.1:16686. Alerts are at
http://127.0.0.1:9090/alerts.

`docker compose run --rm ops queue-stats` shows the whole queue, and `docker compose down -v` removes
everything.

## Screenshots

One order, from the click to the ERP. The first attempts fail because the ERP is down:

![A trace in Jaeger with several attempts](docs/screenshots/trace.png)

An ERP outage of eight minutes. Waiting orders pile up (purple), the first ones are late after five minutes
(green), and both alerts fire (the line at 500). Once the ERP is back, the backlog is gone in two minutes:

![Backlog, late orders and firing alerts in Prometheus](docs/screenshots/alert.png)

Both pictures show the real programs, running on my machine without containers. The alert is this fast
because Prometheus had no history; after quiet hours it takes [about 16 minutes](DECISIONS.md#slo).

## Test it

The tests need Go 1.26, the infrastructure checks OpenTofu 1.10 or newer.

| | |
|---|---|
| `make test` | All Go tests except the migration under load, against a real Postgres and the mock ERP, with the race detector |
| `make chaos BASELINE=10s OUTAGE=30s` | Steady orders while the ERP fails, a worker is killed and all restart. Then counts what the ERP booked. Without the values it takes the ten minute outage |
| `make migrate-under-load` | Changes the schema while workers of the previous release empty a backlog |
| `make alert-check` | Plays made-up incidents against the alert rules |
| `make tofu-check` | Format, validation and tests of `infra/` |

Where the hard parts are proven:

| Claim | Test |
|---|---|
| Two workers send each order exactly once | `TestTwoWorkersSendEachOrderExactlyOnce` |
| `SIGTERM` in the middle loses and duplicates nothing | `TestSIGTERMMidDispatchLosesAndDuplicatesNothing` |
| The order of a killed worker is picked up | `TestKilledWorkersJobIsPickedUp` |
| A double submit makes one ERP call | `TestDoubleSubmitMakesOneERPCall` |
| Temporary failures are retried, rejections are not | `TestTransientFailuresRetryAndPermanentOnesDoNot` |
| A poison job ends as dead | `TestPoisonJobIsDeadLettered` |
| The ERP receives exact cents | `TestERPReceivesExactCents` |

They are in `internal/e2e` and run the real worker as separate processes.

## Find your way

| Document | |
|---|---|
| [DECISIONS.md](DECISIONS.md) | Why it is built this way, what it costs, what I cut, known limits |
| [RUNBOOK.md](RUNBOOK.md) | For whoever is on call |
| [GAMEDAY.md](GAMEDAY.md) | What happened when I broke it |
| [ROADMAP.md](ROADMAP.md) | What I would do next |
| [AI_USAGE.md](AI_USAGE.md) | What AI did, and where it was wrong |

| Code | |
|---|---|
| `internal/domain` | The order, money, job states, when to retry. Imports nothing else of ours |
| `internal/usecase` | Submit, work, dispatch, operate. Knows the outside only as interfaces |
| `internal/adapter` | Postgres, ERP, HTTP API, metrics, Secrets Manager |
| `internal/platform` | Configuration, logging and tracing |
| `cmd` | Puts them together: `api`, `worker`, `opsctl` |
| `infra`, `ops` | OpenTofu, and the alert rules and the chaos program |

A new tenant is one new file in `internal/adapter/erp`.

## What you should know

- **Exactly once needs the ERP's help.** If a worker dies after the ERP booked an order and before we
  noted it, the order is sent again with the same `X-Order-Id`. The mock recognises it
  (`MOCK_DEDUP=on`, an addition of mine). To see the
  double booking, run `MOCK_DEDUP=off make chaos BASELINE=10s OUTAGE=30s`: it ends with `FAILED`, as it should.
- **Nothing was deployed to AWS.** The deploy steps in the pipeline print what they would run.
- **AI wrote most of the code.** `AI_USAGE.md` says how it was checked.

## Feedback on the exercise

The `slow` mode of the mock was the best part, and the hardest. It books the order after the caller has
given up, so a timeout tells you nothing. That one detail is why I track unclear outcomes, and why a
replay asks the operator to look in the ERP first.
