BEGIN;

-- Fails while a transfer is parked with review_reason recon.
ALTER TABLE transfers DROP CONSTRAINT transfers_review_reason_check,
    ADD CONSTRAINT transfers_review_reason_check CHECK (review_reason IN ('inquiry_deadline', 'late_event'));
DROP TABLE recon_exceptions;
DROP TABLE recon_runs;
DROP FUNCTION recon_append_only();

COMMIT;
