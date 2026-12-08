import { screen, within } from '@testing-library/react';
import { mockFetch, renderApp, signInAs, type Who } from '../test/render';

const navLinks = () =>
  within(screen.getByRole('navigation', { name: 'Main' }))
    .getAllByRole('link')
    .map((a) => a.textContent);
const navGroups = () => [...screen.getByRole('navigation', { name: 'Main' }).querySelectorAll('div')].map((d) => d.textContent);

// The menu and the page checks come from GET /iam/me (IAM M4.2): a page is
// shown, and linked, only to a user holding its page code.
describe('the menu from /iam/me', () => {
  it.each<[Who, string[], string[]]>([
    ['user', ['You'], ['My account']],
    ['ops', ['Operations', 'You'], ['Monitor', 'Transactions', 'Accounts', 'My account']],
    ['auditor', ['Access', 'You'], ['Users', 'Groups', 'Roles', 'Audit log', 'Access catalog', 'My account']],
    ['admin', ['Access', 'You'], ['Users', 'Groups', 'Roles', 'Audit log', 'Access catalog', 'My account']],
    [
      'super',
      ['Operations', 'Access', 'You'],
      ['Monitor', 'Transactions', 'Accounts', 'Users', 'Groups', 'Roles', 'Audit log', 'Access catalog', 'My account'],
    ],
  ])('a %s sees %j', async (who, groups, links) => {
    signInAs(who);
    mockFetch({});
    renderApp('/profile');
    await screen.findByRole('link', { name: 'My account' });
    expect(navGroups()).toEqual(groups);
    expect(navLinks()).toEqual(links);
  });

  it('links the IAM screens to their routes', async () => {
    signInAs('auditor');
    mockFetch({});
    renderApp('/profile');
    await screen.findByRole('link', { name: 'Users' });
    const hrefs = within(screen.getByRole('navigation', { name: 'Main' }))
      .getAllByRole('link')
      .map((a) => a.getAttribute('href'));
    expect(hrefs).toEqual(['/iam/users', '/iam/groups', '/iam/roles', '/iam/audit', '/iam/access', '/me']);
  });

  it("shows the user's groups and when the session ends", async () => {
    signInAs('ops');
    mockFetch({});
    renderApp('/profile');
    const session = await screen.findByText('Session ends 21:46');
    expect(session).toHaveAttribute('data-testid', 'session');
    expect(session).toHaveAttribute('title', 'Ends sooner, at 16:16, after 30 minutes without activity');
    expect(screen.getByText('customers, operations')).toBeInTheDocument();
  });
});

// Review Focus 1 (M4): a page the user lacks, opened by its address, shows
// why and how to get it, and the screen never mounts.
describe('RequirePage', () => {
  it.each(['/iam/users', '/iam/users/u-2', '/iam/groups', '/iam/groups/g-1', '/iam/roles', '/iam/roles/r-1', '/iam/audit', '/iam/access'])(
    'refuses a customer %s, and calls nothing for it',
    async (path) => {
      signInAs('user');
      const calls = mockFetch({});
      renderApp(path);
      expect(await screen.findByRole('heading', { level: 1, name: 'Access needed' })).toBeInTheDocument();
      expect(screen.getByText('An administrator adds you to the auditors or iam-admins group.')).toBeInTheDocument();
      expect(calls.filter((c) => c.path.startsWith('/iam/') && c.path !== '/iam/me')).toEqual([]);
    },
  );

  it.each([
    ['/iam/users', 'Users'],
    ['/iam/users/u-2', 'User'],
    ['/iam/groups', 'Groups'],
    ['/iam/groups/g-1', 'Group'],
    ['/iam/roles', 'Roles'],
    ['/iam/roles/r-1', 'Role'],
    ['/iam/audit', 'Audit log'],
    ['/iam/access', 'Access catalog'],
  ])('shows an auditor %s', async (path, heading) => {
    signInAs('auditor');
    mockFetch({});
    renderApp(path);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });

  it('sends a signed-out visitor to log in', () => {
    const calls = mockFetch({});
    renderApp('/iam/audit');
    expect(screen.getByRole('heading', { level: 1, name: 'Log in' })).toBeInTheDocument();
    expect(calls).toEqual([]);
  });

  it('says so when /iam/me fails, and shows nothing else', async () => {
    signInAs('ops');
    mockFetch({
      'GET /iam/me': {
        status: 503,
        body: { error: { code: 'upstream_unavailable', message: 'iam-api is temporarily unavailable; try again' } },
      },
    });
    renderApp('/accounts');
    expect(await screen.findByRole('alert')).toHaveTextContent('iam-api is temporarily unavailable');
    expect(screen.queryByRole('heading', { level: 1, name: 'Accounts' })).toBeNull();
  });

  it('names an IAM screen in the breadcrumb', async () => {
    signInAs('admin');
    mockFetch({});
    renderApp('/iam/groups/g-1');
    await screen.findByRole('heading', { level: 1, name: 'Group' });
    expect(screen.getByRole('navigation', { name: 'Breadcrumb' })).toHaveTextContent('Access / Groups / Group');
  });
});
