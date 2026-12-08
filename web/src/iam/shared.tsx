import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ApiError } from '../api/client';
import { Link } from 'react-router';
import { canAPI, canPage, useMe } from '../auth/useMe';
import { iam, type NewItem } from './api';
import { Input, Textarea } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';

// What the groups and roles screens share (IAM M4.4).

export function PrivilegedChip() {
  return <span className="chip c-warn">Privileged</span>;
}

// usePrivileged says which roles are privileged (iam-admin, super-admin and
// any role created so), from the roles list, so a dialog can warn before a
// grant that raises the iam-privileged-grant ticket. Without
// iam.roles.list it knows none, and iam-api still raises the ticket.
export function usePrivileged() {
  const { data: me } = useMe();
  const roles = useQuery({ queryKey: ['iam', 'roles'], queryFn: iam.roles, enabled: canAPI(me, 'iam.roles.list') });
  const privileged = new Set((roles.data ?? []).filter((r) => r.privileged).map((r) => r.code));
  return {
    role: (code: string) => privileged.has(code),
    // A group is privileged when it holds a privileged role.
    group: (roleCodes: string[] | null | undefined) => (roleCodes ?? []).filter((c) => privileged.has(c)),
  };
}

export const privilegedWarning = (what: string) =>
  `${what} This takes effect at once, and raises the iam-privileged-grant ticket for review.`;

// ItemFields are a new group's or role's code, name and description, or
// an existing one's name and description (the code is fixed).
export function ItemFields({
  item,
  onChange,
  withCode,
  codeError,
}: {
  item: NewItem;
  onChange: (i: NewItem) => void;
  withCode?: boolean;
  codeError?: string | null;
}) {
  return (
    <>
      {withCode && (
        <div className="grid gap-1.5">
          <Label>
            Code
            <Input
              value={item.code}
              onChange={(e) => onChange({ ...item, code: e.target.value })}
              aria-invalid={!!codeError || undefined}
              aria-describedby="code-hint"
              autoComplete="off"
            />
          </Label>
          {codeError ? (
            <p id="code-hint" role="alert" className="text-xs text-bad">
              {codeError}
            </p>
          ) : (
            <Hint id="code-hint">2–50 lower-case letters, digits or dashes, starting with a letter. Fixed once created.</Hint>
          )}
        </div>
      )}
      <Label>
        Name
        <Input value={item.name} onChange={(e) => onChange({ ...item, name: e.target.value })} autoComplete="off" />
      </Label>
      <Label>
        Description
        <Textarea className="min-h-14" value={item.description} onChange={(e) => onChange({ ...item, description: e.target.value })} />
      </Label>
    </>
  );
}

// checkItem applies the server's rules (admin.validNew) before sending.
export const CODE_FORMAT = /^[a-z][a-z0-9-]{1,49}$/;
export function checkItem(i: NewItem, withCode: boolean): string | null {
  if (withCode && !CODE_FORMAT.test(i.code)) return 'The code must be 2–50 lower-case letters, digits or dashes, starting with a letter.';
  const n = [...i.name.trim()].length;
  if (n < 1 || n > 100) return 'The name must be 1–100 characters.';
  if ([...i.description].length > 500) return 'The description must be at most 500 characters.';
  return null;
}

// useCodeConflict shows a 409 conflict on the code field, not as a sentence.
export function useCodeConflict(kind: 'group' | 'role') {
  const [codeError, setCodeError] = useState<string | null>(null);
  const fieldError = (err: unknown) => {
    if (err instanceof ApiError && err.code === 'conflict') {
      setCodeError(`A group or role with this code already exists. Choose another code for the ${kind}.`);
      return true;
    }
    setCodeError(null);
    return false;
  };
  return { codeError, fieldError, clear: () => setCodeError(null) };
}

// AuditLinks open the audit log filtered on this screen's user, group or
// role (IAM M4.5), for a user who can read it.
export function AuditLinks({ links, note }: { links: [label: string, query: string][]; note?: string }) {
  const { data: me } = useMe();
  if (!canPage(me, 'page.iam.audit')) return null;
  return (
    <nav aria-label="Audit log" className="-mt-3 mb-4 flex flex-wrap gap-4 text-sm">
      {links.map(([label, query]) => (
        <Link key={query} className="text-muted-foreground underline underline-offset-4 hover:text-foreground" to={`/iam/audit?${query}`}>
          {label}
        </Link>
      ))}
      {note && <span className="text-muted-foreground">{note}</span>}
    </nav>
  );
}
