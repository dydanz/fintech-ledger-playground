-- 008_payout_clearing.up.sql (spec/money-out TRD §2.2, H1)
-- The SYSTEM ledger payouts are debited into. A payout's debit moves the
-- amount here; a failed payout's void moves it back; a succeeded payout makes
-- no entry, so its money stays (H1). The balance (the sum of its journal
-- lines) is the money in flight plus everything paid out (TRD §2.2, Q11).
--
-- This lives in migrations/payout, not migrations/: it is applied by its own
-- migrate service (version table payout_schema_migrations), so the core's
-- migrations, and the core tests that build their databases from them, are
-- unchanged. Like migrations/002's rows, it needs no core code: SYSTEM
-- ledgers are looked up by code and currency.
BEGIN;

INSERT INTO ledger.ledgers (id, kind, code, currency)
VALUES (gen_random_uuid(), 'SYSTEM', 'payout_clearing', 'IDR')
ON CONFLICT DO NOTHING;

COMMIT;
