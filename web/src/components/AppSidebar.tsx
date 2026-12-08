import { Link, NavLink } from 'react-router';
import {
  Activity,
  ArrowLeftRight,
  BookOpen,
  KeyRound,
  LogOut,
  ScrollText,
  Shield,
  UserRound,
  Users,
  UsersRound,
  Wallet,
  type LucideIcon,
} from 'lucide-react';
import { Button, buttonVariants } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { canPage, type Me } from '@/auth/useMe';

type Item = { to: string; label: string; icon: LucideIcon; page: string; end?: boolean };

// The menu, in the mockup's groups. Each item is shown only to a user
// holding its page code in GET /iam/me (IAM M4.2); a group with no item
// left isn't shown. Signed out, only My account is linked (it asks to log
// in).
const groups: { title: string; items: Item[] }[] = [
  {
    title: 'Operations',
    items: [
      { to: '/', label: 'Monitor', icon: Activity, page: 'page.monitor', end: true },
      { to: '/transactions', label: 'Transactions', icon: ArrowLeftRight, page: 'page.transactions' },
      { to: '/accounts', label: 'Accounts', icon: BookOpen, page: 'page.accounts' },
    ],
  },
  {
    title: 'Access',
    items: [
      { to: '/iam/users', label: 'Users', icon: Users, page: 'page.iam.users' },
      { to: '/iam/groups', label: 'Groups', icon: UsersRound, page: 'page.iam.groups' },
      { to: '/iam/roles', label: 'Roles', icon: Shield, page: 'page.iam.roles' },
      { to: '/iam/audit', label: 'Audit log', icon: ScrollText, page: 'page.iam.audit' },
      { to: '/iam/access', label: 'Access catalog', icon: KeyRound, page: 'page.iam.access' },
    ],
  },
  { title: 'You', items: [{ to: '/me', label: 'My account', icon: Wallet, page: 'page.my_account' }] },
];

// menu is the groups and items this user sees.
export function menu(signedIn: boolean, me: Me | undefined) {
  return groups
    .map((g) => ({ ...g, items: g.items.filter((i) => (signedIn ? canPage(me, i.page) : i.page === 'page.my_account')) }))
    .filter((g) => g.items.length > 0);
}

function Group({ title, items }: { title: string; items: Item[] }) {
  return (
    <>
      <div className="px-2 pt-3 pb-1 text-xs font-medium text-muted-foreground">{title}</div>
      {items.map(({ to, label, icon: Icon, end }) => (
        <NavLink
          key={to}
          to={to}
          end={end}
          className={({ isActive }) =>
            cn('flex items-center gap-2.5 rounded-md px-2 py-1.5 text-foreground hover:bg-accent', isActive && 'on bg-accent font-semibold')
          }
        >
          <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          {label}
        </NavLink>
      ))}
    </>
  );
}

function initials(u: Me['user'] | undefined): string {
  const src = u?.full_name?.trim() || u?.email || '';
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  return (parts.length > 1 ? parts[0][0] + parts[1][0] : src.slice(0, 2)).toUpperCase() || '?';
}

const hm = (iso: string) => new Date(iso).toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit', hour12: false });

// sessionLine says when the session ends: at its 6 h expiry, or sooner
// after 30 min without a request (the idle time, in the tooltip).
function sessionLine(me: Me | undefined): { text: string; title?: string } {
  const s = me?.session;
  if (!s?.expires_at) return { text: me?.user.email ?? '' };
  return {
    text: `Session ends ${hm(s.expires_at)}`,
    title: s.idle_expires_at ? `Ends sooner, at ${hm(s.idle_expires_at)}, after 30 minutes without activity` : undefined,
  };
}

export function AppSidebar({ signedIn, me, onLogout }: { signedIn: boolean; me: Me | undefined; onLogout: () => void }) {
  const line = sessionLine(me);
  return (
    // The column carries the colour and the border, so they reach the foot of
    // a long page; the sidebar itself stays in view.
    <div className="border-b bg-sidebar md:border-r md:border-b-0">
      <aside aria-label="Sidebar" className="flex flex-col gap-1 p-3 md:sticky md:top-0 md:h-screen">
        <Link to="/" className="mb-1 flex items-center gap-2.5 rounded-md p-2 no-underline">
          <span className="grid size-8 place-items-center rounded-lg bg-primary text-primary-foreground" aria-hidden>
            <BookOpen className="size-4" />
          </span>
          <span className="leading-tight">
            <b className="block text-sm">Ledger console</b>
            <span className="text-xs text-muted-foreground">fintech-ledger-playground</span>
          </span>
        </Link>
        <nav aria-label="Main" className="flex flex-col gap-0.5">
          {menu(signedIn, me).map((g) => (
            <Group key={g.title} title={g.title} items={g.items} />
          ))}
        </nav>
        <div className="mt-auto flex items-center gap-2.5 border-t px-2 pt-3">
          {signedIn ? (
            <>
              <span className="grid size-8 shrink-0 place-items-center rounded-full bg-muted text-xs font-semibold" aria-hidden>
                {initials(me?.user)}
              </span>
              <span className="min-w-0 flex-1 leading-tight">
                <Link to="/profile" className="block truncate font-medium hover:underline">
                  Profile
                </Link>
                <small className="block truncate text-xs text-muted-foreground" title={me?.user.email}>
                  {me?.groups.map((g) => g.name).join(', ')}
                </small>
                <small className="block truncate text-xs text-muted-foreground" data-testid="session" title={line.title}>
                  {line.text}
                </small>
              </span>
              <Button variant="ghost" size="icon" aria-label="Log out" title="Log out" onClick={onLogout}>
                <LogOut aria-hidden />
              </Button>
            </>
          ) : (
            <Link to="/login" className={cn(buttonVariants({ variant: 'outline', size: 'sm' }), 'w-full')}>
              <UserRound aria-hidden />
              Log in
            </Link>
          )}
        </div>
      </aside>
    </div>
  );
}
