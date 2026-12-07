import { Link } from 'react-router';
import type { ReactNode } from 'react';
import { ErrorLine } from './Notice';
import { canPage, useMe } from './useMe';
import { Card, CardContent } from '@/components/ui/card';
import { Muted, PageHeader, link } from '@/components/page';

// Who grants each kind of page, for the "no access" panel.
const ops = ['page.monitor', 'page.transactions', 'page.transaction', 'page.accounts', 'page.account'];

function NoAccess({ code }: { code: string }) {
  if (ops.includes(code)) {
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
  if (code.startsWith('page.iam.')) {
    return (
      <section className="max-w-xl">
        <PageHeader title="Access needed" />
        <Card>
          <CardContent className="space-y-2">
            <p>The access screens show who can do what, so they're for auditors and IAM admins.</p>
            <Muted>An administrator adds you to the auditors or iam-admins group.</Muted>
          </CardContent>
        </Card>
      </section>
    );
  }
  return (
    <section className="max-w-xl">
      <PageHeader title="No access" />
      <Muted>Your account can't open this page. An administrator can tell you which group gives it.</Muted>
    </section>
  );
}

// RequirePage shows a screen only to a user holding its page code, from
// GET /api/v1/iam/me (TRD §6.3). Without it, the user sees why and how to
// get it, and the screen (and its API calls) never mounts. This decides
// what's shown, not what's allowed: the guard checks every API call.
// Use inside RequireAuth.
export function RequirePage({ code, children }: { code: string; children: ReactNode }) {
  const me = useMe();
  if (me.isError) return <ErrorLine error={me.error} />;
  if (!me.data) return null;
  if (!canPage(me.data, code)) return <NoAccess code={code} />;
  return <>{children}</>;
}
