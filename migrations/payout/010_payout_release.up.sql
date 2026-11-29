-- 010_payout_release.up.sql (spec/money-out TRD §2.3, M5.2)
-- A FAILED payout is RELEASING until its void settles: the void is retried
-- on its own schedule, so a ledger-api outage never blocks the results topic.
BEGIN;

ALTER TABLE payout.payouts
    ADD COLUMN release_attempts INT NOT NULL DEFAULT 0 CHECK (release_attempts >= 0),
    ADD COLUMN next_release_at  TIMESTAMPTZ,
    ADD CONSTRAINT payouts_result_recorded CHECK (stage NOT IN ('SUCCEEDED','RELEASING','RELEASED')
        OR (result_event_id IS NOT NULL AND result_status = CASE stage WHEN 'SUCCEEDED' THEN 'SUCCEEDED' ELSE 'FAILED' END));
CREATE INDEX payouts_releasing_idx ON payout.payouts (next_release_at) WHERE stage = 'RELEASING';

COMMIT;
