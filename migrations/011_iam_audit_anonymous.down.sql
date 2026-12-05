-- 011_iam_audit_anonymous.down.sql
-- Fails while anonymous rows exist: audit_log is append-only, so they can't
-- be removed, and the old constraint can't hold over them.

BEGIN;

ALTER TABLE iam.audit_log DROP CONSTRAINT audit_log_actor_kind_valid;
ALTER TABLE iam.audit_log ADD CONSTRAINT audit_log_actor_kind_valid
    CHECK (actor_kind IN ('user', 'system', 'cli'));

COMMIT;
