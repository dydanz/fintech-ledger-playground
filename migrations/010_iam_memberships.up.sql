-- 010_iam_memberships.up.sql
-- users.role (migration 007) becomes membership: every user joins customers,
-- and users with role 'ops' also join operations. users.role itself is
-- dropped in a later migration, once nothing reads it (plan M2.4).
BEGIN;

INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
SELECT u.id, g.id, 'migration', 'migrated from users.role'
FROM users u
JOIN iam.groups g ON g.code = 'customers'
ON CONFLICT DO NOTHING;

INSERT INTO iam.user_groups (user_id, group_id, granted_by, reason)
SELECT u.id, g.id, 'migration', 'migrated from users.role'
FROM users u
JOIN iam.groups g ON g.code = 'operations'
WHERE u.role = 'ops'
ON CONFLICT DO NOTHING;

COMMIT;
