import { useState, type FormEvent } from 'react';
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, ApiError } from '../api/client';
import { ErrorLine } from '../auth/Notice';
import { newKey } from '../api/key';
import { OkLine } from '../auth/Notice';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader, Tile, Tiles } from '@/components/page';

type Ledger = { id: string; currency: string; balance: number };
type Account = { id: string; status: 'ACTIVE' | 'FROZEN'; ledgers: Ledger[] };
type Transaction = {
  id: string;
  type: 'CREDIT' | 'DEBIT' | 'VOID';
  status: 'PENDING' | 'PROCESSING' | 'SETTLED' | 'FAILED' | 'VOIDED';
  amount: number;
  currency: string;
  failure_reason?: string;
  created_at: string;
};
type Page = { transactions: Transaction[]; next_cursor?: string };

const money = (n: number, currency: string) => `${currency} ${n.toLocaleString('en-US')}`;

// What a demo action did, in plain words (D§6.2's labels, for one user).
export function outcome(res: { transaction?: Transaction } | undefined, err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'insufficient_funds') return 'Rejected: not enough balance. Nothing moved.';
    if (err.code === 'account_frozen') return 'Rejected: the account is frozen. Nothing moved.';
    return err.message;
  }
  if (err) return err instanceof Error ? err.message : String(err);
  const t = res?.transaction;
  if (!t) return '';
  if (t.status === 'SETTLED') return `Settled: ${t.type === 'CREDIT' ? 'added' : 'spent'} ${money(t.amount, t.currency)}.`;
  return 'Accepted and still processing; the recovery job will complete it.';
}

export function MyAccount() {
  const queryClient = useQueryClient();
  const account = useQuery({
    queryKey: ['me', 'account'],
    queryFn: () => api<{ account: Account }>('/me/account', { auth: true }).then((r) => r.account),
  });
  const history = useInfiniteQuery({
    queryKey: ['me', 'transactions'],
    queryFn: ({ pageParam }) => api<Page>(`/me/transactions?limit=10${pageParam ? `&cursor=${encodeURIComponent(pageParam)}` : ''}`, { auth: true }),
    initialPageParam: '',
    getNextPageParam: (last) => last.next_cursor,
    enabled: account.isSuccess,
  });
  const refresh = () => queryClient.invalidateQueries({ queryKey: ['me'] });

  const open = useMutation({ mutationFn: () => api('/me/open', { method: 'POST', auth: true }), onSuccess: refresh });

  const [amount, setAmount] = useState('10000');
  const action = useMutation({
    // A fresh key per click: a retried request is applied once, a new click
    // is a new transaction.
    mutationFn: (kind: 'credit' | 'debit') =>
      api<{ transaction: Transaction }>(`/me/${kind}`, {
        method: 'POST',
        auth: true,
        body: { amount: Number(amount) },
        headers: { 'Idempotency-Key': newKey() },
      }),
    onSettled: refresh,
  });

  if (account.isPending)
    return (
      <section>
        <PageHeader title="My account" />
        <Muted>Loading your account…</Muted>
      </section>
    );
  if (account.error instanceof ApiError && account.error.code === 'account_not_found') {
    return (
      <section className="max-w-md space-y-4">
        <PageHeader title="My account">You don't have a ledger account yet.</PageHeader>
        <ErrorLine error={open.error} />
        <Button onClick={() => open.mutate()} disabled={open.isPending}>
          Open my account
        </Button>
      </section>
    );
  }
  if (account.isError)
    return (
      <section>
        <PageHeader title="My account" />
        <ErrorLine error={account.error} />
      </section>
    );

  const a = account.data;
  const disabled = action.error instanceof ApiError && action.error.code === 'demo_actions_disabled';
  return (
    <section className="space-y-4">
      <PageHeader title="My account" />
      {a.status === 'FROZEN' && <ErrorLine error="This account is frozen. Money can still come in, but spending is blocked." />}
      <Tiles>
        {a.ledgers.map((l) => (
          <Tile key={l.id} k={`Balance (${l.currency})`} v={money(l.balance, l.currency)} testId={`balance-${l.currency}`} />
        ))}
      </Tiles>

      <Card className="max-w-lg">
        <CardHeader>
          <CardTitle as="h2">Demo money</CardTitle>
          <CardDescription>Real ledger transactions on your own account, in IDR. Four top-ups within 5 minutes trigger the fraud freeze.</CardDescription>
        </CardHeader>
        <CardContent>
          <form className="grid gap-4" onSubmit={(e: FormEvent) => e.preventDefault()} aria-label="Demo money">
            <Label>
              <span>
                Amount <Hint>1 to 1,000,000</Hint>
              </span>
              <Input type="number" min={1} max={1000000} step={1} required value={amount} onChange={(e) => setAmount(e.target.value)} />
            </Label>
            <div className="flex gap-2">
              <Button onClick={() => action.mutate('credit')} disabled={action.isPending || disabled}>
                Add demo money
              </Button>
              <Button variant="outline" onClick={() => action.mutate('debit')} disabled={action.isPending || disabled}>
                Spend
              </Button>
            </div>
            {disabled ? (
              <Muted>Demo actions are turned off on this console.</Muted>
            ) : action.isSuccess ? (
              <OkLine role="status">{outcome(action.data, null)}</OkLine>
            ) : action.isError ? (
              <ErrorLine error={outcome(undefined, action.error)} />
            ) : null}
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle as="h2">History</CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          <ErrorLine error={history.error} />
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Time</TableHead>
                <TableHead>Type</TableHead>
                <TableHead>Amount</TableHead>
                <TableHead>Status</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {history.data?.pages.flatMap((p) => p.transactions).map((t) => (
                <TableRow key={t.id}>
                  <TableCell className="whitespace-nowrap">{new Date(t.created_at).toLocaleString()}</TableCell>
                  <TableCell>{t.type}</TableCell>
                  <TableCell className="tabular-nums">{money(t.amount, t.currency)}</TableCell>
                  <TableCell>
                    {t.status}
                    {t.failure_reason ? ` (${t.failure_reason.replace(/_/g, ' ')})` : ''}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {history.data?.pages[0]?.transactions.length === 0 && <Muted>No transactions yet.</Muted>}
          {history.hasNextPage && (
            <Button variant="outline" onClick={() => history.fetchNextPage()} disabled={history.isFetchingNextPage}>
              Load more
            </Button>
          )}
        </CardContent>
      </Card>
    </section>
  );
}
