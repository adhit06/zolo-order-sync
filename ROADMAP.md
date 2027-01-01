# Roadmap

What I would do with more time, most useful first. The reasons come from the [game day](GAMEDAY.md) and
the [known limits](DECISIONS.md#known-limits).

## Before the first real customer

1. **A circuit breaker per tenant.** In the game day a dead ERP got 13,816 useless calls. After a few
   failures in a row, send one probe every few seconds instead, and let the backlog go out slowly when
   the ERP is back. This also stops orders from using up their attempts during an outage.
2. **Address and credentials per tenant.** There is one ERP address for all today.
3. **A share of the workers per tenant**, so that one ERP that hangs cannot delay the others.
4. **A setting for ERPs that do not recognise a repeated order.** For those, an unclear outcome should
   stop and ask a person, not send again.
5. **A login on the API.** It relies on a private network today.

## Before the first night on call

6. **Metrics, traces and alerts on AWS.** The rules are tested, but nothing collects the numbers there
   and nothing delivers the page.
7. **A first real `tofu apply`**, in an account of its own, followed by the game day on AWS: kill a
   task, fail over the database, rotate the password.
8. **One database user per program**, and migrations under a user of their own.
9. **Check the certificate of the database** (`sslmode=verify-full`).
10. **A ticket when the error budget shrinks slowly over days.** Only fast burns are noticed now.

## When there is more traffic

11. **Autovacuum settings for the queue table**, then finished jobs in a history table by month.
12. **Queue gauges collected in one place**, instead of by every process.
13. **Scale the workers by the age of the oldest waiting order**, up to what each ERP accepts.

## Dream big

14. **An MCP server for triage.** An agent reads the queue, groups the failures and proposes a replay.
    A person approves it. The agent's database user cannot write, so this is enforced and not just asked.
15. **A nightly comparison with the ERP.** List the orders of the day on both sides and report every
    difference. It is the only check that also finds mistakes in our own bookkeeping.
16. **A page for order takers** with the state of each order, and a button to correct and resend.
17. **Tenant mappings as data**, with a preview of the ERP request, so that a new customer does not need
    a release.
