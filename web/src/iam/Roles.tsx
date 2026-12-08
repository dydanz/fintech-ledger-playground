import { useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { canAPI, useMe } from '../auth/useMe';
import { iam, type Created, type NewItem } from './api';
import { ReasonDialog } from './ReasonDialog';
import { ItemFields, PrivilegedChip, checkItem, useCodeConflict } from './shared';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Hint } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader, link, mono } from '@/components/page';

// Roles (IAM M4.4): every role, the access entries it holds and the groups
// that hold it.
export function Roles() {
  const { data: me } = useMe();
  const q = useQuery({ queryKey: ['iam', 'roles'], queryFn: iam.roles });
  const [creating, setCreating] = useState(false);
  return (
    <section>
      <PageHeader title="Roles">A role is a set of access entries. Groups hold roles; a privileged role's grants raise a ticket for review.</PageHeader>
      {canAPI(me, 'iam.roles.create') && (
        <div className="mb-4">
          <Button onClick={() => setCreating(true)}>New role</Button>
        </div>
      )}
      <ErrorLine error={q.error} />
      {q.isSuccess && (
        <Card>
          <CardContent>
            <Table aria-label="Roles">
              <TableHeader>
                <TableRow>
                  <TableHead>Role</TableHead>
                  <TableHead>Code</TableHead>
                  <TableHead />
                  <TableHead className="text-right">Entries</TableHead>
                  <TableHead>Groups</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {q.data.map((r) => (
                  <TableRow key={r.id}>
                    <TableCell>
                      <Link className={link} to={`/iam/roles/${r.id}`}>
                        {r.name || r.code}
                      </Link>
                    </TableCell>
                    <TableCell className={mono}>{r.code}</TableCell>
                    <TableCell>{r.privileged && <PrivilegedChip />}</TableCell>
                    <TableCell className="text-right tabular-nums">{r.access}</TableCell>
                    <TableCell>{(r.groups ?? []).join(', ')}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {q.data.length === 0 && <Muted>No roles.</Muted>}
          </CardContent>
        </Card>
      )}
      {creating && <NewRole onClose={() => setCreating(false)} />}
    </section>
  );
}

function NewRole({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate();
  const [item, setItem] = useState<NewItem>({ code: '', name: '', description: '', privileged: false });
  const { codeError, fieldError, clear } = useCodeConflict('role');
  return (
    <ReasonDialog
      title="New role"
      summary="A role starts with no access entries, and no group holds it."
      action="Create role"
      check={() => checkItem(item, true)}
      submit={(r) => iam.createRole({ ...item, name: item.name.trim() }, r)}
      fieldError={fieldError}
      onDone={(x) => navigate(`/iam/roles/${(x as Created).id}`)}
      onClose={onClose}
    >
      <ItemFields
        withCode
        item={item}
        codeError={codeError}
        onChange={(i) => {
          if (i.code !== item.code) clear();
          setItem(i);
        }}
      />
      <div className="grid gap-1.5">
        <label className="flex items-center gap-2 text-sm font-medium">
          <input type="checkbox" checked={!!item.privileged} onChange={(e) => setItem({ ...item, privileged: e.target.checked })} aria-describedby="privileged-hint" />
          Privileged
        </label>
        <Hint id="privileged-hint">
          Fixed once created. Granting a privileged role, or adding someone to a group that holds one, raises the iam-privileged-grant ticket.
        </Hint>
      </div>
    </ReasonDialog>
  );
}
