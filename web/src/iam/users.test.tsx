import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { mockFetch, renderApp, signInAs } from '../test/render';
import { localInput } from './format';
import { SEARCH_DEBOUNCE_MS } from './Users';

const DAY = 24 * 60 * 60 * 1000;

const user = (n: number, extra: object = {}) => ({
  id: `00000000-0000-4000-8000-00000000000${n}`,
  email: `person${n}@example.com`,
  full_name: `Person ${n}`,
  status: 'active',
  groups: ['customers'],
  created_at: '2026-12-01T08:00:00Z',
  disabled_at: null,
  ...extra,
});

const groups = {
  status: 200,
  body: {
    groups: [
      { id: 'g-cust', code: 'customers', name: 'Customers', description: '', created_by: 'cli', created_at: '', members: 3, roles: ['customer'] },
      { id: 'g-aud', code: 'auditors', name: 'Auditors', description: '', created_by: 'cli', created_at: '', members: 1, roles: ['auditor'] },
    ],
  },
};

const U = '00000000-0000-4000-8000-000000000001';
const detail = (extra: object = {}) => ({
  ...user(1),
  bio: '',
  password_changed_at: null,
  memberships: [
    {
      group_id: 'g-cust',
      group: 'customers',
      name: 'Customers',
      expires_at: null,
      expired: false,
      granted_by: 'system',
      granted_at: '2026-12-01T08:00:00Z',
      reason: 'registered',
    },
    {
      group_id: 'g-ops',
      group: 'operations',
      name: 'Operations',
      expires_at: new Date(Date.now() + 12 * DAY + 3600_000).toISOString(),
      expired: false,
      granted_by: '00000000-0000-4000-8000-0000000000aa',
      granted_at: '2026-12-02T08:00:00Z',
      reason: 'OPS-12 on call this month',
    },
    {
      group_id: 'g-old',
      group: 'auditors',
      name: 'Auditors',
      expires_at: '2026-11-01T00:00:00Z',
      expired: true,
      granted_by: 'cli',
      granted_at: '2026-10-01T08:00:00Z',
      reason: 'Q3 review, now over',
    },
  ],
  access: [
    { code: 'page.my_account', kind: 'page', group: 'customers', role: 'customer' },
    { code: 'ledger.me.read', kind: 'api', group: 'customers', role: 'customer' },
    { code: 'page.monitor', kind: 'page', group: 'operations', role: 'ops-viewer' },
  ],
  ...extra,
});

const usersPath = (q: string) => `GET /iam/users${q}`;

describe('Users', () => {
  it('lists users, and Load more appends the next page from next_cursor', async () => {
    signInAs('auditor');
    const calls = mockFetch({
      'GET /iam/groups': groups,
      [usersPath('')]: { status: 200, body: { users: [user(1), user(2)], next_cursor: user(2).id } },
      [usersPath(`?cursor=${user(2).id}`)]: { status: 200, body: { users: [user(3)] } },
    });
    renderApp('/iam/users');
    const table = await screen.findByRole('table', { name: 'Users' });
    expect(within(table).getAllByRole('link').map((a) => a.textContent)).toEqual(['person1@example.com', 'person2@example.com']);
    expect(within(table).getAllByRole('link')[0]).toHaveAttribute('href', `/iam/users/${U}`);
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    await within(table).findByText('person3@example.com');
    expect(within(table).getAllByRole('link')).toHaveLength(3);
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
    expect(calls.filter((c) => c.path.startsWith('/iam/users')).map((c) => c.path)).toEqual(['/iam/users', `/iam/users?cursor=${user(2).id}`]);
  });

  it('reads its filters from the address, and sends them', async () => {
    signInAs('auditor');
    const calls = mockFetch({
      'GET /iam/groups': groups,
      [usersPath('?q=ann&group=auditors&status=disabled')]: { status: 200, body: { users: [user(4, { status: 'disabled' })] } },
    });
    renderApp('/iam/users?q=ann&group=auditors&status=disabled');
    await screen.findByText('person4@example.com');
    expect(screen.getByRole('searchbox', { name: 'Search' })).toHaveValue('ann');
    await waitFor(() => expect(screen.getByRole('combobox', { name: 'Group' })).toHaveValue('auditors'));
    expect(screen.getByRole('combobox', { name: 'Status' })).toHaveValue('disabled');
    expect(within(screen.getByRole('table', { name: 'Users' })).getByText('Disabled')).toHaveClass('c-rej');
    expect(calls.some((c) => c.path === '/iam/users?q=ann&group=auditors&status=disabled')).toBe(true);
  });

  it('puts a changed filter into the request, and the search once typing pauses', async () => {
    signInAs('auditor');
    const calls = mockFetch({
      'GET /iam/groups': groups,
      [usersPath('')]: { status: 200, body: { users: [user(1)] } },
      [usersPath('?status=active')]: { status: 200, body: { users: [user(1)] } },
      [usersPath('?q=per&status=active')]: { status: 200, body: { users: [user(2)] } },
    });
    renderApp('/iam/users');
    await screen.findByText('person1@example.com');
    fireEvent.change(screen.getByRole('combobox', { name: 'Status' }), { target: { value: 'active' } });
    await waitFor(() => expect(calls.some((c) => c.path === '/iam/users?status=active')).toBe(true));
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search' }), { target: { value: 'p' } });
    // Typing continues within the pause: nothing is sent for "p".
    await new Promise((r) => setTimeout(r, SEARCH_DEBOUNCE_MS / 3));
    expect(calls.some((c) => c.path.includes('q='))).toBe(false);
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search' }), { target: { value: 'per' } });
    await screen.findByText('person2@example.com');
    // One request for the pause, none for the keystroke before it.
    expect(calls.filter((c) => c.path.includes('q=')).map((c) => c.path)).toEqual(['/iam/users?q=per&status=active']);
  });
});

describe('expiry', () => {
  it('rounds to the nearest day, and counts hours under a day', async () => {
    const { expiry } = await import('./format');
    const now = Date.parse('2026-12-07T12:00:00Z');
    const at = (ms: number) => new Date(now + ms).toISOString();
    expect(expiry(at(30 * DAY - 60_000), false, now)).toBe('expires in 30 days');
    expect(expiry(at(DAY + 3600_000), false, now)).toBe('expires in 1 day');
    expect(expiry(at(5 * 3600_000 + 60_000), false, now)).toBe('expires in 5 hours');
    expect(expiry(at(90 * 60_000), false, now)).toBe('expires in 1 hour');
    expect(expiry(at(10 * 60_000), false, now)).toBe('expires within the hour');
    expect(expiry(at(-1), false, now)).toBe('expired');
    expect(expiry(null, false, now)).toBe('permanent');
    expect(expiry(at(DAY), true, now)).toBe('expired');
  });
});

describe('User', () => {
  it('shows the memberships with their expiry, and access by kind', async () => {
    signInAs('auditor');
    mockFetch({ [`GET /iam/users/${U}`]: { status: 200, body: detail() } });
    renderApp(`/iam/users/${U}`);
    const ms = await screen.findByRole('table', { name: 'Groups' });
    const rows = within(ms).getAllByRole('row').slice(1);
    expect(rows.map((r) => within(r).getAllByRole('cell')[1].textContent)).toEqual(['permanent', 'expires in 12 days', 'expired']);
    expect(rows[2]).toHaveAttribute('data-expired', 'true');
    expect(within(rows[0]).getByRole('link', { name: 'Customers' })).toHaveAttribute('href', '/iam/groups/g-cust');
    // A user who granted it is a link; cli and system aren't.
    expect(within(rows[1]).getByRole('link', { name: 'user …00aa' })).toHaveAttribute('href', '/iam/users/00000000-0000-4000-8000-0000000000aa');
    expect(within(rows[2]).getByText('cli')).not.toHaveAttribute('href');
    expect(within(screen.getByRole('table', { name: 'Pages' })).getAllByRole('row')).toHaveLength(3);
    expect(within(screen.getByRole('table', { name: 'APIs' })).getByText('ledger.me.read')).toBeInTheDocument();
  });

  it('shows an auditor no action at all', async () => {
    signInAs('auditor');
    mockFetch({ [`GET /iam/users/${U}`]: { status: 200, body: detail() } });
    renderApp(`/iam/users/${U}`);
    await screen.findByRole('table', { name: 'Groups' });
    expect(screen.queryByRole('heading', { name: 'Actions' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Disable|Enable|End sessions|Add to group|Change expiry|Remove/ })).not.toBeInTheDocument();
  });

  it('shows an IAM admin the actions that fit the user', async () => {
    signInAs('admin');
    mockFetch({ [`GET /iam/users/${U}`]: { status: 200, body: detail() }, 'GET /iam/groups': groups });
    renderApp(`/iam/users/${U}`);
    await screen.findByRole('heading', { name: 'Actions' });
    for (const name of ['Disable', 'End sessions', 'Add to group']) expect(screen.getByRole('button', { name })).toBeInTheDocument();
    // Enable is for a disabled user only.
    expect(screen.queryByRole('button', { name: 'Enable' })).not.toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: /^Change expiry of/ })).toHaveLength(3);
    expect(screen.getAllByRole('button', { name: /^Remove from/ })).toHaveLength(3);
  });

  it('offers Enable, not Disable, for a disabled user', async () => {
    signInAs('admin');
    mockFetch({ [`GET /iam/users/${U}`]: { status: 200, body: detail({ status: 'disabled', disabled_at: '2026-12-05T08:00:00Z' }) } });
    renderApp(`/iam/users/${U}`);
    expect(await screen.findByRole('button', { name: 'Enable' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Disable' })).not.toBeInTheDocument();
  });
});

describe('ReasonDialog', () => {
  async function openDisable(reply: { status: number; body?: unknown }) {
    signInAs('admin');
    const calls = mockFetch({
      [`GET /iam/users/${U}`]: { status: 200, body: detail() },
      'GET /iam/groups': groups,
      [`POST /iam/users/${U}/disable`]: reply,
    });
    renderApp(`/iam/users/${U}`);
    fireEvent.click(await screen.findByRole('button', { name: 'Disable' }));
    const dialog = await screen.findByRole('dialog', { name: 'Disable user' });
    return { calls, dialog };
  }

  it('keeps the button disabled under 10 characters, and sends the trimmed reason', async () => {
    const { calls, dialog } = await openDisable({ status: 204 });
    expect(dialog).toHaveAccessibleDescription(/Ends every session of person1@example.com/);
    const reason = within(dialog).getByRole('textbox', { name: 'Reason' });
    const submit = within(dialog).getByRole('button', { name: 'Disable' });
    expect(submit).toBeDisabled();
    fireEvent.change(reason, { target: { value: '   123456789   ' } }); // 9 after trimming
    expect(submit).toBeDisabled();
    expect(within(dialog).getByText('9 / 500 characters, at least 10')).toBeInTheDocument();
    fireEvent.change(reason, { target: { value: '  SEC-41 left  ' } }); // 11 after trimming
    expect(submit).toBeEnabled();
    fireEvent.click(submit);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    const post = calls.find((c) => c.method === 'POST');
    expect(post?.path).toBe(`/iam/users/${U}/disable`);
    expect(post?.body).toEqual({ reason: 'SEC-41 left' });
    // The user is read again after the change.
    expect(calls.filter((c) => c.path === `/iam/users/${U}`).length).toBeGreaterThan(1);
  });

  it('refuses more than 500 characters', async () => {
    const { dialog } = await openDisable({ status: 204 });
    fireEvent.change(within(dialog).getByRole('textbox', { name: 'Reason' }), { target: { value: 'x'.repeat(501) } });
    expect(within(dialog).getByRole('button', { name: 'Disable' })).toBeDisabled();
  });

  // Review Focus 5 (M4): the admin's own access, refused by iam-api.
  it.each([
    ['self_change', 403, "You can't change your own access. Ask another administrator to make this change."],
    ['last_admin', 409, 'Nothing changed: iam-admins and super-admins must each keep at least one active member.'],
    ['session_store_unavailable', 503, "Nothing changed: sessions couldn't be updated. Try again in a moment."],
  ])('shows %s as a sentence, and stays open', async (code, status, sentence) => {
    const { dialog } = await openDisable({ status, body: { error: { code, message: 'from iam-api' } } });
    fireEvent.change(within(dialog).getByRole('textbox', { name: 'Reason' }), { target: { value: 'SEC-41 offboarding' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Disable' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(sentence);
    expect(screen.getByRole('dialog', { name: 'Disable user' })).toBeInTheDocument();
  });

  it('says so when the change is saved but sessions are stale', async () => {
    signInAs('admin');
    const calls = mockFetch({
      [`GET /iam/users/${U}`]: { status: 200, body: detail() },
      'GET /iam/groups': groups,
      [`PUT /iam/groups/g-aud/members/${U}`]: { status: 200, body: { cache: 'stale' } },
    });
    renderApp(`/iam/users/${U}`);
    fireEvent.click(await screen.findByRole('button', { name: 'Add to group' }));
    const dialog = await screen.findByRole('dialog', { name: 'Add to group' });
    const select = within(dialog).getByRole('combobox', { name: 'Group' });
    await within(select).findByRole('option', { name: 'Auditors (auditors)' });
    // Customers is already a membership, so it isn't offered.
    expect(within(select).queryByRole('option', { name: /customers/ })).not.toBeInTheDocument();
    fireEvent.change(select, { target: { value: 'g-aud' } });
    fireEvent.change(within(dialog).getByRole('textbox', { name: 'Reason' }), { target: { value: 'AUD-7 year-end review' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Add to group' }));
    expect(await within(dialog).findByRole('status')).toHaveTextContent('Saved. Users who are logged in now get this access at their next login');
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({ reason: 'AUD-7 year-end review' });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('refuses an expiry 91 days out before sending, and sends one 30 days out', async () => {
    signInAs('admin');
    const calls = mockFetch({
      [`GET /iam/users/${U}`]: { status: 200, body: detail() },
      'GET /iam/groups': groups,
      [`PUT /iam/groups/g-ops/members/${U}`]: { status: 200, body: { cache: 'fresh' } },
    });
    renderApp(`/iam/users/${U}`);
    fireEvent.click(await screen.findByRole('button', { name: 'Change expiry of operations' }));
    const dialog = await screen.findByRole('dialog', { name: 'Change expiry' });
    const expires = within(dialog).getByLabelText('Expires');
    fireEvent.change(expires, { target: { value: localInput(Date.now() + 91 * DAY) } });
    fireEvent.change(within(dialog).getByRole('textbox', { name: 'Reason' }), { target: { value: 'OPS-12 extended' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Change expiry' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('The expiry must be at most 90 days away.');
    expect(calls.some((c) => c.method === 'PUT')).toBe(false);

    const in30 = Date.now() + 30 * DAY;
    fireEvent.change(expires, { target: { value: localInput(in30) } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Change expiry' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    const put = calls.find((c) => c.method === 'PUT');
    const sent = new Date((put?.body as { expires_at: string }).expires_at).getTime();
    expect(Math.abs(sent - in30)).toBeLessThan(60_000); // the input has minutes, not seconds
    expect((put?.body as { reason: string }).reason).toBe('OPS-12 extended');
  });

  it('removes a membership with the reason in the DELETE body (Review Focus 3)', async () => {
    signInAs('admin');
    const calls = mockFetch({
      [`GET /iam/users/${U}`]: { status: 200, body: detail() },
      'GET /iam/groups': groups,
      [`DELETE /iam/groups/g-ops/members/${U}`]: { status: 204 },
    });
    renderApp(`/iam/users/${U}`);
    fireEvent.click(await screen.findByRole('button', { name: 'Remove from operations' }));
    const dialog = await screen.findByRole('dialog', { name: 'Remove from group' });
    expect(dialog).toHaveAccessibleDescription(/loses its access on their next request/);
    fireEvent.change(within(dialog).getByRole('textbox', { name: 'Reason' }), { target: { value: 'OPS-12 rota ended' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === 'DELETE')?.body).toEqual({ reason: 'OPS-12 rota ended' });
  });

  it('closes on Cancel without calling anything', async () => {
    const { calls, dialog } = await openDisable({ status: 204 });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
  });
});
