-- Drops the origin columns: client, class and deadline are lost. Nothing in
-- routing reads them in O1, so transfers in flight are unaffected.
BEGIN;

ALTER TABLE transfers
    DROP COLUMN sla_deadline,
    DROP COLUMN service_class,
    DROP COLUMN client_id;

COMMIT;
