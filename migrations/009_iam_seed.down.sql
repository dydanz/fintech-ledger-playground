-- 009_iam_seed.down.sql
BEGIN;
DELETE FROM iam.group_roles WHERE granted_by = 'migration';
DELETE FROM iam.groups WHERE created_by = 'migration';
DELETE FROM iam.roles  WHERE created_by = 'migration';
COMMIT;
