-- 009_payout_adapter.up.sql (spec/money-out TRD §2.1, §2.3)
-- payout-adapter's own schema in the core database: each payout and its
-- stage, the adapter's transactional outbox (do_transfer commands and
-- acknowledgements), and the results it has applied. The adapter touches the
-- ledger only through ledger-api.
BEGIN;

CREATE SCHEMA payout;

CREATE TABLE payout.payouts (
    transfer_id          UUID        PRIMARY KEY,                 -- the caller's id: the idempotency key (T§2.1)
    request_hash         TEXT        NOT NULL,                    -- SHA-256 of the canonical request: a reused id with another body is refused
    client_id            TEXT        NOT NULL,
    account_id           UUID        NOT NULL,                    -- the core account debited
    amount               BIGINT      NOT NULL CHECK (amount > 0), -- minor units; never a float
    currency             CHAR(3)     NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    bank_code            TEXT        NOT NULL CHECK (bank_code ~ '^[0-9]{3}$'),
    account_no           TEXT        NOT NULL CHECK (account_no ~ '^[0-9]{5,34}$'),
    metadata             JSONB,                                   -- the caller's, passed to MOM in the command
    -- DEBITING: recorded, the debit not yet settled (retried with the same key).
    -- REFUSED: the core refused the debit; no command was sent.
    -- REQUESTED: debited, do_transfer in the outbox (one, in the same transaction).
    -- SUCCEEDED / RELEASING / RELEASED: the result applied (M5.2).
    stage                TEXT        NOT NULL CHECK (stage IN ('DEBITING','REFUSED','REQUESTED','SUCCEEDED','RELEASING','RELEASED')),
    debit_transaction_id UUID,                                    -- the core's debit (SETTLED)
    refusal_status       INT,                                     -- ledger-api's HTTP status for a refusal
    refusal_code         TEXT,                                    -- and its error code, e.g. insufficient_funds
    debit_attempts       INT         NOT NULL DEFAULT 0 CHECK (debit_attempts >= 0),
    next_attempt_at      TIMESTAMPTZ NOT NULL DEFAULT now(),      -- when a DEBITING payout is retried
    result_event_id      UUID,                                    -- the money-out.results.v1 event applied (M5.2)
    result_status        TEXT        CHECK (result_status IN ('SUCCEEDED','FAILED')),
    void_transaction_id  UUID,                                    -- the core's void, on FAILED (M5.2)
    trace_id             TEXT        NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT payouts_requested_has_debit CHECK (stage IN ('DEBITING','REFUSED') OR debit_transaction_id IS NOT NULL),
    CONSTRAINT payouts_refused_has_code    CHECK (stage <> 'REFUSED' OR (refusal_status IS NOT NULL AND refusal_code IS NOT NULL)),
    CONSTRAINT payouts_released_has_void   CHECK (stage <> 'RELEASED' OR void_transaction_id IS NOT NULL)
);
CREATE INDEX payouts_debiting_idx ON payout.payouts (next_attempt_at) WHERE stage = 'DEBITING';

-- As ledger.outbox (TRD L§7.3): the relay publishes in id order, at least
-- once; consumers deduplicate on event_id.
CREATE TABLE payout.outbox (
    id           BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id     UUID        NOT NULL UNIQUE,
    topic        TEXT        NOT NULL,
    msg_key      TEXT        NOT NULL,                  -- transfer_id
    payload      JSONB       NOT NULL,                  -- the envelope
    headers      JSONB       NOT NULL,                  -- traceparent, event_type, schema_version
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ
);
CREATE INDEX outbox_unpublished_idx ON payout.outbox (id) WHERE published_at IS NULL;

-- Results applied, by event_id (M5.2): a redelivered result is recognised.
CREATE TABLE payout.processed_events (
    event_id     UUID        PRIMARY KEY,
    topic        TEXT        NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMIT;
