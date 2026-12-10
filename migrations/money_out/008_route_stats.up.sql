-- 008_route_stats.up.sql (MOM orchestrator O1.3, T§5.1, T§10.1)
-- When each attempt first heard from its route, became UNKNOWN and became
-- final, and the per-route, per-minute roll-up the route_stats job folds
-- them into. MOM reads route health from here, never from Loki.
BEGIN;

-- stats_folded records which of an attempt's changes the job has counted
-- (1 dispatched, 2 first answer, 4 final, 8 UNKNOWN), in the transaction
-- that adds them to route_stats: each is counted exactly once, whatever
-- order transactions commit in, across restarts and leader changes.
-- Attempts from before 008 have no timings and are left out (15 = all
-- folded); new attempts start at 0.
ALTER TABLE attempts
    ADD COLUMN first_answer_at TIMESTAMPTZ,
    ADD COLUMN unknown_at      TIMESTAMPTZ,
    ADD COLUMN final_at        TIMESTAMPTZ,
    ADD COLUMN stats_folded    SMALLINT NOT NULL DEFAULT 15 CHECK (stats_folded BETWEEN 0 AND 15);
ALTER TABLE attempts ALTER COLUMN stats_folded SET DEFAULT 0;
CREATE INDEX attempts_stats_pending_idx ON attempts (created_at) WHERE stats_folded & 4 = 0;

-- One row per route per minute; written only by the route_stats job, kept
-- 30 days. The histograms count samples per bucket over fixed bounds:
-- 100 ms, 250 ms, 500 ms, 1 s, 2 s, 5 s, 10 s, 20 s, 30 s, 60 s, 5 min, +inf.
CREATE TABLE route_stats (
    bank_middleware   TEXT        NOT NULL,
    rail              TEXT        NOT NULL CHECK (rail IN ('BIFAST','RTOL','SKNBI','RTGS','INTRABANK')),
    minute            TIMESTAMPTZ NOT NULL CHECK (minute = date_trunc('minute', minute)),
    calls             INT         NOT NULL DEFAULT 0 CHECK (calls >= 0),          -- attempts dispatched
    succeeded         INT         NOT NULL DEFAULT 0 CHECK (succeeded >= 0),
    failed_definitive INT         NOT NULL DEFAULT 0 CHECK (failed_definitive >= 0),
    failed_counted    INT         NOT NULL DEFAULT 0 CHECK (failed_counted >= 0), -- the route's fault, as the breaker counts it
    unknown           INT         NOT NULL DEFAULT 0 CHECK (unknown >= 0),        -- attempts that became UNKNOWN
    first_answer_hist INT[]       NOT NULL CHECK (cardinality(first_answer_hist) = 12), -- dispatch → first answer
    final_hist        INT[]       NOT NULL CHECK (cardinality(final_hist) = 12),        -- dispatch → final, attempts that reached the bank
    PRIMARY KEY (bank_middleware, rail, minute)
);
CREATE INDEX route_stats_minute_idx ON route_stats (minute);

COMMIT;
