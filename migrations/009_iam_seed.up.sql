-- 009_iam_seed.up.sql
-- The groups and roles every install starts with (TRD §4.4). Which access
-- entries each role holds comes from the catalog sync (internal/iam/catalog):
-- an entry's roles are granted when it first appears, and super-admin is
-- granted every entry.
BEGIN;

INSERT INTO iam.roles (code, name, description, privileged, created_by) VALUES
    ('customer',    'Customer',    'A user''s own profile, account and console pages.',                 false, 'migration'),
    ('ops-viewer',  'Ops viewer',  'The console''s ops screens and their APIs, read only.',              false, 'migration'),
    ('auditor',     'Auditor',     'Read-only IAM: users, groups, roles, effective access, audit log.',  false, 'migration'),
    ('iam-admin',   'IAM admin',   'Changes groups, roles and memberships; disables users.',             true,  'migration'),
    ('super-admin', 'Super admin', 'Every access entry, including later ones. Testing and break-glass.', true,  'migration');

INSERT INTO iam.groups (code, name, description, created_by) VALUES
    ('customers',    'Customers',    'Every registered user.',                                  'migration'),
    ('operations',   'Operations',   'People who watch the ledger (formerly the ops role).',    'migration'),
    ('auditors',     'Auditors',     'People who review access and the audit log.',             'migration'),
    ('iam-admins',   'IAM admins',   'People who manage access.',                               'migration'),
    ('super-admins', 'Super admins', 'Every access entry. Created with iam-api bootstrap-superadmin.', 'migration');

INSERT INTO iam.group_roles (group_id, role_id, granted_by)
SELECT g.id, r.id, 'migration'
FROM (VALUES
        ('customers',    'customer'),
        ('operations',   'customer'), ('operations', 'ops-viewer'),
        ('auditors',     'customer'), ('auditors',   'auditor'),
        ('iam-admins',   'customer'), ('iam-admins', 'iam-admin'),
        ('super-admins', 'super-admin')
     ) AS m (group_code, role_code)
JOIN iam.groups g ON g.code = m.group_code
JOIN iam.roles  r ON r.code = m.role_code;

COMMIT;
