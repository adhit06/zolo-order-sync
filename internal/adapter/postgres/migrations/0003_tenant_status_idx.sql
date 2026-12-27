-- no-transaction
-- For an ops dashboard. CONCURRENTLY takes SHARE UPDATE EXCLUSIVE: reads and
-- writes, including claims, carry on while the index is built.
CREATE INDEX CONCURRENTLY IF NOT EXISTS sync_jobs_tenant_status_idx ON sync_jobs (tenant_id, status);
