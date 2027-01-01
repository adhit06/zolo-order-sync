-- no-transaction
-- For the orders whose deadline has just passed, read on every metrics scrape.
CREATE INDEX CONCURRENTLY IF NOT EXISTS sync_jobs_created_idx ON sync_jobs (created_at);
