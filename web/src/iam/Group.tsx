import { useEffect, useState } from 'react';
import { Link, useParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { canAPI, useMe } from '../auth/useMe';
import { when } from '../ops/format';
import { iam, type GroupDetail, type GroupMember, type NewItem, type RoleRef } from './api';
import { Actor, UserStatusChip, checkExpiry, expiry } from './format';
import { ExpiryField } from './ExpiryField';
import { ReasonDialog } from './ReasonDialog';
import { SEARCH_DEBOUNCE_MS } from './Users';
import { AuditLinks, ItemFields, PrivilegedChip, checkItem, privilegedWarning, usePrivileged } from './shared';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input, NativeSelect } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Facts, Muted, PageHeader, TwoColumns, link, mono } from '@/components/page';
import { cn } from '@/lib/utils';

type Open =
  | { kind: 'edit' | 'add-member' | 'add-role' }
  | { kind: 'expiry' | 'remove-member'; m: GroupMember }
  | { kind: 'remove-role'; r: RoleRef }
  | null;

// Group (IAM M4.4): a group's members and roles, and the changes an IAM
// admin can make, each through the reason dialog and only with its code.
export function Group() {
  const { id = '' } = useParams();
  const { data: me } = useMe();
  const q = useQuery({ queryKey: ['iam', 'group', id], queryFn: () => iam.group(id) });
  const [open, setOpen] = useState<Open>(null);
  const can = (code: string) => canAPI(me, code);
  const g = q.data;
  const close = () => setOpen(null);

  return (
    <section>
      <PageHeader title={g ? g.name || g.code : 'Group'}>{g?.description}</PageHeader>
      {g && <AuditLinks links={[['Changes to this group', `target=${g.id}`]]} note="Joining and leaving are recorded on each member's user." />}
      <ErrorLine error={q.error} />
      {g && (
        <>
          <TwoColumns>
            <Card>
              <CardHeader>
                <CardTitle as="h2">Summary</CardTitle>
              </CardHeader>
              <CardContent>
                <Facts>
                  <dt>Code</dt>
                  <dd className={mono}>{g.code}</dd>
                  <dt>Members</dt>
                  <dd className="tabular-nums">{g.members}</dd>
                  <dt>Created</dt>
                  <dd>
                    {when(g.created_at)} by <Actor by={g.created_by} />
                  </dd>
                </Facts>
              </CardContent>
            </Card>
            {(can('iam.groups.update') || (can('iam.groups.members.put') && can('iam.users.list')) || (can('iam.groups.roles.put') && can('iam.roles.list'))) && (
              <Card>
                <CardHeader>
                  <CardTitle as="h2">Actions</CardTitle>
                </CardHeader>
                <CardContent className="flex flex-wrap gap-2">
                  {can('iam.groups.update') && (
                    <Button variant="outline" onClick={() => setOpen({ kind: 'edit' })}>
                      Edit
                    </Button>
                  )}
                  {can('iam.groups.members.put') && can('iam.users.list') && (
                    <Button variant="outline" onClick={() => setOpen({ kind: 'add-member' })}>
                      Add member
                    </Button>
                  )}
                  {can('iam.groups.roles.put') && can('iam.roles.list') && (
                    <Button variant="outline" onClick={() => setOpen({ kind: 'add-role' })}>
                      Add role
                    </Button>
                  )}
                </CardContent>
              </Card>
            )}
          </TwoColumns>
          <Members g={g} can={can} setOpen={setOpen} />
          <GroupRoles g={g} can={can} setOpen={setOpen} />
          <Dialogs g={g} open={open} close={close} />
        </>
      )}
    </section>
  );
}

function Members({ g, can, setOpen }: { g: GroupDetail; can: (c: string) => boolean; setOpen: (o: Open) => void }) {
  const ms = g.member_list ?? [];
  const canPut = can('iam.groups.members.put');
  const canDelete = can('iam.groups.members.delete');
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle as="h2">Members</CardTitle>
      </CardHeader>
      <CardContent>
        {ms.length === 0 ? (
          <Muted>No members.</Muted>
        ) : (
          <Table aria-label="Members">
            <TableHeader>
              <TableRow>
                <TableHead>User</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Expiry</TableHead>
                <TableHead>Granted</TableHead>
                <TableHead>Reason</TableHead>
                {(canPut || canDelete) && <TableHead>Change</TableHead>}
              </TableRow>
            </TableHeader>
            <TableBody>
              {ms.map((m) => (
                <TableRow key={m.user_id} className={cn(m.expired && 'text-muted-foreground')} data-expired={m.expired || undefined}>
                  <TableCell>
                    <Link className={link} to={`/iam/users/${m.user_id}`}>
                      {m.email}
                    </Link>
                  </TableCell>
                  <TableCell>
                    <UserStatusChip status={m.status} />
                  </TableCell>
                  <TableCell title={m.expires_at ? when(m.expires_at) : undefined}>{expiry(m.expires_at, m.expired)}</TableCell>
                  <TableCell>
                    {when(m.granted_at)} by <Actor by={m.granted_by} />
                  </TableCell>
                  <TableCell className="max-w-72 break-words">{m.reason}</TableCell>
                  {(canPut || canDelete) && (
                    <TableCell className="space-x-2 whitespace-nowrap">
                      {canPut && (
                        <Button size="sm" variant="outline" onClick={() => setOpen({ kind: 'expiry', m })} aria-label={`Change expiry of ${m.email}`}>
                          Change expiry
                        </Button>
                      )}
                      {canDelete && (
                        <Button size="sm" variant="destructive" onClick={() => setOpen({ kind: 'remove-member', m })} aria-label={`Remove ${m.email}`}>
                          Remove
                        </Button>
                      )}
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}

function GroupRoles({ g, can, setOpen }: { g: GroupDetail; can: (c: string) => boolean; setOpen: (o: Open) => void }) {
  const rs = g.role_list ?? [];
  const canDelete = can('iam.groups.roles.delete');
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle as="h2">Roles</CardTitle>
      </CardHeader>
      <CardContent>
        {rs.length === 0 ? (
          <Muted>No roles: the members get no access from this group.</Muted>
        ) : (
          <Table aria-label="Roles">
            <TableHeader>
              <TableRow>
                <TableHead>Role</TableHead>
                <TableHead>Code</TableHead>
                <TableHead />
                <TableHead>Granted</TableHead>
                {canDelete && <TableHead>Change</TableHead>}
              </TableRow>
            </TableHeader>
            <TableBody>
              {rs.map((r) => (
                <TableRow key={r.id}>
                  <TableCell>
                    <Link className={link} to={`/iam/roles/${r.id}`}>
                      {r.name || r.code}
                    </Link>
                  </TableCell>
                  <TableCell className={mono}>{r.code}</TableCell>
                  <TableCell>{r.privileged && <PrivilegedChip />}</TableCell>
                  <TableCell>
                    {when(r.granted_at)} by <Actor by={r.granted_by} />
                  </TableCell>
                  {canDelete && (
                    <TableCell>
                      <Button size="sm" variant="destructive" onClick={() => setOpen({ kind: 'remove-role', r })} aria-label={`Remove role ${r.code}`}>
                        Remove
                      </Button>
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}

function Dialogs({ g, open, close }: { g: GroupDetail; open: Open; close: () => void }) {
  const privileged = usePrivileged();
  const held = (g.role_list ?? []).filter((r) => r.privileged).map((r) => r.code);
  const label = g.name || g.code;
  if (!open) return null;
  switch (open.kind) {
    case 'edit':
      return <EditGroup g={g} close={close} />;
    case 'add-member':
      return (
        <AddMember
          g={g}
          close={close}
          warning={held.length > 0 ? privilegedWarning(`${label} holds the privileged role ${held.join(', ')}.`) : undefined}
        />
      );
    case 'expiry':
      return <MemberExpiry g={g} m={open.m} close={close} />;
    case 'remove-member':
      return (
        <ReasonDialog
          title="Remove member"
          summary={`${open.m.email} leaves ${label}, and loses its access on their next request.`}
          action="Remove"
          destructive
          submit={(r) => iam.deleteMember(g.id, open.m.user_id, r)}
          onClose={close}
        />
      );
    case 'add-role':
      return <AddRole g={g} close={close} isPrivileged={privileged.role} />;
    case 'remove-role':
      return (
        <ReasonDialog
          title="Remove role"
          summary={`${label} no longer holds ${open.r.name || open.r.code}: its members lose this access on their next request.`}
          action="Remove"
          destructive
          submit={(r) => iam.deleteGroupRole(g.id, open.r.id, r)}
          onClose={close}
        />
      );
  }
}

function EditGroup({ g, close }: { g: GroupDetail; close: () => void }) {
  const [item, setItem] = useState<NewItem>({ code: g.code, name: g.name, description: g.description });
  return (
    <ReasonDialog
      title="Edit group"
      summary={`The code ${g.code} stays as it is.`}
      action="Save"
      check={() => checkItem(item, false)}
      submit={(r) => iam.updateGroup(g.id, item.name.trim(), item.description, r)}
      onClose={close}
    >
      <ItemFields item={item} onChange={setItem} />
    </ReasonDialog>
  );
}

// AddMember finds a user by email or name through the users list.
function AddMember({ g, close, warning }: { g: GroupDetail; close: () => void; warning?: string }) {
  const [search, setSearch] = useState('');
  const [q, setQ] = useState('');
  const [userId, setUserId] = useState('');
  const [exp, setExp] = useState('');
  useEffect(() => {
    const t = setTimeout(() => setQ(search.trim()), SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(t);
  }, [search]);
  const members = new Set((g.member_list ?? []).filter((m) => !m.expired).map((m) => m.user_id));
  const found = useQuery({
    queryKey: ['iam', 'users', { q, group: '', status: 'active' }, 'picker'],
    queryFn: () => iam.users({ q, group: '', status: 'active' }, ''),
    enabled: q.length > 0,
  });
  const choices = (found.data?.users ?? []).filter((u) => !members.has(u.id));
  return (
    <ReasonDialog
      title="Add member"
      summary={`They get ${g.name || g.code}'s access on their next request.`}
      action="Add member"
      warning={warning}
      check={() => (!userId ? 'Find and choose a user.' : (checkExpiry(exp).error ?? null))}
      submit={(r) => iam.putMember(g.id, userId, r, checkExpiry(exp).iso)}
      onClose={close}
    >
      <Label>
        Find a user
        <Input type="search" value={search} onChange={(e) => setSearch(e.target.value)} placeholder="Email or name" autoComplete="off" />
      </Label>
      <ErrorLine error={found.error} />
      <Label>
        User
        <NativeSelect className="w-full" value={userId} onChange={(e) => setUserId(e.target.value)} disabled={!q}>
          <option value="">{!q ? 'Search first' : found.isFetching ? 'Searching…' : `${choices.length} found: choose one`}</option>
          {choices.map((u) => (
            <option key={u.id} value={u.id}>
              {u.email}
              {u.full_name ? ` (${u.full_name})` : ''}
            </option>
          ))}
        </NativeSelect>
      </Label>
      <ExpiryField value={exp} onChange={setExp} />
    </ReasonDialog>
  );
}

function MemberExpiry({ g, m, close }: { g: GroupDetail; m: GroupMember; close: () => void }) {
  const [exp, setExp] = useState('');
  return (
    <ReasonDialog
      title="Change expiry"
      summary={`${m.email} in ${g.name || g.code}: now ${expiry(m.expires_at, m.expired)}.`}
      action="Change expiry"
      check={() => checkExpiry(exp).error ?? null}
      submit={(r) => iam.putMember(g.id, m.user_id, r, checkExpiry(exp).iso)}
      onClose={close}
    >
      <ExpiryField value={exp} onChange={setExp} />
    </ReasonDialog>
  );
}

function AddRole({ g, close, isPrivileged }: { g: GroupDetail; close: () => void; isPrivileged: (code: string) => boolean }) {
  const roles = useQuery({ queryKey: ['iam', 'roles'], queryFn: iam.roles });
  const held = new Set((g.role_list ?? []).map((r) => r.id));
  const choices = (roles.data ?? []).filter((r) => !held.has(r.id));
  const [roleId, setRoleId] = useState('');
  const chosen = choices.find((r) => r.id === roleId);
  return (
    <ReasonDialog
      title="Add role"
      summary={`Every member of ${g.name || g.code} gets the role's access on their next request.`}
      action="Add role"
      warning={chosen && (chosen.privileged || isPrivileged(chosen.code)) ? privilegedWarning(`${chosen.code} is a privileged role.`) : undefined}
      check={() => (!roleId ? 'Choose a role.' : null)}
      submit={(r) => iam.putGroupRole(g.id, roleId, r)}
      onClose={close}
    >
      <ErrorLine error={roles.error} />
      <Label>
        Role
        <NativeSelect className="w-full" value={roleId} onChange={(e) => setRoleId(e.target.value)}>
          <option value="">Choose a role</option>
          {choices.map((r) => (
            <option key={r.id} value={r.id}>
              {r.name || r.code} ({r.code}){r.privileged ? ', privileged' : ''}
            </option>
          ))}
        </NativeSelect>
      </Label>
    </ReasonDialog>
  );
}
