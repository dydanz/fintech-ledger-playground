import { Outlet, useLocation, useNavigate } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { session, useToken } from '../auth/session';
import { useMe } from '../auth/useMe';
import { AppSidebar } from './AppSidebar';
import { ThemeToggle } from './ThemeToggle';

// crumbs names where the user is: the menu group, the screen, and the item
// for a detail page.
export function crumbs(pathname: string): string[] {
  const [first = '', second] = pathname.split('/').filter(Boolean);
  switch (first) {
    case '':
      return ['Operations', 'Monitor'];
    case 'transactions':
      return second ? ['Operations', 'Transactions', 'Transaction'] : ['Operations', 'Transactions'];
    case 'accounts':
      return second ? ['Operations', 'Accounts', 'Account'] : ['Operations', 'Accounts'];
    case 'iam': {
      const [, section, item] = pathname.split('/').filter(Boolean);
      const names: Record<string, [string, string]> = {
        users: ['Users', 'User'],
        groups: ['Groups', 'Group'],
        roles: ['Roles', 'Role'],
        audit: ['Audit log', ''],
        access: ['Access catalog', ''],
      };
      const n = names[section ?? ''];
      if (!n) return ['Not found'];
      return item && n[1] ? ['Access', n[0], n[1]] : ['Access', n[0]];
    }
    case 'me':
      return ['You', 'My account'];
    case 'profile':
      return ['You', 'Profile'];
    case 'login':
      return ['Log in'];
    case 'register':
      return ['Register'];
    default:
      return ['Not found'];
  }
}

// Layout is the shell of mockup v2: the sidebar (menu, user, log out), a
// header with the breadcrumb and the theme toggle, and the screen.
export function Layout() {
  const token = useToken();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const me = useMe().data;
  const trail = crumbs(useLocation().pathname);

  // Logging out always ends the session here, even if iam-api can't be
  // reached; the server-side session then expires on its own.
  async function logout() {
    try {
      await api('/auth/logout', { method: 'POST', auth: true });
    } catch {
      /* the local session is cleared either way */
    }
    session.end('Logged out.');
    queryClient.clear();
    navigate('/login', { replace: true });
  }

  return (
    <div className="min-h-screen md:grid md:grid-cols-[240px_1fr]">
      <AppSidebar signedIn={!!token} me={token ? me : undefined} onLogout={logout} />
      <div className="min-w-0">
        <header className="sticky top-0 z-10 flex h-14 items-center gap-3 border-b bg-background/85 px-6 backdrop-blur">
          <nav aria-label="Breadcrumb" className="min-w-0 flex-1 truncate text-sm text-muted-foreground">
            {trail.map((c, i) =>
              i === trail.length - 1 ? (
                <b key={c} className="font-medium text-foreground" aria-current="page">
                  {c}
                </b>
              ) : (
                <span key={c}>{c} / </span>
              ),
            )}
          </nav>
          <ThemeToggle />
        </header>
        <main className="mx-auto max-w-[1240px] px-6 py-6">
          <Outlet />
        </main>
      </div>
    </div>
  );
}
