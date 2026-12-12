-- 013_client_policies.up.sql (MOM orchestrator O4.1, T§7, T§10.1)
-- Client routing policies: "client payments uses only bank A for BIFAST
-- until the end of the year". Added and retired by `money-out-middleware
-- policy add|retire` with who and why; each change journaled as
-- PolicyChanged (stream policy, key policy_id) and announced with
-- NOTIFY policy_changed so every instance's cache reloads within a second.
-- Rows are retired, never deleted or otherwise changed: the trigger allows
-- one UPDATE per row, the retirement, and refuses DELETE and TRUNCATE.
-- An empty bank_middlewares or rails means any; match narrows when the
-- policy applies (beneficiary_bank, service_class, amount_min/amount_max in
-- minor units, inclusive). The plan named this migration 011; 011 and 012
-- were taken by O2.4 and O3.1.
BEGIN;

CREATE TABLE client_policies (
    policy_id        UUID        PRIMARY KEY,
    client_id        TEXT        NOT NULL CHECK (client_id ~ '^[a-z0-9_-]{1,64}$'),
    kind             TEXT        NOT NULL CHECK (kind IN ('pin','prefer','exclude')),
    mode             TEXT        CHECK (mode IN ('hard','soft')),
    bank_middlewares TEXT[]      NOT NULL DEFAULT '{}',
    rails            TEXT[]      NOT NULL DEFAULT '{}' CHECK (rails <@ ARRAY['BIFAST','RTOL','SKNBI','RTGS','INTRABANK']),
    match            JSONB       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(match) = 'object'),
    on_unavailable   TEXT        CHECK (on_unavailable IN ('defer','fail')),
    valid_from       TIMESTAMPTZ NOT NULL,
    valid_until      TIMESTAMPTZ NOT NULL,
    reason           TEXT        NOT NULL CHECK (char_length(reason) BETWEEN 10 AND 500),
    created_by       TEXT        NOT NULL CHECK (char_length(created_by) BETWEEN 1 AND 100),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    retired_at       TIMESTAMPTZ,
    retired_by       TEXT        CHECK (char_length(retired_by) BETWEEN 1 AND 100),
    retire_reason    TEXT        CHECK (char_length(retire_reason) BETWEEN 10 AND 500),
    version          BIGINT      NOT NULL DEFAULT 1 CHECK (version IN (1, 2)),   -- = the PolicyChanged stream_version: 1 added, 2 retired
    CHECK (valid_until > valid_from),
    CHECK ((kind = 'pin') = (mode IS NOT NULL)),
    CHECK ((kind = 'pin' AND mode = 'hard') = (on_unavailable IS NOT NULL)),
    CHECK (cardinality(bank_middlewares) + cardinality(rails) > 0),
    CHECK ((retired_at IS NULL) = (retired_by IS NULL) AND (retired_at IS NULL) = (retire_reason IS NULL)),
    CHECK ((retired_at IS NULL) = (version = 1))
);
-- The cache's reload and the conflict check read a client's live rows.
CREATE INDEX client_policies_live_idx ON client_policies (client_id, valid_until) WHERE retired_at IS NULL;

CREATE FUNCTION client_policies_retire_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN -- OLD exists only for row triggers
        IF OLD.retired_at IS NULL AND NEW.retired_at IS NOT NULL AND NEW.version = OLD.version + 1
           AND (NEW.policy_id, NEW.client_id, NEW.kind, NEW.mode, NEW.bank_middlewares, NEW.rails, NEW.match, NEW.on_unavailable,
                NEW.valid_from, NEW.valid_until, NEW.reason, NEW.created_by, NEW.created_at)
               IS NOT DISTINCT FROM
               (OLD.policy_id, OLD.client_id, OLD.kind, OLD.mode, OLD.bank_middlewares, OLD.rails, OLD.match, OLD.on_unavailable,
                OLD.valid_from, OLD.valid_until, OLD.reason, OLD.created_by, OLD.created_at) THEN
            RETURN NEW; -- retiring it, once
        END IF;
    END IF;
    RAISE EXCEPTION 'client_policies rows are retired, never changed or deleted (% not allowed)', TG_OP;
END $$;
CREATE TRIGGER client_policies_retire_only BEFORE UPDATE OR DELETE ON client_policies
    FOR EACH ROW EXECUTE FUNCTION client_policies_retire_only();
CREATE TRIGGER client_policies_no_truncate BEFORE TRUNCATE ON client_policies
    FOR EACH STATEMENT EXECUTE FUNCTION client_policies_retire_only();

COMMIT;
