-- Confirmed orders. In production another service owns this data.
CREATE TABLE orders (
    order_id     TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    confirmed_at TIMESTAMPTZ,          -- NULL = not confirmed yet
    payload      JSONB NOT NULL
);

-- The queue and the idempotency record, with the state and the last error.
CREATE TABLE sync_jobs (
    id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- UNIQUE is where idempotency is enforced: one job per order, ever.
    order_id        TEXT NOT NULL UNIQUE REFERENCES orders (order_id),
    tenant_id       TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'in_flight', 'succeeded', 'failed', 'dead')),
    payload         JSONB NOT NULL,    -- snapshot taken at enqueue
    attempts        INT NOT NULL DEFAULT 0,
    max_attempts    INT NOT NULL DEFAULT 20 CHECK (max_attempts > 0),
    run_after       TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_until     TIMESTAMPTZ,
    lease_token     UUID,              -- fencing token, new on every claim
    lease_owner     TEXT,
    last_error      TEXT,              -- safe to show to order takers
    error_detail    TEXT,              -- for operators only
    erp_response    JSONB,             -- what the ERP answered on success
    trace_context   TEXT,              -- links worker spans to the API request
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (attempts <= max_attempts),
    -- A lease exists exactly while a job is in flight. Fencing relies on it.
    CHECK ((status = 'in_flight') = (lease_token IS NOT NULL AND lease_until IS NOT NULL))
);

-- Claim query: only pending rows, already in claim order.
CREATE INDEX sync_jobs_claim_idx ON sync_jobs (run_after, id) WHERE status = 'pending';
-- Reaper query: only rows that hold a lease.
CREATE INDEX sync_jobs_lease_idx ON sync_jobs (lease_until) WHERE status = 'in_flight';
-- Queue gauges and triage: everything that has not succeeded.
CREATE INDEX sync_jobs_unfinished_idx ON sync_jobs (status, created_at) WHERE status <> 'succeeded';
