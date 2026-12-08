import { useState } from 'react';
import { Link, useParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { canAPI, useMe } from '../auth/useMe';
import { when } from '../ops/format';
import { SUPER_ADMIN_ROLE, iam, type NewItem, type RoleAccess, type RoleDetail } from './api';
import { AccessPicker } from './AccessPicker';
import { Actor } from './format';
import { ReasonDialog } from './ReasonDialog';
import { AuditLinks, ItemFields, PrivilegedChip, checkItem, privilegedWarning } from './shared';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Facts, Muted, PageHeader, TwoColumns, link, mono } from '@/components/page';
import { cn } from '@/lib/utils';

type Open = { kind: 'edit' | 'grant' } | { kind: 'revoke'; e: RoleAccess } | null;

// Role (IAM M4.4): a role's access entries, by service and kind, and the
// groups that hold it. super-admin is read only: the catalog sync grants
// it every entry.
export function Role() {
  const { id = '' } = useParams();
  const { data: me } = useMe();
  const q = useQuery({ queryKey: ['iam', 'role', id], queryFn: () => iam.role(id) });
  const [open, setOpen] = useState<Open>(null);
  const can = (code: string) => canAPI(me, code);
  const r = q.data;
  const synced = r?.code === SUPER_ADMIN_ROLE;
  const canGrant = !synced && can('iam.roles.access.put') && can('iam.access.list');
  const canRevoke = !synced && can('iam.roles.access.delete');
  const close = () => setOpen(null);

  return (
    <section>
      <PageHeader title={r ? r.name || r.code : 'Role'}>{r?.description}</PageHeader>
      {r && <AuditLinks links={[['Changes to this role', `target=${r.id}`]]} />}
      <ErrorLine error={q.error} />
      {r && (
        <>
          {synced && (
            <Alert className="mb-4" role="note">
              super-admin holds every entry of the catalog: the catalog sync grants it each new one, so its access isn't changed by hand.
            </Alert>
          )}
          <TwoColumns>
            <Card>
              <CardHeader>
                <CardTitle as="h2">Summary</CardTitle>
              </CardHeader>
              <CardContent>
                <Facts>
                  <dt>Code</dt>
                  <dd className={mono}>{r.code}</dd>
                  <dt>Privileged</dt>
                  <dd>{r.privileged ? <PrivilegedChip /> : 'no'}</dd>
                  <dt>Entries</dt>
                  <dd className="tabular-nums">{r.access}</dd>
                  <dt>Created</dt>
                  <dd>
                    {when(r.created_at)} by <Actor by={r.created_by} />
                  </dd>
                  <dt>Groups</dt>
                  <dd>
                    {(r.group_list ?? []).length === 0
                      ? 'none'
                      : (r.group_list ?? []).map((g, i) => (
                          <span key={g.id}>
                            {i > 0 && ', '}
                            <Link className={link} to={`/iam/groups/${g.id}`}>
                              {g.name || g.code}
                            </Link>
                          </span>
                        ))}
                  </dd>
                </Facts>
              </CardContent>
            </Card>
            {(can('iam.roles.update') || canGrant) && (
              <Card>
                <CardHeader>
                  <CardTitle as="h2">Actions</CardTitle>
                </CardHeader>
                <CardContent className="flex flex-wrap gap-2">
                  {can('iam.roles.update') && (
                    <Button variant="outline" onClick={() => setOpen({ kind: 'edit' })}>
                      Edit
                    </Button>
                  )}
                  {canGrant && (
                    <Button variant="outline" onClick={() => setOpen({ kind: 'grant' })}>
                      Grant access
                    </Button>
                  )}
                </CardContent>
              </Card>
            )}
          </TwoColumns>
          <Entries r={r} canRevoke={canRevoke} setOpen={setOpen} />
          <Dialogs r={r} open={open} close={close} />
        </>
      )}
    </section>
  );
}

const kindLabel = (k: string) => (k === 'api' ? 'APIs' : k === 'page' ? 'Pages' : k);

// Entries groups the role's access by service, then kind: "iam-api · APIs".
function Entries({ r, canRevoke, setOpen }: { r: RoleDetail; canRevoke: boolean; setOpen: (o: Open) => void }) {
  const list = r.access_list ?? [];
  const sections = [...new Set(list.map((e) => `${e.service}\u0000${e.kind}`))].sort();
  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle as="h2">Access</CardTitle>
      </CardHeader>
      <CardContent className="space-y-5">
        {list.length === 0 && <Muted>No access entries: the role grants nothing.</Muted>}
        {sections.map((key) => {
          const [service, kind] = key.split('\u0000');
          const name = `${service} · ${kindLabel(kind)}`;
          return (
            <div key={key}>
              <h3 className="mb-2 text-sm font-medium">{name}</h3>
              <Table aria-label={name}>
                <TableHeader>
                  <TableRow>
                    <TableHead>Code</TableHead>
                    <TableHead>{kind === 'api' ? 'Route' : 'Path'}</TableHead>
                    <TableHead>Description</TableHead>
                    <TableHead>Granted</TableHead>
                    {canRevoke && <TableHead>Change</TableHead>}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {list
                    .filter((e) => e.service === service && e.kind === kind)
                    .map((e) => (
                      <TableRow key={e.id} className={cn(e.retired_at && 'text-muted-foreground')}>
                        <TableCell className="font-mono text-xs">
                          {e.code} {e.retired_at && <span className="chip c-muted">Retired</span>}
                        </TableCell>
                        <TableCell className="font-mono text-xs">{e.method ? `${e.method} ${e.path}` : e.path}</TableCell>
                        <TableCell>{e.description}</TableCell>
                        <TableCell>
                          {when(e.granted_at)} by <Actor by={e.granted_by} />
                        </TableCell>
                        {canRevoke && (
                          <TableCell>
                            <Button size="sm" variant="destructive" onClick={() => setOpen({ kind: 'revoke', e })} aria-label={`Revoke ${e.code}`}>
                              Revoke
                            </Button>
                          </TableCell>
                        )}
                      </TableRow>
                    ))}
                </TableBody>
              </Table>
            </div>
          );
        })}
      </CardContent>
    </Card>
  );
}

function Dialogs({ r, open, close }: { r: RoleDetail; open: Open; close: () => void }) {
  if (!open) return null;
  const label = r.name || r.code;
  switch (open.kind) {
    case 'edit':
      return <EditRole r={r} close={close} />;
    case 'grant':
      return <Grant r={r} close={close} />;
    case 'revoke':
      return (
        <ReasonDialog
          title="Revoke access"
          summary={`${label} no longer grants ${open.e.code}: members of its groups lose it on their next request.`}
          action="Revoke"
          destructive
          submit={(reason) => iam.deleteRoleAccess(r.id, open.e.id, reason)}
          onClose={close}
        />
      );
  }
}

function EditRole({ r, close }: { r: RoleDetail; close: () => void }) {
  const [item, setItem] = useState<NewItem>({ code: r.code, name: r.name, description: r.description });
  return (
    <ReasonDialog
      title="Edit role"
      summary={`The code ${r.code} and whether it's privileged stay as they are.`}
      action="Save"
      check={() => checkItem(item, false)}
      submit={(reason) => iam.updateRole(r.id, item.name.trim(), item.description, reason)}
      onClose={close}
    >
      <ItemFields item={item} onChange={setItem} />
    </ReasonDialog>
  );
}

function Grant({ r, close }: { r: RoleDetail; close: () => void }) {
  const catalog = useQuery({ queryKey: ['iam', 'access'], queryFn: iam.access });
  const [accessId, setAccessId] = useState('');
  const held = new Set((r.access_list ?? []).map((e) => e.id));
  return (
    <ReasonDialog
      title="Grant access"
      summary={`Members of ${(r.group_list ?? []).map((g) => g.code).join(', ') || 'no group yet'} get the entry on their next request.`}
      action="Grant"
      warning={r.privileged ? privilegedWarning(`${r.code} is a privileged role.`) : undefined}
      check={() => (!accessId ? 'Choose an entry.' : null)}
      submit={(reason) => iam.putRoleAccess(r.id, accessId, reason)}
      onClose={close}
    >
      <ErrorLine error={catalog.error} />
      {catalog.data && <AccessPicker entries={catalog.data} held={held} value={accessId} onChange={setAccessId} />}
    </ReasonDialog>
  );
}
