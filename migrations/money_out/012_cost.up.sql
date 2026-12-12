-- 012_cost.up.sql (MOM orchestrator O3.1, T§6, T§10.1)
-- attempts: what MOM expected the route to charge (routing.yaml pricing, in
-- the transfer's currency's minor units; NULL for an unpriced route), what
-- the bank says it charged (O3.2; NULL until a bank reports it), and the
-- WIB business date the attempt was counted on in route_usage_daily (NULL:
-- not counted, or given back because it never reached the bank).
-- route_usage_daily: per route and WIB business date, the attempts claimed
-- and their amount, counted in the transaction that claims the attempt and
-- given back when it fails without reaching the bank (planning change 6).
-- Volume tiers read the month's count; route quotas (O5.6) the day's.
BEGIN;

ALTER TABLE attempts
    ADD COLUMN expected_cost BIGINT CHECK (expected_cost >= 0),
    ADD COLUMN actual_fee    BIGINT CHECK (actual_fee >= 0),
    ADD COLUMN fee_currency  TEXT CHECK (fee_currency ~ '^[A-Z]{3}$'),
    ADD COLUMN usage_date    DATE,
    ADD CONSTRAINT attempts_fee_currency CHECK ((actual_fee IS NULL) = (fee_currency IS NULL));

CREATE TABLE route_usage_daily (
    bank_middleware TEXT   NOT NULL,
    rail            TEXT   NOT NULL,
    business_date   DATE   NOT NULL,
    count           BIGINT NOT NULL CHECK (count >= 0),
    amount          BIGINT NOT NULL CHECK (amount >= 0),
    PRIMARY KEY (bank_middleware, rail, business_date)
);

COMMIT;
