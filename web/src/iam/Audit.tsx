import { Fragment, useEffect, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { useInfiniteQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { shortId, when } from '../ops/format';
import { AUDIT_ACTIONS, AUDIT_FILTERS, iam, type AuditFilters, type AuditRow } from './api';
import { localInput } from './format';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Input, NativeSelect } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader, link, mono } from '@/components/page';

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const ACTOR_KINDS = ['system', 'cli', 'anonymous'];
export const TEXT_DEBOUNCE_MS = 400;

// checkActor applies iam-api's rule for ?actor= before sending.
export const actorOk = (a: string) => !a || ACTOR_KINDS.includes(a) || UUID.test(a);

// Audit (IAM M4.5): the audit log, newest first, 100 a page. The filters
// live in the address, so the user, group and role screens link here
// filtered on themselves.
export function Audit() {
  const [params, setParams] = useSearchParams();
  const filters = Object.fromEntries(AUDIT_FILTERS.map((k) => [k, params.get(k) ?? ''])) as AuditFilters;
  const [actor, setActor] = useState(filters.actor);
  const [target, setTarget] = useState(filters.target);

  function setFilter(key: keyof AuditFilters, value: string) {
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (value) next.set(key, value);
        else next.delete(key);
        return next;
      },
      { replace: true },
    );
  }

  // The id fields wait for a pause in typing; a malformed actor isn't sent.
  useEffect(() => {
    const a = actor.trim();
    if (a === filters.actor || !actorOk(a)) return;
    const t = setTimeout(() => setFilter('actor', a), TEXT_DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [actor, filters.actor]);
  useEffect(() => {
    const v = target.trim();
    if (v === filters.target) return;
    const t = setTimeout(() => setFilter('target', v), TEXT_DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [target, filters.target]);

  const q = useInfiniteQuery({
    queryKey: ['iam', 'audit', filters],
    queryFn: ({ pageParam }) => iam.audit(filters, pageParam),
    initialPageParam: '',
    getNextPageParam: (last) => last.next_cursor || undefined,
  });
  // A row written between two pages could repeat: each id is shown once.
  const seen = new Set<number>();
  const rows = (q.data?.pages.flatMap((p) => p.rows ?? []) ?? []).filter((r) => !seen.has(r.id) && seen.add(r.id));
  const timeField = (key: 'from' | 'to', label: string) => (
    <Label>
      {label}
      <Input
        type="datetime-local"
        value={filters[key] ? localInput(Date.parse(filters[key])) : ''}
        onChange={(e) => setFilter(key, e.target.value ? new Date(e.target.value).toISOString() : '')}
      />
    </Label>
  );

  return (
    <section>
      <PageHeader title="Audit log">
        Every sign-in, access change and catalog sync, newest first: who did it, to what, and why. Rows can't be changed or deleted.
      </PageHeader>
      <form role="search" aria-label="Filter the audit log" className="mb-4 grid gap-3 sm:grid-cols-2 lg:grid-cols-5" onSubmit={(e) => e.preventDefault()}>
        <div className="grid gap-1.5">
          <Label>
            Actor
            <Input value={actor} onChange={(e) => setActor(e.target.value)} placeholder="A user id, system, cli or anonymous" aria-invalid={!actorOk(actor.trim()) || undefined} />
          </Label>
          {!actorOk(actor.trim()) && (
            <Hint role="alert" className="text-bad">
              A user id, or system, cli or anonymous.
            </Hint>
          )}
        </div>
        <Label>
          Target
          <Input value={target} onChange={(e) => setTarget(e.target.value)} placeholder="A user, group or role id" />
        </Label>
        <Label>
          Action
          <NativeSelect className="w-full" value={filters.action} onChange={(e) => setFilter('action', e.target.value)}>
            <option value="">Any action</option>
            {AUDIT_ACTIONS.map((a) => (
              <option key={a} value={a}>
                {a}
              </option>
            ))}
            {filters.action && !AUDIT_ACTIONS.includes(filters.action) && <option value={filters.action}>{filters.action}</option>}
          </NativeSelect>
        </Label>
        {timeField('from', 'From')}
        {timeField('to', 'To')}
      </form>
      <ErrorLine error={q.error} />
      {q.isSuccess && (
        <Card>
          <CardContent className="space-y-3">
            <Table aria-label="Audit log">
              <TableHeader>
                <TableRow>
                  <TableHead>Time</TableHead>
                  <TableHead>Actor</TableHead>
                  <TableHead>Action</TableHead>
                  <TableHead>Target</TableHead>
                  <TableHead>Reason</TableHead>
                  <TableHead>
                    <span className="sr-only">Details</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((r) => (
                  <AuditLine key={r.id} r={r} />
                ))}
              </TableBody>
            </Table>
            {rows.length === 0 && <Muted>No rows match.</Muted>}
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

function AuditActor({ r }: { r: AuditRow }) {
  if (!r.actor_user_id) return <span>{r.actor_kind}</span>;
  return (
    <Link className={`${link} ${mono}`} to={`/iam/users/${r.actor_user_id}`} title={r.actor_user_id}>
      user {shortId(r.actor_user_id)}
    </Link>
  );
}

const targetPath: Record<string, string> = { user: '/iam/users/', group: '/iam/groups/', role: '/iam/roles/' };

export function AuditTarget({ r }: { r: AuditRow }) {
  const base = targetPath[r.target_type];
  if (!base || !r.target_id) return <span>{r.target_type}</span>;
  return (
    <Link className={`${link} ${mono}`} to={`${base}${r.target_id}`} title={r.target_id}>
      {r.target_type} {shortId(r.target_id)}
    </Link>
  );
}

function AuditLine({ r }: { r: AuditRow }) {
  const [open, setOpen] = useState(false);
  const detailsId = `audit-${r.id}`;
  return (
    <Fragment>
      <TableRow>
        <TableCell className="whitespace-nowrap" title={r.occurred_at}>
          {when(r.occurred_at)}
        </TableCell>
        <TableCell>
          <AuditActor r={r} />
        </TableCell>
        <TableCell className="font-mono text-xs">{r.action}</TableCell>
        <TableCell>
          <AuditTarget r={r} />
        </TableCell>
        <TableCell className="max-w-80 break-words">{r.reason}</TableCell>
        <TableCell>
          <Button size="sm" variant="ghost" aria-expanded={open} aria-controls={detailsId} onClick={() => setOpen(!open)} aria-label={`Details of row ${r.id}`}>
            {open ? 'Hide' : 'Details'}
          </Button>
        </TableCell>
      </TableRow>
      {open && (
        <TableRow id={detailsId} className="bg-muted/40 hover:bg-muted/40">
          <TableCell colSpan={6}>
            <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1 text-xs [&_dt]:text-muted-foreground">
              <dt>Row</dt>
              <dd className="font-mono">{r.id}</dd>
              <dt>Request id</dt>
              <dd className="font-mono">{r.request_id ?? 'none'}</dd>
              <dt>Before</dt>
              <dd>
                <pre className="font-mono whitespace-pre-wrap">{r.before ? JSON.stringify(r.before, null, 2) : 'none'}</pre>
              </dd>
              <dt>After</dt>
              <dd>
                <pre className="font-mono whitespace-pre-wrap">{r.after ? JSON.stringify(r.after, null, 2) : 'none'}</pre>
              </dd>
            </dl>
          </TableCell>
        </TableRow>
      )}
    </Fragment>
  );
}
