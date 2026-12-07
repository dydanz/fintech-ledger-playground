import { Link } from 'react-router';
import { LabelChip } from './LabelChip';
import { clock, money, shortId } from './format';
import type { FeedItem } from './types';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { link, mono } from '@/components/page';

const typeName = { CREDIT: 'Credit', DEBIT: 'Debit', VOID: 'Void' };

// TxTable lists labelled transactions (the Monitor's feed, the Transactions
// list, an account's page). "What happened" links to the transaction.
export function TxTable({ label, items, account = true }: { label: string; items: FeedItem[]; account?: boolean }) {
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead>Time</TableHead>
          {account && <TableHead>Account</TableHead>}
          <TableHead>Type</TableHead>
          <TableHead className="text-right">Amount</TableHead>
          <TableHead>Outcome</TableHead>
          <TableHead>What happened</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map(({ transaction: t, label: l, what, attention }) => (
          <TableRow key={t.id}>
            <TableCell className="whitespace-nowrap tabular-nums">{clock(t.updated_at)}</TableCell>
            {account && (
              <TableCell className={mono} title={t.account_id}>
                <Link className={link} to={`/accounts/${t.account_id}`}>
                  {shortId(t.account_id)}
                </Link>
              </TableCell>
            )}
            <TableCell>{typeName[t.type]}</TableCell>
            <TableCell className="text-right whitespace-nowrap tabular-nums">{money(t.amount, t.currency)}</TableCell>
            <TableCell>
              <LabelChip label={l} attention={attention} />
            </TableCell>
            <TableCell>
              <Link className={link} to={`/transactions/${t.id}`}>
                {what}
              </Link>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
