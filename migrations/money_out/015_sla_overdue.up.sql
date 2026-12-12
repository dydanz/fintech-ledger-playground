-- 015_sla_overdue.up.sql (MOM orchestrator O5.2, T§9.2)
-- When MOM first saw the transfer past its sla_deadline with an attempt
-- still open (transfer.sla deadline_passed_open, logged once). Such a
-- transfer is never failed for its deadline: the bank may be paying.
BEGIN;

ALTER TABLE transfers ADD COLUMN sla_overdue_at TIMESTAMPTZ;

CREATE INDEX transfers_sla_overdue_idx ON transfers (sla_deadline)
    WHERE sla_overdue_at IS NULL AND state IN ('DISPATCHING', 'ACCEPTED', 'PROCESSING', 'UNKNOWN');

COMMIT;
