-- 005_recon.up.sql (spec/money-out TRD §8, P§3.7)
-- Daily reconciliation. A run per business date (WIB) and its totals; the
-- exceptions it raised. Both are append-only: a run is written once when it
-- starts and once when it finishes, an exception once. Reconciliation reports
-- and flags; it never moves money or changes a terminal state.
BEGIN;

CREATE TABLE recon_runs (
    id            BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    business_date DATE        NOT NULL,                 -- D, a WIB calendar day
    trigger       TEXT        NOT NULL CHECK (trigger IN ('schedule', 'cli')),
    status        TEXT        NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'ok', 'failed')),
    totals        JSONB,                                -- count, amount, matched, mismatched, by bank middleware and rail, per check
    error         TEXT,                                 -- why a failed run stopped
    started_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at   TIMESTAMPTZ,
    CONSTRAINT recon_runs_finished CHECK ((status = 'running') = (finished_at IS NULL))
);
CREATE INDEX recon_runs_date_idx ON recon_runs (business_date, id DESC);

CREATE TABLE recon_exceptions (
    id              BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id          BIGINT      NOT NULL REFERENCES recon_runs (id),
    business_date   DATE        NOT NULL,
    transfer_id     UUID        NOT NULL,
    check_no        SMALLINT    NOT NULL CHECK (check_no BETWEEN 1 AND 5),
    type            TEXT        NOT NULL CHECK (type IN ('bank_status_mismatch', 'core_ack_missing', 'core_entry_missing',
                                    'core_entry_mismatch', 'command_missing', 'journal_mismatch', 'stale')),
    mom_value       TEXT        NOT NULL,
    external_value  TEXT        NOT NULL,
    bank_middleware TEXT,
    rail            TEXT,
    attempt_no      INT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- A re-run of a date raises nothing it raised before (TRD §8: idempotent).
CREATE UNIQUE INDEX recon_exceptions_once ON recon_exceptions (business_date, transfer_id, type, coalesce(attempt_no, 0), mom_value, external_value);
CREATE INDEX recon_exceptions_transfer_idx ON recon_exceptions (transfer_id);

CREATE FUNCTION recon_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME = 'recon_runs' AND TG_OP = 'UPDATE' THEN -- OLD exists only for row triggers
        IF OLD.status = 'running' AND NEW.id = OLD.id AND NEW.business_date = OLD.business_date
           AND NEW.trigger = OLD.trigger AND NEW.started_at = OLD.started_at THEN
            RETURN NEW; -- finishing a run, once
        END IF;
    END IF;
    RAISE EXCEPTION '% is append-only (% not allowed)', TG_TABLE_NAME, TG_OP;
END $$;
CREATE TRIGGER recon_runs_append_only BEFORE UPDATE OR DELETE ON recon_runs FOR EACH ROW EXECUTE FUNCTION recon_append_only();
CREATE TRIGGER recon_exceptions_append_only BEFORE UPDATE OR DELETE ON recon_exceptions FOR EACH ROW EXECUTE FUNCTION recon_append_only();
CREATE TRIGGER recon_runs_no_truncate BEFORE TRUNCATE ON recon_runs FOR EACH STATEMENT EXECUTE FUNCTION recon_append_only();
CREATE TRIGGER recon_exceptions_no_truncate BEFORE TRUNCATE ON recon_exceptions FOR EACH STATEMENT EXECUTE FUNCTION recon_append_only();

-- A transfer parked by reconciliation (a mismatch on a transfer that isn't
-- final yet) waits for ops, like a late event.
ALTER TABLE transfers DROP CONSTRAINT transfers_review_reason_check,
    ADD CONSTRAINT transfers_review_reason_check CHECK (review_reason IN ('inquiry_deadline', 'late_event', 'recon'));

COMMIT;
