-- 014_transfer_hint.up.sql (MOM orchestrator O4.4, T§7.3)
-- A caller's one-off, soft route preference for this transfer: the bank
-- middleware named by the command's origin.routing_hint, NULL without one.
-- The engine v2's preference scorer reads it at routing and at every
-- re-scoring; it never forces a route past a filter.
BEGIN;

ALTER TABLE transfers
    ADD COLUMN routing_hint TEXT CHECK (routing_hint ~ '^[a-z0-9-]{1,64}$');

COMMIT;
