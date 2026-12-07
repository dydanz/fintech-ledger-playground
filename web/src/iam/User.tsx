import { useId, useState } from 'react';
import { Link, useParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { canAPI, useMe } from '../auth/useMe';
import { when } from '../ops/format';
import { iam, type Membership, type UserDetail } from './api';
import { Actor, UserStatusChip, checkExpiry, expiry, localInput, maxExpiryInput } from './format';
import { ReasonDialog } from './ReasonDialog';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input, NativeSelect } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Facts, Muted, PageHeader, TwoColumns, link, mono } from '@/components/page';
import { cn } from '@/lib/utils';

// The dialog that's open, if any: one action at a time.
type Open =
  | { kind: 'disable' | 'enable' | 'sessions' | 'add' }
  | { kind: 'expiry' | 'remove'; m: Membership }
  | null;

// User (IAM M4.3): one user's summary, memberships and effective access,
// and the changes an IAM admin can make. Each action is shown only with its
// API code, and goes through the reason dialog.
export function User() {
  const { id = '' } = useParams();
  const { data: me } = useMe();
  const q = useQuery({ queryKey: ['iam', 'user', id], queryFn: () => iam.user(id) });
  const [open, setOpen] = useState<Open>(null);
  const close = () => setOpen(null);
  const can = (code: string) => canAPI(me, code);
  const u = q.data;

  return (
    <section>
      <PageHeader title={u ? u.email : 'User'}>{u?.full_name}</PageHeader>
      <ErrorLine error={q.error} />
      {u && (
        <>
          <TwoColumns>
            <Card>
              <CardHeader>
                <CardTitle as="h2">Summary</CardTitle>
              </CardHeader>
              <CardContent>
                <Facts>
                  <dt>Status</dt>
                  <dd>
                    <UserStatusChip status={u.status} />
                  </dd>
                  <dt>Created</dt>
                  <dd>{when(u.created_at)}</dd>
                  <dt>Password changed</dt>
                  <dd>{u.password_changed_at ? when(u.password_changed_at) : 'never'}</dd>
                  {u.disabled_at && (
                    <>
                      <dt>Disabled</dt>
                      <dd>{when(u.disabled_at)}</dd>
                    </>
                  )}
                  <dt>Id</dt>
                  <dd className={mono}>{u.id}</dd>
                </Facts>
              </CardContent>
            </Card>
            <Actions u={u} can={can} setOpen={setOpen} />
          </TwoColumns>
          <Memberships u={u} can={can} setOpen={setOpen} />
          <EffectiveAccess u={u} />
          <Dialogs u={u} open={open} close={close} />
        </>
      )}
    </section>
  );
}

function Actions({ u, can, setOpen }: { u: UserDetail; can: (c: string) => boolean; setOpen: (o: Open) => void }) {
  const buttons = [
    u.status === 'active' && can('iam.users.disable') && (
      <Button key="disable" variant="destructive" onClick={() => setOpen({ kind: 'disable' })}>
        Disable
      </Button>
    ),
    u.status === 'disabled' && can('iam.users.enable') && (
      <Button key="enable" variant="outline" onClick={() => setOpen({ kind: 'enable' })}>
        Enable
      </Button>
    ),
    can('iam.users.revoke_sessions') && (
      <Button key="sessions" variant="outline" onClick={() => setOpen({ kind: 'sessions' })}>
        End sessions
      </Button>
    ),
    can('iam.groups.members.put') && can('iam.groups.list') && (
      <Button key="add" variant="outline" onClick={() => setOpen({ kind: 'add' })}>
        Add to group
      </Button>
    ),
  ].filter(Boolean);
  if (buttons.length === 0) return null;
  return (
    <Card>
      <CardHeader>
        <CardTitle as="h2">Actions</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-wrap gap-2">{buttons}</CardContent>
    </Card>
  );
}

function Memberships({ u, can, setOpen }: { u: UserDetail; can: (c: string) => boolean; setOpen: (o: Open) => void }) {
  const ms = u.memberships ?? [];
  const canPut = can('iam.groups.members.put');
  const canDelete = can('iam.groups.members.delete');
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle as="h2">Groups</CardTitle>
      </CardHeader>
      <CardContent>
        {ms.length === 0 ? (
          <Muted>Not in any group: this user has no access.</Muted>
        ) : (
          <Table aria-label="Groups">
            <TableHeader>
              <TableRow>
                <TableHead>Group</TableHead>
                <TableHead>Expiry</TableHead>
                <TableHead>Granted</TableHead>
                <TableHead>Reason</TableHead>
                {(canPut || canDelete) && <TableHead>Change</TableHead>}
              </TableRow>
            </TableHeader>
            <TableBody>
              {ms.map((m) => (
                <TableRow key={m.group_id} className={cn(m.expired && 'text-muted-foreground')} data-expired={m.expired || undefined}>
                  <TableCell>
                    <Link className={link} to={`/iam/groups/${m.group_id}`}>
                      {m.name || m.group}
                    </Link>{' '}
                    <span className={mono}>{m.group}</span>
                  </TableCell>
                  <TableCell title={m.expires_at ? when(m.expires_at) : undefined}>{expiry(m.expires_at, m.expired)}</TableCell>
                  <TableCell>
                    {when(m.granted_at)} by <Actor by={m.granted_by} />
                  </TableCell>
                  <TableCell className="max-w-72 break-words">{m.reason}</TableCell>
                  {(canPut || canDelete) && (
                    <TableCell className="space-x-2 whitespace-nowrap">
                      {canPut && (
                        <Button size="sm" variant="outline" onClick={() => setOpen({ kind: 'expiry', m })} aria-label={`Change expiry of ${m.group}`}>
                          Change expiry
                        </Button>
                      )}
                      {canDelete && (
                        <Button size="sm" variant="destructive" onClick={() => setOpen({ kind: 'remove', m })} aria-label={`Remove from ${m.group}`}>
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

// EffectiveAccess lists every code the user holds, by kind, with the group
// and role it comes from (A§1.3: users -> groups -> roles -> entries).
function EffectiveAccess({ u }: { u: UserDetail }) {
  const grants = u.access ?? [];
  const kinds = [...new Set(grants.map((g) => g.kind))].sort();
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle as="h2">Effective access</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        {grants.length === 0 && <Muted>No access.</Muted>}
        {kinds.map((kind) => (
          <Table key={kind} aria-label={kind === 'page' ? 'Pages' : kind === 'api' ? 'APIs' : kind}>
            <TableHeader>
              <TableRow>
                <TableHead>{kind === 'page' ? 'Page' : kind === 'api' ? 'API' : kind}</TableHead>
                <TableHead>From group</TableHead>
                <TableHead>Through role</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {grants
                .filter((g) => g.kind === kind)
                .map((g) => (
                  <TableRow key={`${g.code}/${g.group}/${g.role}`}>
                    <TableCell className="font-mono text-xs">{g.code}</TableCell>
                    <TableCell>{g.group}</TableCell>
                    <TableCell>{g.role}</TableCell>
                  </TableRow>
                ))}
            </TableBody>
          </Table>
        ))}
      </CardContent>
    </Card>
  );
}

function Dialogs({ u, open, close }: { u: UserDetail; open: Open; close: () => void }) {
  if (!open) return null;
  switch (open.kind) {
    case 'disable':
      return (
        <ReasonDialog
          title="Disable user"
          summary={`Ends every session of ${u.email}, then disables the account. They can't log in until enabled again.`}
          action="Disable"
          destructive
          submit={(r) => iam.userAction(u.id, 'disable', r)}
          onClose={close}
        />
      );
    case 'enable':
      return (
        <ReasonDialog
          title="Enable user"
          summary={`${u.email} can log in again, with the access of their groups.`}
          action="Enable"
          submit={(r) => iam.userAction(u.id, 'enable', r)}
          onClose={close}
        />
      );
    case 'sessions':
      return (
        <ReasonDialog
          title="End sessions"
          summary={`Ends every session of ${u.email}: they have to log in again.`}
          action="End sessions"
          destructive
          submit={(r) => iam.userAction(u.id, 'sessions/revoke', r)}
          onClose={close}
        />
      );
    case 'add':
      return <AddToGroup u={u} close={close} />;
    case 'expiry':
      return <ChangeExpiry u={u} m={open.m} close={close} />;
    case 'remove':
      return (
        <ReasonDialog
          title="Remove from group"
          summary={`${u.email} leaves ${open.m.name || open.m.group}, and loses its access on their next request.`}
          action="Remove"
          destructive
          submit={(r) => iam.deleteMember(open.m.group_id, u.id, r)}
          onClose={close}
        />
      );
  }
}

// ExpiryField is an optional expiry, in the user's local time, at most 90
// days away (the server's rule, checked again before sending).
function ExpiryField({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const hintId = useId();
  return (
    <div className="grid gap-1.5">
      <Label>
        Expires
        <Input
          type="datetime-local"
          value={value}
          min={localInput(Date.now())}
          max={maxExpiryInput()}
          aria-describedby={hintId}
          onChange={(e) => onChange(e.target.value)}
        />
      </Label>
      <Hint id={hintId}>Optional, at most 90 days away. Leave it empty for a permanent membership.</Hint>
    </div>
  );
}

function AddToGroup({ u, close }: { u: UserDetail; close: () => void }) {
  const groups = useQuery({ queryKey: ['iam', 'groups'], queryFn: iam.groups });
  const current = new Set((u.memberships ?? []).filter((m) => !m.expired).map((m) => m.group_id));
  const choices = (groups.data ?? []).filter((g) => !current.has(g.id));
  const [groupId, setGroupId] = useState('');
  const [exp, setExp] = useState('');
  return (
    <ReasonDialog
      title="Add to group"
      summary={`${u.email} gets the group's access on their next request.`}
      action="Add to group"
      check={() => (!groupId ? 'Choose a group.' : (checkExpiry(exp).error ?? null))}
      submit={(r) => iam.putMember(groupId, u.id, r, checkExpiry(exp).iso)}
      onClose={close}
    >
      <ErrorLine error={groups.error} />
      <Label>
        Group
        <NativeSelect className="w-full" value={groupId} onChange={(e) => setGroupId(e.target.value)}>
          <option value="">Choose a group</option>
          {choices.map((g) => (
            <option key={g.id} value={g.id}>
              {g.name || g.code} ({g.code})
            </option>
          ))}
        </NativeSelect>
      </Label>
      <ExpiryField value={exp} onChange={setExp} />
    </ReasonDialog>
  );
}

function ChangeExpiry({ u, m, close }: { u: UserDetail; m: Membership; close: () => void }) {
  const [exp, setExp] = useState('');
  return (
    <ReasonDialog
      title="Change expiry"
      summary={`${u.email} in ${m.name || m.group}: now ${expiry(m.expires_at, m.expired)}.`}
      action="Change expiry"
      check={() => checkExpiry(exp).error ?? null}
      submit={(r) => iam.putMember(m.group_id, u.id, r, checkExpiry(exp).iso)}
      onClose={close}
    >
      <ExpiryField value={exp} onChange={setExp} />
    </ReasonDialog>
  );
}
