-- Drops the asked class. A DEBITING payout resumed afterwards sends origin
-- without it, and MOM derives the class from the amount.
BEGIN;

ALTER TABLE payout.payouts DROP COLUMN service_class;

COMMIT;
