-- The ERP's reference for a booked order; '' until there is one.
-- A constant default is stored in the catalogue (Postgres 11+): no table
-- rewrite and no scan, so ACCESS EXCLUSIVE is held only for an instant, and
-- workers that do not know the column keep working.
-- Existing rows are filled by `opsctl backfill-erp-reference`, after every
-- worker that does not write the column has been replaced.
ALTER TABLE sync_jobs ADD COLUMN erp_reference TEXT NOT NULL DEFAULT '';
