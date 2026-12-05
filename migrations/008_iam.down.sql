-- 008_iam.down.sql
BEGIN;
DROP SCHEMA iam CASCADE;
ALTER TABLE users
    DROP CONSTRAINT users_disabled_at,
    DROP COLUMN password_changed_at,
    DROP COLUMN disabled_at,
    DROP COLUMN status;
COMMIT;
