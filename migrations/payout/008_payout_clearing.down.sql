-- 008_payout_clearing.down.sql
-- Fails (foreign key from ledger.journal_entries) once any payout was
-- debited: money that moved through the ledger can't be un-recorded.
BEGIN;

DELETE FROM ledger.ledgers WHERE kind = 'SYSTEM' AND code = 'payout_clearing' AND currency = 'IDR';

COMMIT;
