import { Link, NavLink } from 'react-router';
import { Activity, ArrowLeftRight, BookOpen, LogOut, UserRound, Wallet, type LucideIcon } from 'lucide-react';
import { Button, buttonVariants } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import type { Profile } from '@/auth/useProfile';

type Item = { to: string; label: string; icon: LucideIcon; end?: boolean };

// The menu, in the mockup's groups. The ops screens are linked only for
// members of operations and super admins (D§7.5, IAM M2.4); M4.2 builds the
// menu from the user's pages in /api/v1/iam/me instead.
const operations: Item[] = [
  { to: '/', label: 'Monitor', icon: Activity, end: true },
  { to: '/transactions', label: 'Transactions', icon: ArrowLeftRight },
  { to: '/accounts', label: 'Accounts', icon: BookOpen },
];
const you: Item[] = [{ to: '/me', label: 'My account', icon: Wallet }];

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

function initials(p: Profile | undefined): string {
  const src = p?.full_name?.trim() || p?.email || '';
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  return (parts.length > 1 ? parts[0][0] + parts[1][0] : src.slice(0, 2)).toUpperCase() || '?';
}

export function AppSidebar({
  signedIn,
  ops,
  profile,
  onLogout,
}: {
  signedIn: boolean;
  ops: boolean;
  profile: Profile | undefined;
  onLogout: () => void;
}) {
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
          {ops && <Group title="Operations" items={operations} />}
          <Group title="You" items={you} />
        </nav>
        <div className="mt-auto flex items-center gap-2.5 border-t px-2 pt-3">
          {signedIn ? (
            <>
              <span className="grid size-8 shrink-0 place-items-center rounded-full bg-muted text-xs font-semibold" aria-hidden>
                {initials(profile)}
              </span>
              <span className="min-w-0 flex-1 leading-tight">
                <Link to="/profile" className="block truncate font-medium hover:underline">
                  Profile
                </Link>
                <small className="block truncate text-xs text-muted-foreground" title={profile?.email}>
                  {ops ? 'ops · read only' : (profile?.email ?? '')}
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
