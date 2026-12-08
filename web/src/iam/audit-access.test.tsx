import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { mockFetch, renderApp, signInAs } from '../test/render';
import { TEXT_DEBOUNCE_MS } from './Audit';

const ANN = '00000000-0000-4000-8000-000000000001';
const ADMIN = '00000000-0000-4000-8000-0000000000aa';

const row = (id: number, extra: object = {}) => ({
  id,
  occurred_at: '2026-12-07T10:00:00Z',
  actor_user_id: ADMIN,
  actor_kind: 'user',
  actor_ip: '203.0.113.7',
  user_agent: 'test',
  request_id: `req-${id}`,
  action: 'group.member_added',
  target_type: 'user',
  target_id: ANN,
  before: null,
  after: { group: 'auditors' },
  reason: `AUD-${id} review`,
  ...extra,
});

describe('Audit', () => {
  it('pages with next_cursor, and shows a row only once', async () => {
    signInAs('auditor');
    const calls = mockFetch({
      'GET /iam/audit': { status: 200, body: { rows: [row(9), row(8)], next_cursor: '8' } },
      // Row 8 again: a page boundary that moved. It isn't shown twice.
      'GET /iam/audit?cursor=8': { status: 200, body: { rows: [row(8), row(7)] } },
    });
    renderApp('/iam/audit');
    const table = await screen.findByRole('table', { name: 'Audit log' });
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    await within(table).findByText('AUD-7 review');
    expect(within(table).getAllByText(/^AUD-\d review$/).map((c) => c.textContent)).toEqual(['AUD-9 review', 'AUD-8 review', 'AUD-7 review']);
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
    expect(calls.filter((c) => c.path.startsWith('/iam/audit')).map((c) => c.path)).toEqual(['/iam/audit', '/iam/audit?cursor=8']);
  });

  it('reads its filters from the address, and keeps them on the next page', async () => {
    signInAs('auditor');
    const q = `actor=${ADMIN}&target=${ANN}&action=group.member_added&from=2026-12-01T00%3A00%3A00.000Z&to=2026-12-08T00%3A00%3A00.000Z`;
    const calls = mockFetch({
      [`GET /iam/audit?${q}`]: { status: 200, body: { rows: [row(5)], next_cursor: '5' } },
      [`GET /iam/audit?${q}&cursor=5`]: { status: 200, body: { rows: [row(4)] } },
    });
    renderApp(`/iam/audit?${q}`);
    await screen.findByText('AUD-5 review');
    expect(screen.getByRole('textbox', { name: 'Actor' })).toHaveValue(ADMIN);
    expect(screen.getByRole('textbox', { name: 'Target' })).toHaveValue(ANN);
    expect(screen.getByRole('combobox', { name: 'Action' })).toHaveValue('group.member_added');
    expect(screen.getByLabelText('From')).not.toHaveValue('');
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    await screen.findByText('AUD-4 review');
    expect(calls.map((c) => c.path).filter((p) => p.startsWith('/iam/audit'))).toEqual([`/iam/audit?${q}`, `/iam/audit?${q}&cursor=5`]);
  });

  it('sends a changed filter, and refuses a malformed actor before sending', async () => {
    signInAs('auditor');
    const calls = mockFetch({
      'GET /iam/audit': { status: 200, body: { rows: [row(3)] } },
      'GET /iam/audit?action=user.disabled': { status: 200, body: { rows: [] } },
      'GET /iam/audit?actor=system&action=user.disabled': { status: 200, body: { rows: [row(2, { actor_user_id: null, actor_kind: 'system' })] } },
    });
    renderApp('/iam/audit');
    await screen.findByText('AUD-3 review');
    fireEvent.change(screen.getByRole('combobox', { name: 'Action' }), { target: { value: 'user.disabled' } });
    await screen.findByText('No rows match.');
    const actor = screen.getByRole('textbox', { name: 'Actor' });
    fireEvent.change(actor, { target: { value: 'bob@example.com' } });
    expect(await screen.findByRole('alert')).toHaveTextContent('A user id, or system, cli or anonymous.');
    expect(actor).toHaveAttribute('aria-invalid', 'true');
    await new Promise((r) => setTimeout(r, TEXT_DEBOUNCE_MS + 100));
    expect(calls.some((c) => c.path.includes('actor='))).toBe(false);
    fireEvent.change(actor, { target: { value: 'system' } });
    await screen.findByText('AUD-2 review');
    expect(calls.filter((c) => c.path.includes('actor=')).map((c) => c.path)).toEqual(['/iam/audit?actor=system&action=user.disabled']);
  });

  it('links a user actor and the target, but not a system actor', async () => {
    signInAs('auditor');
    mockFetch({
      'GET /iam/audit': {
        status: 200,
        body: {
          rows: [
            row(4, { actor_user_id: null, actor_kind: 'system', action: 'group.member_expired', reason: 'expired' }),
            row(3, { target_type: 'group', target_id: 'g-1', action: 'group.role_added', reason: 'r3' }),
            row(2, { target_type: 'role', target_id: 'r-1', action: 'role.access_added', reason: 'r2' }),
            row(1, { actor_user_id: null, actor_kind: 'system', target_type: 'catalog', target_id: 'catalog', action: 'catalog.synced', reason: null }),
          ],
        },
      },
    });
    renderApp('/iam/audit');
    const table = await screen.findByRole('table', { name: 'Audit log' });
    const rows = within(table).getAllByRole('row').slice(1);
    const cells = (i: number) => within(rows[i]).getAllByRole('cell');
    expect(within(cells(0)[1]).queryByRole('link')).not.toBeInTheDocument();
    expect(cells(0)[1]).toHaveTextContent('system');
    expect(within(cells(0)[3]).getByRole('link')).toHaveAttribute('href', `/iam/users/${ANN}`);
    expect(within(cells(1)[1]).getByRole('link', { name: 'user …00aa' })).toHaveAttribute('href', `/iam/users/${ADMIN}`);
    expect(within(cells(1)[3]).getByRole('link', { name: 'group …g-1' })).toHaveAttribute('href', '/iam/groups/g-1');
    expect(within(cells(2)[3]).getByRole('link', { name: 'role …r-1' })).toHaveAttribute('href', '/iam/roles/r-1');
    expect(within(cells(3)[3]).queryByRole('link')).not.toBeInTheDocument();
    expect(cells(3)[3]).toHaveTextContent('catalog');
  });

  it('expands a row to its before, after and request id', async () => {
    signInAs('auditor');
    mockFetch({ 'GET /iam/audit': { status: 200, body: { rows: [row(6, { before: { name: 'Old' }, after: { name: 'New' } })] } } });
    renderApp('/iam/audit');
    const btn = await screen.findByRole('button', { name: 'Details of row 6' });
    expect(btn).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(btn);
    expect(btn).toHaveAttribute('aria-expanded', 'true');
    const details = document.getElementById('audit-6') as HTMLElement;
    expect(details).toHaveTextContent('req-6');
    expect(details).toHaveTextContent('"name": "Old"');
    expect(details).toHaveTextContent('"name": "New"');
  });
});

describe('links into the audit log', () => {
  const T = '2026-12-01T08:00:00Z';
  it.each([
    [
      `/iam/users/${ANN}`,
      `GET /iam/users/${ANN}`,
      { id: ANN, email: 'ann@example.com', full_name: '', status: 'active', groups: [], created_at: T, disabled_at: null, bio: '', password_changed_at: null, memberships: [], access: [] },
      [['Changes to this user', `/iam/audit?target=${ANN}`], ['Changes made by this user', `/iam/audit?actor=${ANN}`]],
    ],
    [
      '/iam/groups/g-1',
      'GET /iam/groups/g-1',
      { id: 'g-1', code: 'ops', name: 'Ops', description: '', created_by: 'cli', created_at: T, members: 0, roles: [], member_list: [], role_list: [] },
      [['Changes to this group', '/iam/audit?target=g-1']],
    ],
    [
      '/iam/roles/r-1',
      'GET /iam/roles/r-1',
      { id: 'r-1', code: 'viewer', name: 'Viewer', description: '', privileged: false, created_by: 'cli', created_at: T, access: 0, groups: [], access_list: [], group_list: [] },
      [['Changes to this role', '/iam/audit?target=r-1']],
    ],
  ])('%s links to its audit rows', async (path, route, body, links) => {
    signInAs('auditor');
    mockFetch({ [route]: { status: 200, body } });
    renderApp(path);
    const nav = await screen.findByRole('navigation', { name: 'Audit log' });
    expect(within(nav).getAllByRole('link').map((a) => [a.textContent, a.getAttribute('href')])).toEqual(links);
  });

  it('opens the audit log filtered on the user', async () => {
    signInAs('auditor');
    const calls = mockFetch({
      [`GET /iam/users/${ANN}`]: {
        status: 200,
        body: { id: ANN, email: 'ann@example.com', full_name: '', status: 'active', groups: [], created_at: T, disabled_at: null, bio: '', password_changed_at: null, memberships: [], access: [] },
      },
      [`GET /iam/audit?target=${ANN}`]: { status: 200, body: { rows: [row(1)] } },
    });
    renderApp(`/iam/users/${ANN}`);
    fireEvent.click(await screen.findByRole('link', { name: 'Changes to this user' }));
    await screen.findByText('AUD-1 review');
    expect(screen.getByRole('textbox', { name: 'Target' })).toHaveValue(ANN);
    expect(calls.some((c) => c.path === `/iam/audit?target=${ANN}`)).toBe(true);
  });
});

describe('Access catalog', () => {
  const entries = [
    { id: 'a1', code: 'iam.users.list', kind: 'api', service: 'iam-api', method: 'GET', path: '/api/v1/iam/users', description: 'List users', retired_at: null },
    { id: 'a2', code: 'ledger.me.read', kind: 'api', service: 'ledger-api', method: 'GET', path: '/api/v1/ledger/me', description: 'My account', retired_at: null },
    { id: 'a3', code: 'page.iam.users', kind: 'page', service: 'ledger-console', method: null, path: '/iam/users', description: 'Users', retired_at: null },
    { id: 'a4', code: 'iam.old', kind: 'api', service: 'iam-api', method: 'GET', path: '/api/v1/iam/old', description: 'Gone', retired_at: '2026-11-01T00:00:00Z' },
  ];
  const codes = () =>
    within(screen.getByRole('table', { name: 'Access catalog' }))
      .getAllByRole('row')
      .slice(1)
      .map((r) => within(r).getAllByRole('cell')[0].textContent?.trim());

  it('lists the live entries, filters by kind and service, and shows retired ones on request', async () => {
    signInAs('auditor');
    mockFetch({ 'GET /iam/access': { status: 200, body: { access: entries } } });
    renderApp('/iam/access');
    await screen.findByRole('table', { name: 'Access catalog' });
    expect(codes()).toEqual(['iam.users.list', 'ledger.me.read', 'page.iam.users']);
    expect(screen.getByText('3 of 4 entries.')).toBeInTheDocument();
    fireEvent.change(screen.getByRole('combobox', { name: 'Kind' }), { target: { value: 'page' } });
    expect(codes()).toEqual(['page.iam.users']);
    fireEvent.change(screen.getByRole('combobox', { name: 'Kind' }), { target: { value: '' } });
    fireEvent.change(screen.getByRole('combobox', { name: 'Service' }), { target: { value: 'iam-api' } });
    expect(codes()).toEqual(['iam.users.list']);
    fireEvent.change(screen.getByRole('combobox', { name: 'Status' }), { target: { value: 'retired' } });
    expect(codes()).toEqual(['iam.old Retired']);
  });

  it('reads its filters from the address', async () => {
    signInAs('auditor');
    mockFetch({ 'GET /iam/access': { status: 200, body: { access: entries } } });
    renderApp('/iam/access?service=ledger-api&q=account');
    await screen.findByRole('table', { name: 'Access catalog' });
    await waitFor(() => expect(codes()).toEqual(['ledger.me.read']));
    expect(screen.getByRole('searchbox', { name: 'Search' })).toHaveValue('account');
  });
});
