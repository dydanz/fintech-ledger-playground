import { Link } from 'react-router';
import { useInfiniteQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { ErrorLine } from '../auth/Notice';
import { money, shortId, when } from '../ops/format';
import type { Account, AccountPage } from '../ops/types';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader, link, mono } from '@/components/page';

export function StatusChip({ status }: { status: Account['status'] }) {
  return <span className={`chip ${status === 'FROZEN' ? 'c-rej' : 'c-ok'}`}>{status === 'FROZEN' ? 'Frozen' : 'Active'}</span>;
}

export const balances = (a: Account) => a.ledgers.map((l) => money(l.balance, l.currency)).join(' · ') || 'no ledger yet';

// Accounts: every account, in the order they were opened, 50 at a time.
// (The opening date stands in for "last activity", which the list query
// doesn't have.)
export function Accounts() {
  const q = useInfiniteQuery({
    queryKey: ['ops', 'accounts'],
    queryFn: ({ pageParam }) => api<AccountPage>(`/ops/accounts?limit=50${pageParam ? `&cursor=${encodeURIComponent(pageParam)}` : ''}`, { auth: true }),
    initialPageParam: '',
    getNextPageParam: (last) => last.next_cursor || undefined,
  });
  const accounts = q.data?.pages.flatMap((p) => p.accounts) ?? [];
  return (
    <section>
      <PageHeader title="Accounts">Every account, its status and its balances. Click one to see its history and transactions.</PageHeader>
      <ErrorLine error={q.error} />
      {q.isSuccess && (
        <Card>
          <CardContent className="space-y-3">
            <Table aria-label="Accounts">
              <TableHeader>
                <TableRow>
                  <TableHead>Account</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>Balances</TableHead>
                  <TableHead>Opened</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {accounts.map((a) => (
                  <TableRow key={a.id}>
                    <TableCell className={mono} title={a.id}>
                      <Link className={link} to={`/accounts/${a.id}`}>
                        {shortId(a.id)}
                      </Link>
                    </TableCell>
                    <TableCell>
                      <StatusChip status={a.status} />
                    </TableCell>
                    <TableCell className="tabular-nums">{balances(a)}</TableCell>
                    <TableCell>{when(a.created_at)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {accounts.length === 0 && <Muted>No accounts yet.</Muted>}
            {q.hasNextPage && (
              <Button variant="outline" disabled={q.isFetchingNextPage} onClick={() => q.fetchNextPage()}>
                Load more
              </Button>
            )}
          </CardContent>
        </Card>
      )}
    </section>
  );
}
