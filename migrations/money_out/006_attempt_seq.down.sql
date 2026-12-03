-- Attempts sent since 006 used attempt_seq as bank B's TransactionID: after a
-- rollback their inquiries would ask by the hash, an id the bank never saw.
-- Only roll back with no bank B attempt open.
BEGIN;

ALTER TABLE attempts DROP COLUMN attempt_seq; -- drops the owned sequence too

COMMIT;
