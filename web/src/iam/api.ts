import { api } from '../api/client';

// Typed calls to the IAM API (A§1.3), through the console's relay at
// /console/api/iam/*. iam-api's guard decides every call; the screens only
// hide what the user can't do.

export type UserStatus = 'active' | 'disabled';

export type UserSummary = {
  id: string;
  email: string;
  full_name: string;
  status: UserStatus;
  groups: string[];
  created_at: string;
  disabled_at: string | null;
};

export type UserPage = { users: UserSummary[]; next_cursor?: string };

export type Membership = {
  group_id: string;
  group: string;
  name: string;
  expires_at: string | null;
  expired: boolean;
  granted_by: string;
  granted_at: string;
  reason: string;
};

export type Grant = { code: string; kind: string; group: string; role: string };

export type UserDetail = UserSummary & {
  bio: string;
  password_changed_at: string | null;
  memberships: Membership[] | null;
  access: Grant[] | null;
};

export type GroupSummary = {
  id: string;
  code: string;
  name: string;
  description: string;
  created_by: string;
  created_at: string;
  members: number;
  roles: string[];
};

export type GroupMember = {
  user_id: string;
  email: string;
  full_name: string;
  status: UserStatus;
  expires_at: string | null;
  expired: boolean;
  granted_by: string;
  granted_at: string;
  reason: string;
};

export type RoleRef = { id: string; code: string; name: string; privileged: boolean; granted_by: string; granted_at: string };

export type GroupDetail = GroupSummary & { member_list: GroupMember[] | null; role_list: RoleRef[] | null };

export type RoleSummary = {
  id: string;
  code: string;
  name: string;
  description: string;
  privileged: boolean;
  created_by: string;
  created_at: string;
  access: number;
  groups: string[];
};

export type AccessEntry = {
  id: string;
  code: string;
  kind: 'api' | 'page' | string;
  service: string;
  method: string | null;
  path: string;
  description: string;
  retired_at: string | null;
};

export type RoleAccess = AccessEntry & { granted_by: string; granted_at: string };

export type RoleDetail = RoleSummary & {
  access_list: RoleAccess[] | null;
  group_list: { id: string; code: string; name: string }[] | null;
};

export type NewItem = { code: string; name: string; description: string; privileged?: boolean };
export type Created = { id: string; code: string; name: string; description: string; privileged?: boolean };

export type AuditRow = {
  id: number;
  occurred_at: string;
  actor_user_id: string | null;
  actor_kind: 'user' | 'system' | 'cli' | 'anonymous' | string;
  actor_ip: string | null;
  user_agent: string | null;
  request_id: string | null;
  action: string;
  target_type: 'user' | 'group' | 'role' | 'catalog' | string;
  target_id: string;
  before: Record<string, unknown> | null;
  after: Record<string, unknown> | null;
  reason: string | null;
};

export type AuditPage = { rows: AuditRow[] | null; next_cursor?: string };

export type AuditFilters = { actor: string; target: string; action: string; from: string; to: string };

export const AUDIT_FILTERS: (keyof AuditFilters)[] = ['actor', 'target', 'action', 'from', 'to'];

export function auditPath(f: AuditFilters, cursor: string): string {
  const p = new URLSearchParams();
  for (const k of AUDIT_FILTERS) if (f[k]) p.set(k, f[k]);
  if (cursor) p.set('cursor', cursor);
  const qs = p.toString();
  return `/iam/audit${qs ? `?${qs}` : ''}`;
}

// The actions iam-api writes (IAM API Reference §4).
export const AUDIT_ACTIONS = [
  'auth.login',
  'auth.login_failed',
  'auth.locked',
  'auth.logout',
  'user.registered',
  'user.password_changed',
  'user.disabled',
  'user.enabled',
  'session.revoked',
  'group.created',
  'group.updated',
  'group.member_added',
  'group.member_removed',
  'group.member_expired',
  'group.role_added',
  'group.role_removed',
  'role.created',
  'role.updated',
  'role.access_added',
  'role.access_removed',
  'catalog.synced',
];

// The role the catalog sync grants every entry: its grants aren't changed
// by hand (iam-api refuses with invalid_request).
export const SUPER_ADMIN_ROLE = 'super-admin';

// ChangeResult is a change's answer: {"cache"} for an addition, nothing (204)
// for the rest. "stale" means saved, but logged-in users get it at their
// next login.
export type ChangeResult = { cache?: 'fresh' | 'stale' } | undefined;

export type UserFilters = { q: string; group: string; status: string };

export function usersPath(f: UserFilters, cursor: string): string {
  const p = new URLSearchParams();
  if (f.q) p.set('q', f.q);
  if (f.group) p.set('group', f.group);
  if (f.status) p.set('status', f.status);
  if (cursor) p.set('cursor', cursor);
  const qs = p.toString();
  return `/iam/users${qs ? `?${qs}` : ''}`;
}

const seg = encodeURIComponent;

export const iam = {
  users: (f: UserFilters, cursor: string) => api<UserPage>(usersPath(f, cursor), { auth: true }),
  user: (id: string) => api<UserDetail>(`/iam/users/${seg(id)}`, { auth: true }),
  groups: () => api<{ groups: GroupSummary[] }>('/iam/groups', { auth: true }).then((r) => r.groups ?? []),

  group: (id: string) => api<GroupDetail>(`/iam/groups/${seg(id)}`, { auth: true }),
  roles: () => api<{ roles: RoleSummary[] }>('/iam/roles', { auth: true }).then((r) => r.roles ?? []),
  role: (id: string) => api<RoleDetail>(`/iam/roles/${seg(id)}`, { auth: true }),
  access: () => api<{ access: AccessEntry[] }>('/iam/access', { auth: true }).then((r) => r.access ?? []),

  audit: (f: AuditFilters, cursor: string) => api<AuditPage>(auditPath(f, cursor), { auth: true }),

  createGroup: (g: NewItem, reason: string) =>
    api<Created>('/iam/groups', { method: 'POST', auth: true, body: { code: g.code, name: g.name, description: g.description, reason } }),
  updateGroup: (id: string, name: string, description: string, reason: string) =>
    api<Created>(`/iam/groups/${seg(id)}`, { method: 'PATCH', auth: true, body: { name, description, reason } }),
  createRole: (r: NewItem, reason: string) =>
    api<Created>('/iam/roles', { method: 'POST', auth: true, body: { ...r, privileged: !!r.privileged, reason } }),
  updateRole: (id: string, name: string, description: string, reason: string) =>
    api<Created>(`/iam/roles/${seg(id)}`, { method: 'PATCH', auth: true, body: { name, description, reason } }),
  putGroupRole: (groupId: string, roleId: string, reason: string) =>
    api<ChangeResult>(`/iam/groups/${seg(groupId)}/roles/${seg(roleId)}`, { method: 'PUT', auth: true, body: { reason } }),
  deleteGroupRole: (groupId: string, roleId: string, reason: string) =>
    api<ChangeResult>(`/iam/groups/${seg(groupId)}/roles/${seg(roleId)}`, { method: 'DELETE', auth: true, body: { reason } }),
  putRoleAccess: (roleId: string, accessId: string, reason: string) =>
    api<ChangeResult>(`/iam/roles/${seg(roleId)}/access/${seg(accessId)}`, { method: 'PUT', auth: true, body: { reason } }),
  deleteRoleAccess: (roleId: string, accessId: string, reason: string) =>
    api<ChangeResult>(`/iam/roles/${seg(roleId)}/access/${seg(accessId)}`, { method: 'DELETE', auth: true, body: { reason } }),

  userAction: (id: string, action: 'disable' | 'enable' | 'sessions/revoke', reason: string) =>
    api<ChangeResult>(`/iam/users/${seg(id)}/${action}`, { method: 'POST', auth: true, body: { reason } }),

  // putMember adds a member, or sets their expiry; without expiresAt the
  // membership is permanent.
  putMember: (groupId: string, userId: string, reason: string, expiresAt?: string) =>
    api<ChangeResult>(`/iam/groups/${seg(groupId)}/members/${seg(userId)}`, {
      method: 'PUT',
      auth: true,
      body: expiresAt ? { reason, expires_at: expiresAt } : { reason },
    }),

  // deleteMember sends the reason in the body (Review Focus 3).
  deleteMember: (groupId: string, userId: string, reason: string) =>
    api<ChangeResult>(`/iam/groups/${seg(groupId)}/members/${seg(userId)}`, { method: 'DELETE', auth: true, body: { reason } }),
};
