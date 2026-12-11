-- 010_route_health.up.sql (MOM orchestrator O2.2, T§5.3, T§10.1)
-- Each route's state (healthy, degraded, down), shared by every MOM
-- instance and changed by compare-and-set on version, each change journaled
-- as RouteHealthChanged (stream route, key <bank_middleware>/<rail>, like
-- breakers). drained_* is an operator's `route drain`. A route without a
-- row is healthy and not drained.
-- transfers.routing_shadow and routing_mode are for shadow mode (O2.3):
-- routing keeps the decision that acted, routing_shadow the other one.
BEGIN;

CREATE TABLE route_health (
    bank_middleware TEXT        NOT NULL,
    rail            TEXT        NOT NULL CHECK (rail IN ('BIFAST','RTOL','SKNBI','RTGS','INTRABANK')),
    state           TEXT        NOT NULL DEFAULT 'healthy' CHECK (state IN ('healthy','degraded','down')),
    since           TIMESTAMPTZ NOT NULL DEFAULT now(),
    reason          TEXT        NOT NULL DEFAULT '',            -- why it entered state (catalog: transfer.route_health)
    drained_by      TEXT,
    drain_reason    TEXT,
    drained_at      TIMESTAMPTZ,
    version         BIGINT      NOT NULL DEFAULT 0 CHECK (version >= 0),   -- = the RouteHealthChanged stream_version
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (bank_middleware, rail),
    CHECK ((drained_by IS NULL) = (drained_at IS NULL) AND (drained_by IS NULL) = (drain_reason IS NULL)),
    CHECK (drain_reason IS NULL OR char_length(drain_reason) BETWEEN 10 AND 500)
);

ALTER TABLE transfers
    ADD COLUMN routing_shadow JSONB,
    ADD COLUMN routing_mode   TEXT CHECK (routing_mode IN ('v1','shadow','active'));

COMMIT;
