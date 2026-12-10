-- Drops the roll-up and the attempt timings. Nothing routes on them in O1.
BEGIN;

DROP TABLE route_stats;
DROP INDEX attempts_stats_pending_idx;
ALTER TABLE attempts
    DROP COLUMN stats_folded,
    DROP COLUMN final_at,
    DROP COLUMN unknown_at,
    DROP COLUMN first_answer_at;

COMMIT;
