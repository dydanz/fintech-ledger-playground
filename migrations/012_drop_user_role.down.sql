-- 012_drop_user_role.down.sql
-- users.role comes back: 'ops' for the members of operations, 'user' for
-- everyone else.
BEGIN;
ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'user'
    CONSTRAINT users_role_valid CHECK (role IN ('user', 'ops'));
UPDATE users SET role = 'ops'
WHERE id IN (SELECT ug.user_id FROM iam.user_groups ug JOIN iam.groups g ON g.id = ug.group_id WHERE g.code = 'operations');
COMMIT;
