-- 006_attempt_seq.up.sql (#99)
-- A number per attempt from one sequence, unique across all transfers. Bank B
-- (S:B) takes an 8-character TransactionID, too short for request_id; its
-- middleware used a hash of request_id, which can collide: the second
-- transfer is refused as a duplicate, and its status inquiry reads the first
-- transfer's status, so an unpaid transfer could be marked SUCCEEDED. The
-- middleware now writes attempt_seq in 8 base36 characters instead.
--
-- Existing attempts keep NULL: they were sent with the hash, and their
-- inquiries must keep asking by it (the default is set after the column is
-- added, so no row is backfilled). MAXVALUE is the largest 8-character
-- base36 number: past it, inserts fail instead of handing out an id that
-- doesn't fit or that the bank has already seen.
BEGIN;

CREATE SEQUENCE attempt_seq AS BIGINT MINVALUE 1 MAXVALUE 2821109907455 NO CYCLE;

ALTER TABLE attempts
    ADD COLUMN attempt_seq BIGINT UNIQUE CHECK (attempt_seq BETWEEN 1 AND 2821109907455);
ALTER TABLE attempts ALTER COLUMN attempt_seq SET DEFAULT nextval('attempt_seq');
ALTER SEQUENCE attempt_seq OWNED BY attempts.attempt_seq;

COMMIT;
