-- 010_iam_memberships.down.sql
BEGIN;
DELETE FROM iam.user_groups WHERE granted_by = 'migration' AND reason = 'migrated from users.role';
COMMIT;
