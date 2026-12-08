import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { mockFetch, renderApp, signInAs } from '../test/render';
import { SEARCH_DEBOUNCE_MS } from './Users';

const T = '2026-12-01T08:00:00Z';
const ADMIN = '00000000-0000-4000-8000-0000000000aa';
const ANN = '00000000-0000-4000-8000-000000000001';
const BOB = '00000000-0000-4000-8000-000000000002';

const role = (id: string, code: string, privileged = false, extra: object = {}) => ({
  id,
  code,
  name: code,
  description: '',
  privileged,
  created_by: 'cli',
  created_at: T,
  access: 3,
  groups: [],
  ...extra,
});
const roles = { status: 200, body: { roles: [role('r-cust', 'customer'), role('r-aud', 'auditor'), role('r-iam', 'iam-admin', true), role('r-sup', 'super-admin', true)] } };
const groupSummary = (id: string, code: string, roleCodes: string[]) => ({
  id,
  code,
  name: code,
  description: '',
  created_by: 'cli',
  created_at: T,
  members: 1,
  roles: roleCodes,
});
const groups = {
  status: 200,
  body: { groups: [groupSummary('g-cust', 'customers', ['customer']), groupSummary('g-iam', 'iam-admins', ['customer', 'iam-admin'])] },
};
const member = (user_id: string, email: string, extra: object = {}) => ({
  user_id,
  email,
  full_name: '',
  status: 'active',
  expires_at: null,
  expired: false,
  granted_by: ADMIN,
  granted_at: T,
  reason: 'OPS-1 joined',
  ...extra,
});
const roleRef = (id: string, code: string, privileged = false) => ({ id, code, name: code, privileged, granted_by: 'cli', granted_at: T });
const groupDetail = (id: string, code: string, roleList: object[]) => ({
  ...groupSummary(id, code, []),
  member_list: [member(ANN, 'ann@example.com')],
  role_list: roleList,
});
const entry = (id: string, code: string, extra: object = {}) => ({
  id,
  code,
  kind: 'api',
  service: 'iam-api',
  method: 'GET',
  path: `/api/v1/iam/${code}`,
  description: `read ${code}`,
  retired_at: null,
  ...extra,
});

const type = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } });
const reason = (d: HTMLElement, value = 'IAM-42 quarterly access review') => type(within(d).getByRole('textbox', { name: 'Reason' }), value);

describe('Groups', () => {
  it('lists the groups, and marks one holding a privileged role', async () => {
    signInAs('auditor');
    mockFetch({ 'GET /iam/groups': groups, 'GET /iam/roles': roles });
    renderApp('/iam/groups');
    const table = await screen.findByRole('table', { name: 'Groups' });
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getByRole('link', { name: 'customers' })).toHaveAttribute('href', '/iam/groups/g-cust');
    await within(rows[1]).findByText('Privileged');
    expect(within(rows[0]).queryByText('Privileged')).not.toBeInTheDocument();
    // An auditor reads only.
    expect(screen.queryByRole('button', { name: 'New group' })).not.toBeInTheDocument();
  });

  it('shows a code that exists on the code field, and opens a created group', async () => {
    signInAs('admin');
    let n = 0;
    const calls = mockFetch({
      'GET /iam/groups': groups,
      'GET /iam/roles': roles,
      'POST /iam/groups': () =>
        ++n === 1
          ? { status: 409, body: { error: { code: 'conflict', message: 'a group or role with that code exists' } } }
          : { status: 201, body: { id: 'g-new', code: 'payments-ops', name: 'Payments ops', description: '' } },
      'GET /iam/groups/g-new': { status: 200, body: { ...groupDetail('g-new', 'payments-ops', []), member_list: [] } },
    });
    renderApp('/iam/groups');
    fireEvent.click(await screen.findByRole('button', { name: 'New group' }));
    const d = await screen.findByRole('dialog', { name: 'New group' });
    type(within(d).getByRole('textbox', { name: 'Code' }), 'customers');
    type(within(d).getByRole('textbox', { name: 'Name' }), 'Payments ops');
    reason(d);
    fireEvent.click(within(d).getByRole('button', { name: 'Create group' }));
    const code = within(d).getByRole('textbox', { name: 'Code' });
    await waitFor(() => expect(code).toHaveAttribute('aria-invalid', 'true'));
    expect(within(d).getByRole('alert')).toHaveTextContent('A group or role with this code already exists.');
    expect(within(d).getAllByRole('alert')).toHaveLength(1); // on the field, not as a sentence too

    type(code, 'payments-ops');
    expect(code).not.toHaveAttribute('aria-invalid');
    fireEvent.click(within(d).getByRole('button', { name: 'Create group' }));
    expect(await screen.findByRole('heading', { level: 1, name: 'payments-ops' })).toBeInTheDocument();
    expect(calls.filter((c) => c.method === 'POST').at(-1)?.body).toEqual({
      code: 'payments-ops',
      name: 'Payments ops',
      description: '',
      reason: 'IAM-42 quarterly access review',
    });
  });

  it('refuses a bad code before sending', async () => {
    signInAs('admin');
    const calls = mockFetch({ 'GET /iam/groups': groups, 'GET /iam/roles': roles });
    renderApp('/iam/groups');
    fireEvent.click(await screen.findByRole('button', { name: 'New group' }));
    const d = await screen.findByRole('dialog', { name: 'New group' });
    type(within(d).getByRole('textbox', { name: 'Code' }), 'Payments Ops');
    type(within(d).getByRole('textbox', { name: 'Name' }), 'Payments ops');
    reason(d);
    fireEvent.click(within(d).getByRole('button', { name: 'Create group' }));
    expect(await within(d).findByRole('alert')).toHaveTextContent('The code must be 2–50 lower-case letters');
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
  });
});

describe('Group', () => {
  const routes = (detail: object) => ({
    'GET /iam/groups/g-1': { status: 200, body: detail },
    'GET /iam/roles': roles,
    'GET /iam/users?q=bob&status=active': {
      status: 200,
      body: { users: [{ id: BOB, email: 'bob@example.com', full_name: 'Bob', status: 'active', groups: [], created_at: T, disabled_at: null }] },
    },
    [`PUT /iam/groups/g-1/members/${BOB}`]: { status: 200, body: { cache: 'fresh' } },
    [`DELETE /iam/groups/g-1/members/${ANN}`]: { status: 204 },
    'PUT /iam/groups/g-1/roles/r-iam': { status: 200, body: { cache: 'fresh' } },
    'PUT /iam/groups/g-1/roles/r-aud': { status: 200, body: { cache: 'fresh' } },
    'DELETE /iam/groups/g-1/roles/r-cust': { status: 204 },
  });

  it('shows an auditor the members and roles, and no action', async () => {
    signInAs('auditor');
    mockFetch(routes(groupDetail('g-1', 'payments-ops', [roleRef('r-cust', 'customer')])));
    renderApp('/iam/groups/g-1');
    const members = await screen.findByRole('table', { name: 'Members' });
    expect(within(members).getByRole('link', { name: 'ann@example.com' })).toHaveAttribute('href', `/iam/users/${ANN}`);
    expect(within(screen.getByRole('table', { name: 'Roles' })).getByRole('link', { name: 'customer' })).toHaveAttribute('href', '/iam/roles/r-cust');
    expect(screen.queryByRole('button', { name: /Edit|Add member|Add role|Change expiry|Remove/ })).not.toBeInTheDocument();
  });

  it('adds a member found by search, with a reason', async () => {
    signInAs('admin');
    const calls = mockFetch(routes(groupDetail('g-1', 'payments-ops', [roleRef('r-cust', 'customer')])));
    renderApp('/iam/groups/g-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Add member' }));
    const d = await screen.findByRole('dialog', { name: 'Add member' });
    expect(within(d).queryByTestId('privileged-warning')).not.toBeInTheDocument();
    type(within(d).getByRole('searchbox', { name: 'Find a user' }), 'bob');
    const select = within(d).getByRole('combobox', { name: 'User' });
    await within(select).findByRole('option', { name: 'bob@example.com (Bob)' }, { timeout: SEARCH_DEBOUNCE_MS + 1000 });
    fireEvent.change(select, { target: { value: BOB } });
    reason(d, 'PAY-9 new on-call engineer');
    fireEvent.click(within(d).getByRole('button', { name: 'Add member' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: `/iam/groups/g-1/members/${BOB}`, body: { reason: 'PAY-9 new on-call engineer' } });
  });

  it('removes a member, saying what it does', async () => {
    signInAs('admin');
    const calls = mockFetch(routes(groupDetail('g-1', 'payments-ops', [])));
    renderApp('/iam/groups/g-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Remove ann@example.com' }));
    const d = await screen.findByRole('dialog', { name: 'Remove member' });
    expect(d).toHaveAccessibleDescription('ann@example.com leaves payments-ops, and loses its access on their next request.');
    reason(d, 'PAY-10 moved to another team');
    fireEvent.click(within(d).getByRole('button', { name: 'Remove' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'DELETE')?.body).toEqual({ reason: 'PAY-10 moved to another team' });
  });

  it('warns before adding a member to a group holding a privileged role', async () => {
    signInAs('admin');
    mockFetch(routes(groupDetail('g-1', 'iam-admins', [roleRef('r-cust', 'customer'), roleRef('r-iam', 'iam-admin', true)])));
    renderApp('/iam/groups/g-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Add member' }));
    const d = await screen.findByRole('dialog', { name: 'Add member' });
    expect(within(d).getByTestId('privileged-warning')).toHaveTextContent(
      'iam-admins holds the privileged role iam-admin. This takes effect at once, and raises the iam-privileged-grant ticket for review.',
    );
  });

  it('warns when the role chosen is privileged, and not otherwise', async () => {
    signInAs('admin');
    const calls = mockFetch(routes(groupDetail('g-1', 'payments-ops', [roleRef('r-cust', 'customer')])));
    renderApp('/iam/groups/g-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Add role' }));
    const d = await screen.findByRole('dialog', { name: 'Add role' });
    const select = within(d).getByRole('combobox', { name: 'Role' });
    await within(select).findByRole('option', { name: 'iam-admin (iam-admin), privileged' });
    // The role the group holds already isn't offered.
    expect(within(select).queryByRole('option', { name: /^customer/ })).not.toBeInTheDocument();
    fireEvent.change(select, { target: { value: 'r-aud' } });
    expect(within(d).queryByTestId('privileged-warning')).not.toBeInTheDocument();
    fireEvent.change(select, { target: { value: 'r-iam' } });
    expect(within(d).getByTestId('privileged-warning')).toHaveTextContent('iam-admin is a privileged role.');
    reason(d, 'IAM-50 second admin group');
    fireEvent.click(within(d).getByRole('button', { name: 'Add role' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'PUT')?.path).toBe('/iam/groups/g-1/roles/r-iam');
  });

  it('removes a role, with the reason in the DELETE body', async () => {
    signInAs('admin');
    const calls = mockFetch(routes(groupDetail('g-1', 'payments-ops', [roleRef('r-cust', 'customer')])));
    renderApp('/iam/groups/g-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Remove role customer' }));
    const d = await screen.findByRole('dialog', { name: 'Remove role' });
    expect(d).toHaveAccessibleDescription(/its members lose this access on their next request/);
    reason(d, 'PAY-11 role no longer needed');
    fireEvent.click(within(d).getByRole('button', { name: 'Remove' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'DELETE')).toMatchObject({ path: '/iam/groups/g-1/roles/r-cust', body: { reason: 'PAY-11 role no longer needed' } });
  });
});

describe('the user page', () => {
  it('warns before adding the user to a group holding a privileged role', async () => {
    signInAs('admin');
    mockFetch({
      [`GET /iam/users/${BOB}`]: {
        status: 200,
        body: { id: BOB, email: 'bob@example.com', full_name: '', status: 'active', groups: [], created_at: T, disabled_at: null, bio: '', password_changed_at: null, memberships: [], access: [] },
      },
      'GET /iam/groups': groups,
      'GET /iam/roles': roles,
    });
    renderApp(`/iam/users/${BOB}`);
    fireEvent.click(await screen.findByRole('button', { name: 'Add to group' }));
    const d = await screen.findByRole('dialog', { name: 'Add to group' });
    const select = within(d).getByRole('combobox', { name: 'Group' });
    await within(select).findByRole('option', { name: 'iam-admins (iam-admins)' });
    fireEvent.change(select, { target: { value: 'g-cust' } });
    expect(within(d).queryByTestId('privileged-warning')).not.toBeInTheDocument();
    fireEvent.change(select, { target: { value: 'g-iam' } });
    await within(d).findByTestId('privileged-warning');
    expect(within(d).getByTestId('privileged-warning')).toHaveTextContent('iam-admins holds the privileged role iam-admin.');
  });
});

describe('Roles and Role', () => {
  const access = [
    entry('a-1', 'iam.users.list'),
    entry('a-2', 'iam.users.get'),
    entry('a-3', 'iam.audit.list'),
    entry('a-old', 'iam.old.thing', { retired_at: '2026-11-01T00:00:00Z' }),
    entry('a-p', 'page.iam.users', { kind: 'page', method: null, path: '/iam/users', service: 'ledger-console' }),
  ];
  const roleDetail = (id: string, code: string, privileged = false) => ({
    ...role(id, code, privileged),
    access: 1,
    access_list: [{ ...entry('a-1', 'iam.users.list'), granted_by: 'cli', granted_at: T }],
    group_list: [{ id: 'g-aud', code: 'auditors', name: 'Auditors' }],
  });
  const routes = (detail: object) => ({
    'GET /iam/roles': roles,
    'GET /iam/roles/r-1': { status: 200, body: detail },
    'GET /iam/access': { status: 200, body: { access } },
    'PUT /iam/roles/r-1/access/a-3': { status: 200, body: { cache: 'fresh' } },
    'DELETE /iam/roles/r-1/access/a-1': { status: 204 },
  });

  it('lists the roles with the privileged mark', async () => {
    signInAs('auditor');
    mockFetch({ 'GET /iam/roles': roles });
    renderApp('/iam/roles');
    const table = await screen.findByRole('table', { name: 'Roles' });
    const rows = within(table).getAllByRole('row').slice(1);
    expect(rows.map((r) => within(r).queryByText('Privileged') !== null)).toEqual([false, false, true, true]);
    expect(screen.queryByRole('button', { name: 'New role' })).not.toBeInTheDocument();
  });

  it('creates a privileged role, sending privileged', async () => {
    signInAs('admin');
    const calls = mockFetch({
      'POST /iam/roles': { status: 201, body: { id: 'r-1', code: 'payments-admin', name: 'Payments admin', description: '', privileged: true } },
      ...routes(roleDetail('r-1', 'payments-admin', true)),
    });
    renderApp('/iam/roles');
    fireEvent.click(await screen.findByRole('button', { name: 'New role' }));
    const d = await screen.findByRole('dialog', { name: 'New role' });
    type(within(d).getByRole('textbox', { name: 'Code' }), 'payments-admin');
    type(within(d).getByRole('textbox', { name: 'Name' }), 'Payments admin');
    const box = within(d).getByRole('checkbox', { name: 'Privileged' });
    expect(box).toHaveAccessibleDescription(/Fixed once created/);
    fireEvent.click(box);
    reason(d, 'PAY-12 admins for payouts');
    fireEvent.click(within(d).getByRole('button', { name: 'Create role' }));
    await screen.findByRole('heading', { level: 1, name: 'payments-admin' });
    expect(calls.find((c) => c.method === 'POST')?.body).toMatchObject({ code: 'payments-admin', privileged: true, reason: 'PAY-12 admins for payouts' });
  });

  it('groups the access by service and kind, and lists the groups', async () => {
    signInAs('auditor');
    mockFetch(routes(roleDetail('r-1', 'auditor')));
    renderApp('/iam/roles/r-1');
    const t = await screen.findByRole('table', { name: 'iam-api · APIs' });
    expect(within(t).getByText('GET /api/v1/iam/iam.users.list')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Auditors' })).toHaveAttribute('href', '/iam/groups/g-aud');
    expect(screen.queryByRole('button', { name: /Edit|Grant access|Revoke/ })).not.toBeInTheDocument();
  });

  it('offers only live entries the role lacks, filtered, and grants one', async () => {
    signInAs('admin');
    const calls = mockFetch(routes(roleDetail('r-1', 'auditor')));
    renderApp('/iam/roles/r-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Grant access' }));
    const d = await screen.findByRole('dialog', { name: 'Grant access' });
    await within(d).findByRole('radio', { name: /iam\.users\.get/ });
    const offered = () => within(d).getAllByRole('radio').map((r) => (r as HTMLInputElement).value);
    // Not the retired entry, not the one held already.
    expect(offered()).toEqual(['a-3', 'a-2', 'a-p']);
    type(within(d).getByRole('searchbox', { name: 'Filter entries' }), 'audit');
    expect(offered()).toEqual(['a-3']);
    type(within(d).getByRole('searchbox', { name: 'Filter entries' }), '');
    fireEvent.change(within(d).getByRole('combobox', { name: 'Kind' }), { target: { value: 'page' } });
    expect(offered()).toEqual(['a-p']);
    fireEvent.change(within(d).getByRole('combobox', { name: 'Kind' }), { target: { value: '' } });
    fireEvent.click(within(d).getByRole('radio', { name: /iam\.audit\.list/ }));
    expect(within(d).queryByTestId('privileged-warning')).not.toBeInTheDocument();
    reason(d, 'AUD-3 auditors read the audit log');
    fireEvent.click(within(d).getByRole('button', { name: 'Grant' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'PUT')).toMatchObject({ path: '/iam/roles/r-1/access/a-3', body: { reason: 'AUD-3 auditors read the audit log' } });
  });

  it('warns before a grant to a privileged role', async () => {
    signInAs('admin');
    mockFetch(routes(roleDetail('r-1', 'iam-admin', true)));
    renderApp('/iam/roles/r-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Grant access' }));
    const d = await screen.findByRole('dialog', { name: 'Grant access' });
    expect(within(d).getByTestId('privileged-warning')).toHaveTextContent('iam-admin is a privileged role.');
  });

  it('revokes an entry, with the reason in the DELETE body', async () => {
    signInAs('admin');
    const calls = mockFetch(routes(roleDetail('r-1', 'auditor')));
    renderApp('/iam/roles/r-1');
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke iam.users.list' }));
    const d = await screen.findByRole('dialog', { name: 'Revoke access' });
    reason(d, 'AUD-4 not needed any more');
    fireEvent.click(within(d).getByRole('button', { name: 'Revoke' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'DELETE')?.body).toEqual({ reason: 'AUD-4 not needed any more' });
  });

  it('keeps super-admin read only, and says why', async () => {
    signInAs('super');
    mockFetch(routes(roleDetail('r-1', 'super-admin', true)));
    renderApp('/iam/roles/r-1');
    expect(await screen.findByRole('note')).toHaveTextContent('the catalog sync grants it each new one');
    expect(screen.getByRole('button', { name: 'Edit' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Grant access|Revoke/ })).not.toBeInTheDocument();
  });
});
