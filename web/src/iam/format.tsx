import { Link } from 'react-router';
import type { UserStatus } from './api';
import { link, mono } from '@/components/page';
import { shortId } from '../ops/format';

const DAY = 24 * 60 * 60 * 1000;
export const MAX_EXPIRY_DAYS = 90;

export function UserStatusChip({ status }: { status: UserStatus }) {
  return <span className={`chip ${status === 'disabled' ? 'c-rej' : 'c-ok'}`}>{status === 'disabled' ? 'Disabled' : 'Active'}</span>;
}

// expiry says when a membership ends, relative to now: "permanent",
// "expired", "expires in 12 days" (rounded), "expires in 5 hours",
// "expires within the hour".
export function expiry(expiresAt: string | null, expired: boolean, now = Date.now()): string {
  if (expired) return 'expired';
  if (!expiresAt) return 'permanent';
  const ms = new Date(expiresAt).getTime() - now;
  if (ms <= 0) return 'expired';
  if (ms >= DAY) {
    const d = Math.round(ms / DAY);
    return `expires in ${d} ${d === 1 ? 'day' : 'days'}`;
  }
  const h = Math.floor(ms / (60 * 60 * 1000));
  if (h < 1) return 'expires within the hour';
  return `expires in ${h} ${h === 1 ? 'hour' : 'hours'}`;
}

// checkExpiry reads a datetime-local value (the user's local time) and
// applies the server's rule before sending: in the future, at most 90 days
// away. It returns the RFC 3339 time, or a sentence.
export function checkExpiry(value: string, now = Date.now()): { iso?: string; error?: string } {
  if (!value) return {};
  const t = new Date(value).getTime();
  if (Number.isNaN(t)) return { error: 'The expiry is not a valid date and time.' };
  if (t <= now) return { error: 'The expiry must be in the future.' };
  if (t > now + MAX_EXPIRY_DAYS * DAY) return { error: `The expiry must be at most ${MAX_EXPIRY_DAYS} days away.` };
  return { iso: new Date(t).toISOString() };
}

// localInput formats a time for a datetime-local input's min and max.
export function localInput(ms: number): string {
  const d = new Date(ms);
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

export const maxExpiryInput = (now = Date.now()) => localInput(now + MAX_EXPIRY_DAYS * DAY);

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// Actor shows who made a change: a user (linked), or cli / system as text.
export function Actor({ by }: { by: string }) {
  if (!uuid.test(by)) return <span>{by || 'unknown'}</span>;
  return (
    <Link className={`${link} ${mono}`} to={`/iam/users/${by}`} title={by}>
      user {shortId(by)}
    </Link>
  );
}
