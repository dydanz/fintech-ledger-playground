BEGIN;

DROP INDEX payout.payouts_releasing_idx;
ALTER TABLE payout.payouts
    DROP CONSTRAINT payouts_result_recorded,
    DROP COLUMN release_attempts,
    DROP COLUMN next_release_at;

COMMIT;
