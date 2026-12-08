import { useId, useState, type FormEvent, type ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import type { ChangeResult } from './api';
import { errorSentence } from './errors';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Dialog } from '@/components/ui/dialog';
import { Hint, Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/input';

// The server's rule (admin.Service): 10 to 500 characters after trimming,
// counted as characters, not bytes.
export const REASON_MIN = 10;
export const REASON_MAX = 500;
export const reasonLength = (s: string) => [...s.trim()].length;

// ReasonDialog is the one way every IAM change is made (IAM M4): the reason
// the audit row keeps, a summary of what the change does, and any fields
// of its own (children). check runs before sending and returns a sentence
// when the fields are wrong. On success the IAM queries are refetched; a
// "stale" answer keeps the dialog open to say so.
export function ReasonDialog({
  title,
  summary,
  action,
  destructive,
  children,
  check,
  submit,
  onClose,
  onDone,
  fieldError,
  warning,
}: {
  title: string;
  summary: ReactNode;
  action: string;
  destructive?: boolean;
  children?: ReactNode;
  check?: () => string | null;
  submit: (reason: string) => Promise<unknown>;
  onClose: () => void;
  // onDone runs after a change succeeds, with its answer (e.g. to open a
  // new group). fieldError lets a caller show an error on its own field
  // (a code that exists); it returns true when it did.
  onDone?: (result: unknown) => void;
  fieldError?: (err: unknown) => boolean;
  warning?: ReactNode;
}) {
  const qc = useQueryClient();
  const [reason, setReason] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [pending, setPending] = useState(false);
  const [stale, setStale] = useState(false);
  const countId = useId();
  const n = reasonLength(reason);
  const ok = n >= REASON_MIN && n <= REASON_MAX;

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (!ok || pending) return;
    const bad = check?.();
    if (bad) {
      setError(bad);
      return;
    }
    setError(null);
    setPending(true);
    try {
      const res = await submit(reason.trim());
      await qc.invalidateQueries({ queryKey: ['iam'] });
      if ((res as ChangeResult)?.cache === 'stale') setStale(true);
      else onClose();
      onDone?.(res);
    } catch (err) {
      if (!fieldError?.(err)) setError(errorSentence(err));
    } finally {
      setPending(false);
    }
  }

  return (
    <Dialog title={title} description={summary} onClose={onClose}>
      {stale ? (
        <div className="space-y-4">
          <Alert tone="warn" role="status">
            Saved. Users who are logged in now get this access at their next login: their sessions couldn't be updated.
          </Alert>
          <div className="flex justify-end">
            <Button onClick={onClose}>Close</Button>
          </div>
        </div>
      ) : (
        <form className="space-y-4" onSubmit={onSubmit} noValidate>
          {children}
          {warning && (
            <Alert tone="warn" data-testid="privileged-warning">
              {warning}
            </Alert>
          )}
          <div className="grid gap-1.5">
            <Label>
              Reason
              <Textarea
                value={reason}
                onChange={(e) => setReason(e.target.value)}
                placeholder="A ticket reference or a sentence: it's kept in the audit log"
                aria-describedby={countId}
              />
            </Label>
            <Hint id={countId} aria-live="polite">
              {n} / {REASON_MAX} characters{n < REASON_MIN ? `, at least ${REASON_MIN}` : ''}
            </Hint>
          </div>
          {error && (
            <Alert tone="bad" role="alert">
              {error}
            </Alert>
          )}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="outline" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" variant={destructive ? 'destructive' : 'default'} disabled={!ok || pending}>
              {action}
            </Button>
          </div>
        </form>
      )}
    </Dialog>
  );
}
