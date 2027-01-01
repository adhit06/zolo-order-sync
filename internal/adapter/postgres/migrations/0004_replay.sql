-- What an operator needs to replay a job safely.
-- Constant defaults, so no rewrite and no scan: see 0002.
--
-- erp_outcome_unknown: an attempt ended without telling us whether the ERP
-- booked the order. Nobody recorded that for existing jobs, so they start as
-- unknown, which makes a replay ask for a check in the ERP. New jobs start as
-- known. Until the last worker that does not write the column is gone, it can
-- be wrong: do not replay during the rollout.
ALTER TABLE sync_jobs
    ADD COLUMN erp_outcome_unknown BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN replayed_at         TIMESTAMPTZ,
    ADD COLUMN replayed_by         TEXT;
ALTER TABLE sync_jobs ALTER COLUMN erp_outcome_unknown SET DEFAULT false;
