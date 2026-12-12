BEGIN;

DROP TABLE route_usage_daily;
ALTER TABLE attempts
    DROP CONSTRAINT attempts_fee_currency,
    DROP COLUMN usage_date,
    DROP COLUMN fee_currency,
    DROP COLUMN actual_fee,
    DROP COLUMN expected_cost;

COMMIT;
