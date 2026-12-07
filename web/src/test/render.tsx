import { render } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { App } from '../App';

// renderApp renders the whole app at path, as main.tsx does, with retries
// off so a failed request fails the test at once.
export function renderApp(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <App />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

type Reply = { status: number; body?: unknown };

// Routes every mockFetch answers unless a test overrides them; set by
// signInAs, cleared after each test.
// A test that sets a token by hand is a plain customer: GET /iam/me answers
// with a customer's pages unless signInAs says otherwise.
let defaults: Record<string, Reply> = {};
export function resetDefaults() {
  defaults = { 'GET /iam/me': { status: 200, body: meOf('user') } };
}

// The groups each kind of test user is in, and the pages and APIs that
// gives them (as the catalog's seed grants do; super admins get everything).
const customerPages = ['page.my_account', 'page.profile'];
const opsPages = ['page.monitor', 'page.transactions', 'page.transaction', 'page.accounts', 'page.account'];
const iamPages = [
  'page.iam.users',
  'page.iam.user',
  'page.iam.groups',
  'page.iam.group',
  'page.iam.roles',
  'page.iam.role',
  'page.iam.audit',
  'page.iam.access',
];
const iamReads = [
  'iam.users.list',
  'iam.users.get',
  'iam.groups.list',
  'iam.groups.get',
  'iam.roles.list',
  'iam.roles.get',
  'iam.access.list',
  'iam.audit.list',
];
const iamWrites = [
  'iam.users.disable',
  'iam.users.enable',
  'iam.users.revoke_sessions',
  'iam.groups.create',
  'iam.groups.update',
  'iam.groups.members.put',
  'iam.groups.members.delete',
  'iam.groups.roles.put',
  'iam.groups.roles.delete',
  'iam.roles.create',
  'iam.roles.update',
  'iam.roles.access.put',
  'iam.roles.access.delete',
];
const users = {
  user: { groups: ['customers'], pages: customerPages, api: [] as string[] },
  ops: { groups: ['customers', 'operations'], pages: [...customerPages, ...opsPages], api: [] as string[] },
  auditor: { groups: ['customers', 'auditors'], pages: [...customerPages, ...iamPages], api: iamReads },
  admin: { groups: ['customers', 'iam-admins'], pages: [...customerPages, ...iamPages], api: [...iamReads, ...iamWrites] },
  super: { groups: ['super-admins'], pages: [...customerPages, ...opsPages, ...iamPages], api: [...iamReads, ...iamWrites] },
};
export type Who = keyof typeof users;

// meOf is GET /iam/me for a kind of test user.
export function meOf(who: Who) {
  const u = users[who];
  return {
    user: { id: `u-${who}`, email: `${who}@example.com`, full_name: '', status: 'active' },
    groups: u.groups.map((code) => ({ code, name: code, expires_at: null })),
    roles: [],
    access: { api: u.api, pages: u.pages },
    session: { expires_at: '2026-12-07T21:46:00Z', idle_expires_at: '2026-12-07T16:16:00Z' },
  };
}

resetDefaults();

// signInAs starts a session for this kind of user: a token in
// sessionStorage, and GET /profile and GET /iam/me answering for them.
export function signInAs(who: Who) {
  sessionStorage.setItem('ledger-console.token', `tok-${who}`);
  defaults = {
    'GET /profile': {
      status: 200,
      body: { id: `u-${who}`, email: `${who}@example.com`, full_name: '', bio: '', groups: users[who].groups },
    },
    'GET /iam/me': { status: 200, body: meOf(who) },
  };
}

// mockFetch answers console API calls by "METHOD /path" and records them.
export function mockFetch(routes: Record<string, Reply | (() => Reply) | Error>) {
  const calls: { method: string; path: string; headers: Record<string, string>; body: unknown }[] = [];
  const fn = vi.fn(async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? 'GET';
    const path = url.replace(/^\/console\/api/, '');
    calls.push({
      method,
      path,
      headers: (init.headers ?? {}) as Record<string, string>,
      body: init.body ? JSON.parse(String(init.body)) : undefined,
    });
    const r = routes[`${method} ${path}`] ?? defaults[`${method} ${path}`];
    if (r instanceof Error) throw r;
    const reply =
      typeof r === 'function' ? r() : (r ?? { status: 404, body: { error: { code: 'not_found', message: 'route not found' } } });
    return new Response(reply.status === 204 ? null : JSON.stringify(reply.body ?? {}), {
      status: reply.status,
      headers: { 'Content-Type': 'application/json' },
    });
  });
  vi.stubGlobal('fetch', fn);
  return calls;
}
