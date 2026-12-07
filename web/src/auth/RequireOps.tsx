import { Link } from 'react-router';
import type { ReactNode } from 'react';
import { ErrorLine } from './Notice';
import { isOps, useProfile } from './useProfile';
import { Card, CardContent } from '@/components/ui/card';
import { Muted, PageHeader, link } from '@/components/page';

// RequireOps shows the ops screens only to members of operations and super
// admins (D§7.5, IAM M2.4). The console checks the access code of every ops
// request; this keeps a plain user from seeing a screen of errors. Use
// inside RequireAuth.
export function RequireOps({ children }: { children: ReactNode }) {
  const profile = useProfile();
  if (profile.isError) return <ErrorLine error={profile.error} />;
  if (!profile.data) return null;
  if (!isOps(profile.data)) {
    return (
      <section className="max-w-xl">
        <PageHeader title="Ops access needed" />
        <Card>
          <CardContent className="space-y-2">
            <p>
              The Monitor, Transactions and Accounts show every customer's money, so they're for ops users only. Your account isn't in the
              operations group. See your own balance and history on{' '}
              <Link className={`${link} underline`} to="/me">
                My account
              </Link>
              .
            </p>
            <Muted>An administrator adds you to the operations group.</Muted>
          </CardContent>
        </Card>
      </section>
    );
  }
  return <>{children}</>;
}
