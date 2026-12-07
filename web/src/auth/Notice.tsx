import { useEffect, useState, type HTMLAttributes } from 'react';
import { useLocation } from 'react-router';
import { session } from './session';
import { cn } from '@/lib/utils';

// Notice shows a one-line message: from navigation state ("Account created"),
// or the flash left when a session ended ("Password changed").
export function Notice() {
  const fromState = (useLocation().state as { notice?: string } | null)?.notice;
  const [flash] = useState(() => session.peekFlash());
  useEffect(() => session.dropFlash(), []);
  const notice = fromState ?? flash;
  return notice ? <OkLine role="status">{notice}</OkLine> : null;
}

// OkLine is a short success message, in the ok tone.
export function OkLine({ className, ...props }: HTMLAttributes<HTMLParagraphElement>) {
  return <p className={cn('rounded-md border border-ok-line bg-ok-bg px-3 py-2 text-sm text-ok', className)} {...props} />;
}

// ErrorLine shows an error's message, in the bad tone.
export function ErrorLine({ error }: { error: unknown }) {
  if (!error) return null;
  return (
    <p className="rounded-md border border-bad-line bg-bad-bg px-3 py-2 text-sm text-bad" role="alert">
      {error instanceof Error ? error.message : String(error)}
    </p>
  );
}
