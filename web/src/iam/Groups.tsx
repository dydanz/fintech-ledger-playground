import { useState } from 'react';
import { Link, useNavigate } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { canAPI, useMe } from '../auth/useMe';
import { iam, type Created, type NewItem } from './api';
import { ReasonDialog } from './ReasonDialog';
import { ItemFields, PrivilegedChip, checkItem, useCodeConflict, usePrivileged } from './shared';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader, link, mono } from '@/components/page';

// Groups (IAM M4.4): every group, its members and roles. Users get access
// only through groups.
export function Groups() {
  const { data: me } = useMe();
  const q = useQuery({ queryKey: ['iam', 'groups'], queryFn: iam.groups });
  const privileged = usePrivileged();
  const [creating, setCreating] = useState(false);
  return (
    <section>
      <PageHeader title="Groups">Users get access only through groups: a group holds roles, and a role holds access.</PageHeader>
      {canAPI(me, 'iam.groups.create') && (
        <div className="mb-4">
          <Button onClick={() => setCreating(true)}>New group</Button>
        </div>
      )}
      <ErrorLine error={q.error} />
      {q.isSuccess && (
        <Card>
          <CardContent>
            <Table aria-label="Groups">
              <TableHeader>
                <TableRow>
                  <TableHead>Group</TableHead>
                  <TableHead>Code</TableHead>
                  <TableHead className="text-right">Members</TableHead>
                  <TableHead>Roles</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {q.data.map((g) => (
                  <TableRow key={g.id}>
                    <TableCell>
                      <Link className={link} to={`/iam/groups/${g.id}`}>
                        {g.name || g.code}
                      </Link>
                    </TableCell>
                    <TableCell className={mono}>{g.code}</TableCell>
                    <TableCell className="text-right tabular-nums">{g.members}</TableCell>
                    <TableCell>
                      {(g.roles ?? []).join(', ')} {privileged.group(g.roles).length > 0 && <PrivilegedChip />}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {q.data.length === 0 && <Muted>No groups.</Muted>}
          </CardContent>
        </Card>
      )}
      {creating && <NewGroup onClose={() => setCreating(false)} />}
    </section>
  );
}

function NewGroup({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate();
  const [item, setItem] = useState<NewItem>({ code: '', name: '', description: '' });
  const { codeError, fieldError, clear } = useCodeConflict('group');
  return (
    <ReasonDialog
      title="New group"
      summary="A group starts with no members and no roles."
      action="Create group"
      check={() => checkItem(item, true)}
      submit={(r) => iam.createGroup({ ...item, name: item.name.trim() }, r)}
      fieldError={fieldError}
      onDone={(g) => navigate(`/iam/groups/${(g as Created).id}`)}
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
    </ReasonDialog>
  );
}
