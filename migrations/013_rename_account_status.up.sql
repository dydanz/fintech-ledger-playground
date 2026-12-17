-- Mutant (platform plan K3.4 step 3, do not merge): a one-step rename the
-- previous release reads; migrations-compat must fail and name the tests.
ALTER TABLE ledger.accounts RENAME COLUMN status TO state;
