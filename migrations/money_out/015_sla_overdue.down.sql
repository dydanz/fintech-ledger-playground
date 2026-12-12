-- Drops the overdue marks: transfers still open past their deadline are
-- logged again (transfer.sla deadline_passed_open) after an upgrade.
BEGIN;

DROP INDEX IF EXISTS transfers_sla_overdue_idx;
ALTER TABLE transfers DROP COLUMN sla_overdue_at;

COMMIT;
