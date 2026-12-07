import { Link, useParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { api, ApiError } from '../api/client';
import { ErrorLine } from '../auth/Notice';
import { LabelChip } from '../ops/LabelChip';
import { money, shortId, when } from '../ops/format';
import type { JournalLine, TimelineEntry, TransactionDetail } from '../ops/types';
import { AlertTriangle } from 'lucide-react';
import { Alert } from '@/components/ui/alert';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Facts, Muted, PageHeader, TwoColumns, link, mono } from '@/components/page';
import { cn } from '@/lib/utils';

const typeName = { CREDIT: 'Credit', DEBIT: 'Debit', VOID: 'Void' };
const stepClass: Record<TimelineEntry['kind'], string> = { ok: 'ok', recovered: 'rec', refused: 'bad', info: 'info' };

// The Transaction screen (D§5.2): what happened to one transaction, step by
// step, the money it moved, and how to trace it. Refreshes while it's still
// in progress.
export function Transaction() {
  const { id = '' } = useParams();
  const q = useQuery({
    queryKey: ['ops', 'transaction', id],
    queryFn: () => api<TransactionDetail>(`/ops/transactions/${encodeURIComponent(id)}`, { auth: true }),
    refetchInterval: (query) => {
      const s = query.state.data?.transaction.status;
      return s === 'PENDING' || s === 'PROCESSING' ? 5000 : false;
    },
  });
  const d = q.data;
  if (!d) {
    return (
      <section>
        <PageHeader title="Transaction" />
        {q.isError && <ErrorLine error={notFound(q.error, 'No transaction with this id.')} />}
      </section>
    );
  }
  const t = d.transaction;
  return (
    <section>
      <PageHeader title={`${typeName[t.type]} · ${money(t.amount, t.currency)}`}>
        <span className="flex flex-wrap items-center gap-2">
          <LabelChip label={d.label.label} attention={d.label.attention} /> {d.label.what}
        </span>
      </PageHeader>
      {q.isError && <ErrorLine error={q.error} />}
      {!d.signals.available && (
        <Alert tone="warn" role="note" className="mb-4">
          <AlertTriangle aria-hidden />
          <p>
            <b>Activity signals unavailable.</b> The logs can't be read right now, so the recovery, fraud and reconciler steps aren't shown.
            The steps from the ledger's own record are complete.
          </p>
        </Alert>
      )}
      <TwoColumns>
        <Card>
          <CardHeader>
            <CardTitle>What happened</CardTitle>
          </CardHeader>
          <CardContent>
            <Timeline steps={d.timeline} />
          </CardContent>
        </Card>
        <div className="space-y-4">
          <Card>
            <CardHeader>
              <CardTitle>Double entry</CardTitle>
            </CardHeader>
            <CardContent>
              <Journal lines={d.journal} status={t.status} />
            </CardContent>
          </Card>
          <Traceability d={d} />
        </div>
      </TwoColumns>
    </section>
  );
}

// notFound turns a 404 into a plain sentence; other errors pass through.
export function notFound(err: unknown, text: string): unknown {
  return err instanceof ApiError && err.status === 404 ? new Error(text) : err;
}

function Timeline({ steps }: { steps: TimelineEntry[] }) {
  // Sorted here too: the order is the point of the screen.
  const sorted = [...steps].sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  return (
    <ol className="timeline ml-1.5 border-l-2 pt-1" aria-label="Timeline">
      {sorted.map((s, i) => (
        <li key={i} className={stepClass[s.kind]}>
          <div>
            <span className="font-semibold" data-testid="step-title">
              {s.title}
            </span>{' '}
            <span className={cn('chip ml-1 px-1.5 text-[11px] font-medium', s.source === 'ledger' ? 'c-ok' : 'c-rec')}>
              {s.source === 'ledger' ? 'ledger record' : 'logs'}
            </span>
          </div>
          {s.actor && (
            <div className="text-xs text-muted-foreground" data-testid="step-actor">
              by {s.actor}
            </div>
          )}
          <div className="text-xs text-muted-foreground">{when(s.at)}</div>
          {s.detail && <div>{s.detail}</div>}
        </li>
      ))}
    </ol>
  );
}

// Journal: the two signed lines of a settled transaction, as money in and
// money out of each ledger. They always sum to zero; the screen says so.
function Journal({ lines, status }: { lines: JournalLine[]; status: string }) {
  if (lines.length === 0) {
    const why =
      status === 'FAILED'
        ? 'No money moved: the transaction was refused.'
        : 'No money has moved yet: the transaction is still in progress.';
    return <Muted>{why}</Muted>;
  }
  const cur = lines[0].currency;
  const into = lines.filter((l) => l.amount > 0).reduce((n, l) => n + l.amount, 0);
  const out = lines.filter((l) => l.amount < 0).reduce((n, l) => n - l.amount, 0);
  return (
    <>
      <Table aria-label="Double entry">
        <TableHeader>
          <TableRow>
            <TableHead>Ledger</TableHead>
            <TableHead className="text-right">Money in</TableHead>
            <TableHead className="text-right">Money out</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {lines.map((l) => (
            <TableRow key={l.id}>
              <TableCell>
                {l.ledger_kind === 'USER' && l.account_id ? (
                  <>
                    Account{' '}
                    <Link className={link} to={`/accounts/${l.account_id}`}>
                      {shortId(l.account_id)}
                    </Link>
                  </>
                ) : (
                  `System: ${l.ledger_code ?? 'ledger'}`
                )}
              </TableCell>
              <TableCell className="text-right whitespace-nowrap tabular-nums">{l.amount > 0 ? money(l.amount, l.currency) : ''}</TableCell>
              <TableCell className="text-right whitespace-nowrap tabular-nums">
                {l.amount < 0 ? money(-l.amount, l.currency) : ''}
              </TableCell>
            </TableRow>
          ))}
          <TableRow className="font-semibold">
            <TableCell>Total</TableCell>
            <TableCell className="text-right whitespace-nowrap tabular-nums">{money(into, cur)}</TableCell>
            <TableCell className="text-right whitespace-nowrap tabular-nums">{money(out, cur)}</TableCell>
          </TableRow>
        </TableBody>
      </Table>
      {into === out ? (
        <p className="good mt-3 text-sm">Balanced: money in equals money out.</p>
      ) : (
        <p className="bad mt-3 text-sm">Not balanced: money in and money out differ. The reconciler reports this.</p>
      )}
    </>
  );
}

function Traceability({ d }: { d: TransactionDetail }) {
  const t = d.transaction;
  const txLink = (id: string) => (
    <Link className={link} to={`/transactions/${id}`}>
      {shortId(id)}
    </Link>
  );
  return (
    <Card role="region" aria-label="Traceability">
      <CardHeader>
        <CardTitle>Traceability</CardTitle>
      </CardHeader>
      <CardContent>
        <Facts>
          <dt>Transaction</dt>
          <dd className={mono}>{t.id}</dd>
          <dt>Account</dt>
          <dd className={mono}>
            <Link className={link} to={`/accounts/${t.account_id}`}>
              {t.account_id}
            </Link>
          </dd>
          <dt>Requested by</dt>
          <dd>{t.requested_by}</dd>
          <dt>Trace id</dt>
          <dd>
            <span className={mono}>{t.trace_id}</span>
            {d.explore_url && (
              <>
                <br />
                <a className={cn(link, 'text-info')} href={d.explore_url} target="_blank" rel="noreferrer">
                  Open its logs in Grafana ↗
                </a>
              </>
            )}
          </dd>
          {t.original_transaction_id && (
            <>
              <dt>Reverses</dt>
              <dd className={mono}>{txLink(t.original_transaction_id)}</dd>
            </>
          )}
          {d.reversed_by && (
            <>
              <dt>Reversed by</dt>
              <dd className={mono}>{txLink(d.reversed_by)}</dd>
            </>
          )}
          <dt>Created</dt>
          <dd>{when(t.created_at)}</dd>
          {t.settled_at && (
            <>
              <dt>Settled</dt>
              <dd>{when(t.settled_at)}</dd>
            </>
          )}
        </Facts>
      </CardContent>
    </Card>
  );
}
