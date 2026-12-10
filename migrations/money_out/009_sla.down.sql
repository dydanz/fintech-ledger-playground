BEGIN;

DROP INDEX transfers_created_idx;
ALTER TABLE transfers
    DROP COLUMN completed_at,
    DROP COLUMN sla_target_ms;

COMMIT;
