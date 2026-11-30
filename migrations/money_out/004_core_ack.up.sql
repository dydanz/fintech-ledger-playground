-- 004_core_ack.up.sql (spec/money-out TRD §3.4, P§3.4a #4)
-- The core's acknowledgement of a transfer's result: which core entry it
-- maps to (H1: DEBIT_FINAL for SUCCEEDED, VOID for FAILED), that entry's
-- transaction id, and when it arrived. core_ack = 'done' only with all three.
BEGIN;

ALTER TABLE transfers
    ADD COLUMN core_ack_entry          TEXT CHECK (core_ack_entry IN ('DEBIT_FINAL', 'VOID')),
    ADD COLUMN core_ack_transaction_id TEXT,
    ADD COLUMN core_acked_at           TIMESTAMPTZ,
    ADD CONSTRAINT transfers_core_ack_done CHECK (
        (core_ack = 'done') = (core_ack_entry IS NOT NULL AND core_ack_transaction_id IS NOT NULL AND core_acked_at IS NOT NULL));

COMMIT;
