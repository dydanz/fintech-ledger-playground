-- 012_payout_origin.up.sql (MOM orchestrator O1.2, T§7.4)
-- The class of service a caller asked for, NULL when it asked for none (MOM
-- then derives it from the amount). Stored so payout_debit_resume builds the
-- same do_transfer origin as the request path would have.
BEGIN;

ALTER TABLE payout.payouts
    ADD COLUMN service_class TEXT CHECK (service_class IN ('instant', 'standard', 'high_value'));

COMMIT;
