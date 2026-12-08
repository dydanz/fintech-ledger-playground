import { useEffect, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { canAPI, useMe } from '../auth/useMe';
import { when } from '../ops/format';
import { iam, type UserFilters } from './api';
import { UserStatusChip } from './format';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Input, NativeSelect } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader, link } from '@/components/page';

export const SEARCH_DEBOUNCE_MS = 300;

// Users (IAM M4.3): find a user by email or name, filter by group and
// status. The filters live in the address, so a filtered list can be
// linked to and survives a reload; 100 a page, then Load more.
export function Users() {
  const [params, setParams] = useSearchParams();
  const filters: UserFilters = { q: params.get('q') ?? '', group: params.get('group') ?? '', status: params.get('status') ?? '' };
  const [search, setSearch] = useState(filters.q);
  const { data: me } = useMe();

  function setFilter(key: keyof UserFilters, value: string) {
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

  // The search box waits for a pause in typing before it filters.
  useEffect(() => {
    const q = search.trim();
    if (q === filters.q) return;
    const t = setTimeout(() => setFilter('q', q), SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [search, filters.q]);

  const groups = useQuery({ queryKey: ['iam', 'groups'], queryFn: iam.groups, enabled: canAPI(me, 'iam.groups.list') });
  const q = useInfiniteQuery({
    queryKey: ['iam', 'users', filters],
    queryFn: ({ pageParam }) => iam.users(filters, pageParam),
    initialPageParam: '',
    getNextPageParam: (last) => last.next_cursor || undefined,
  });
  const users = q.data?.pages.flatMap((p) => p.users ?? []) ?? [];

  return (
    <section>
      <PageHeader title="Users">Everyone who can log in, their groups and status. Open one to see their access and change it.</PageHeader>
      <form role="search" aria-label="Filter users" className="mb-4 flex flex-wrap items-end gap-3" onSubmit={(e) => e.preventDefault()}>
        <Label className="min-w-64 flex-1">
          Search
          <Input type="search" value={search} onChange={(e) => setSearch(e.target.value)} placeholder="Email or name" />
        </Label>
        <Label>
          Group
          <NativeSelect value={filters.group} onChange={(e) => setFilter('group', e.target.value)}>
            <option value="">Any group</option>
            {(groups.data ?? []).map((g) => (
              <option key={g.id} value={g.code}>
                {g.name || g.code}
              </option>
            ))}
            {filters.group && !groups.data?.some((g) => g.code === filters.group) && <option value={filters.group}>{filters.group}</option>}
          </NativeSelect>
        </Label>
        <Label>
          Status
          <NativeSelect value={filters.status} onChange={(e) => setFilter('status', e.target.value)}>
            <option value="">Any status</option>
            <option value="active">Active</option>
            <option value="disabled">Disabled</option>
          </NativeSelect>
        </Label>
      </form>
      <ErrorLine error={q.error} />
      {q.isSuccess && (
        <Card>
          <CardContent className="space-y-3">
            <Table aria-label="Users">
              <TableHeader>
                <TableRow>
                  <TableHead>Email</TableHead>
                  <TableHead>Name</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>Groups</TableHead>
                  <TableHead>Created</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {users.map((u) => (
                  <TableRow key={u.id}>
                    <TableCell>
                      <Link className={link} to={`/iam/users/${u.id}`}>
                        {u.email}
                      </Link>
                    </TableCell>
                    <TableCell>{u.full_name}</TableCell>
                    <TableCell>
                      <UserStatusChip status={u.status} />
                    </TableCell>
                    <TableCell>{(u.groups ?? []).join(', ')}</TableCell>
                    <TableCell>{when(u.created_at)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {users.length === 0 && <Muted>No users match.</Muted>}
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
