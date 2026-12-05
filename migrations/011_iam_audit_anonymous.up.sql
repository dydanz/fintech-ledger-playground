-- 011_iam_audit_anonymous.up.sql
-- spec/2026-12-05 TRD - IAM §8, Development Plan M1.5.
-- A failed login is recorded before anyone is authenticated: its actor is
-- 'anonymous', with no actor_user_id (the user it targets is target_id).
-- audit_log_actor_user already requires no user id for any kind but 'user'.

BEGIN;

ALTER TABLE iam.audit_log DROP CONSTRAINT audit_log_actor_kind_valid;
ALTER TABLE iam.audit_log ADD CONSTRAINT audit_log_actor_kind_valid
    CHECK (actor_kind IN ('user', 'system', 'cli', 'anonymous'));

COMMIT;
