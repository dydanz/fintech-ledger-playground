-- 011_payout_in_flight.up.sql (spec/money-out TRD §12.3 S4)
-- The money-in-flight check (job payout_in_flight, every
-- PAYOUT_IN_FLIGHT_CHECK) reads only the payouts whose money isn't final.
-- They are few; the finished ones grow without bound, so the index is partial.
BEGIN;

CREATE INDEX payouts_in_flight_idx ON payout.payouts (currency, created_at) WHERE stage IN ('DEBITING', 'REQUESTED', 'RELEASING');

COMMIT;
