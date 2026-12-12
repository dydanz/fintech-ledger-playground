-- Drops the hint. A DEBITING payout resumed afterwards sends origin without
-- it, and MOM routes it as if none was given (the hint is only soft).
BEGIN;

ALTER TABLE payout.payouts DROP COLUMN routing_hint;

COMMIT;
