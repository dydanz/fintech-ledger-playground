-- 011_reroutes.up.sql (MOM orchestrator O2.4, T§8.4)
-- transfers.reroutes: in active mode, each failover re-runs the engine v2
-- over the routes not yet tried, with the health snapshot of that moment.
-- Each run is appended here as {after_attempt, from_index, routing}: the
-- candidates the dispatcher uses are routing's up to from_index, then that
-- run's (the last run wins). NULL: never rerouted. routing keeps the
-- decision made when the transfer was routed.
BEGIN;

ALTER TABLE transfers ADD COLUMN reroutes JSONB CHECK (reroutes IS NULL OR jsonb_typeof(reroutes) = 'array');

COMMIT;
