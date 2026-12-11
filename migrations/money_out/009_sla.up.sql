-- 009_sla.up.sql (MOM orchestrator O1.4, T§3.1, T§11.1)
-- The class's SLI-2 target, fixed when the transfer is received (a later
-- routing.yaml change doesn't rejudge it), and when it became final: GET /sla
-- and the terminal transfer.state_change measure from created_at to it.
-- Older transfers keep NULL and are left out of the timings.
BEGIN;

ALTER TABLE transfers
    ADD COLUMN sla_target_ms BIGINT CHECK (sla_target_ms > 0),
    ADD COLUMN completed_at  TIMESTAMPTZ;
CREATE INDEX transfers_created_idx ON transfers (created_at);

COMMIT;
