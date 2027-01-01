# Game day: the ERP is down for ten minutes, a worker is killed, a deploy rolls out

1 January 2027, 19:41 to 19:56 local time. Run it yourself with `make chaos` (about 15 minutes), or
`make chaos BASELINE=10s OUTAGE=30s` for a short one, which CI also does.

**Result: 1,761 orders were submitted, all reached the ERP, each exactly once.** 680 of them took
longer than the promised 5 minutes. One gave up during the outage and was replayed by hand.

**How it was run.** The ten minutes are real, not shortened. The machine had no Docker, so the same
`make chaos` ran against the same binaries as plain processes, with a small stand-in for the `docker`
command. Postgres 17, Prometheus 3.17 and the mock ERP were real. Containers are covered by the short
run in CI.

## Timeline

| Time | Since outage | What happened |
|---|---|---|
| 19:41:44 | | Two workers, 2 orders per second, synced within a second or so |
| 19:43:44 | 0:00 | **The ERP answers every call with 500** |
| 19:48:44 | 5:00 | The first order is late |
| 19:49:34 | 5:50 | `OrderSyncBudgetBurnSlow` fires, 30 seconds later `OrderSyncBudgetBurnFast` too |
| 19:49:43 | 5:59 | On call starts with the runbook. Three commands later the cause is clear |
| 19:52:29 | 8:45 | One order is out of attempts, 8 minutes 21 seconds after it was submitted: `dead` |
| 19:53:44 | 10:00 | **The ERP is back.** 1,176 orders are waiting |
| 19:53:49 | 10:05 | The ERP books 41 orders in one second, the peak |
| 19:55:42 | 11:58 | The backlog is gone |
| 19:55:42 | | **`kill -9` on a worker that is sending an order** |
| 19:56:12 | | Its lease expires, the other worker takes the order over and sends it again. The ERP recognises it |
| 19:56:15 | | **Rolling restart.** The workers had 2 and 4 orders in flight, and finished them first |
| 19:56:49 | | The dead order is replayed by the runbook, and booked within two seconds |
| 20:02 | 18:13 | The fast alert is over. The slow one was still firing at 20:08 |

## What the metrics and the alert showed

- The page pointed to the cause: *Workers up: 2. Attempts per minute: 1198.9, of which to be retried:
  1198.9. Waiting: 692. Dead: 0.* Every attempt fails and the workers are fine, so it is the ERP.
- **The page came too early to be proud of.** Prometheus had only been running for 8 minutes, so the
  "last hour" was mostly outage. With six quiet hours before it, **this outage would not have paged at
  all**, and a longer one after about 16 minutes. Both are now checked in `ops/prometheus/rules_test.yml`.
- Is that right? 680 late orders are 1.3% of what a month allows at this rate. By the SLO it is no
  emergency, and there is nothing for us to do but wait for the ERP. We keep it. Whoever wants to
  know of every ERP outage needs a ticket, not a page.

## Was the runbook enough?

Yes for the diagnosis: three commands, then the table in step 2 names the cause and says not to restart
anything. Yes for the replay, which was copied from the screen. But the person on call had also
written it, which is the easiest test there is. Two things were wrong or missing, and are corrected:

- It said that orders become dead after some 20 minutes. That is the average. The first took 8.
- It did not explain why there are 1,200 attempts per minute for 120 orders per minute.

## What surprised us

1. **We hammer an ERP that is down.** 13,816 failed calls for 1,200 orders, and the rate kept rising, to
   31 calls per second, because every order retries on its own. Then 41 orders in one second hit an
   ERP that had just recovered. The mock does not mind. A real one might go down again.
2. **An order can be out of attempts before a ten minute outage is over.** The budget was set so that
   at most 1 in 200 would; here it was 1 of 1,200. Nothing was lost, but it took a person.
3. **Exactly once depends on the ERP after `kill -9`.** With the ERP's deduplication switched off
   (`MOCK_DEDUP=off`), a short run booked every order twice that was cut off, 4 of 4, and `make chaos`
   fails as it should. No design on our side alone can prevent this, because the worker dies between
   the ERP's booking and our note of it. An orderly restart does not need the deduplication.

## What we would fix next

1. A circuit breaker per customer: after a few failures in a row, one order tries and the rest wait.
   That removes the hammering, and waiting orders no longer use up their attempts, so none goes dead
   in an outage. Not built: it is state shared between workers, and needs its own tests.
2. Let the ERP recover slowly, by limiting how fast the backlog goes out.
3. Ask every new ERP integration whether it recognises a repeated order id, before going live.
