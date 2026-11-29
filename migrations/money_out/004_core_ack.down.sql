BEGIN;

ALTER TABLE transfers
    DROP CONSTRAINT transfers_core_ack_done,
    DROP COLUMN core_ack_entry,
    DROP COLUMN core_ack_transaction_id,
    DROP COLUMN core_acked_at;

COMMIT;
