-- Drops the stored hints: transfers still routing are scored without them
-- (the hint is only soft).
BEGIN;

ALTER TABLE transfers DROP COLUMN routing_hint;

COMMIT;
