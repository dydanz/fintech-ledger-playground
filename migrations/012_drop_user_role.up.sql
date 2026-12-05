-- 012_drop_user_role.up.sql
-- users.role (migration 007) is replaced by membership in iam groups:
-- migration 010 put every 'ops' user in operations, and since IAM M2.4
-- nothing reads the column (spec/2026-12-05 Development Plan - IAM M2.4).
-- user_role_changes stays, frozen: the record of the grants made with
-- grant-role, which is gone too.
BEGIN;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_role_valid;
ALTER TABLE users DROP COLUMN role;
COMMIT;
