-- 013_payout_hint.up.sql (MOM orchestrator O4.4, T§7.3)
-- A granted caller's one-off, soft route preference for this payout: the bank
-- middleware of the request's routing_hint, NULL without one. Stored so
-- payout_debit_resume builds the same do_transfer origin as the request path.
BEGIN;

ALTER TABLE payout.payouts
    ADD COLUMN routing_hint TEXT CHECK (routing_hint ~ '^[a-z0-9-]{1,64}$');

COMMIT;
