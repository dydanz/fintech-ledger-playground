import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { useToken } from './session';

// Me is GET /api/v1/iam/me (A§1.2), relayed by the console: who the user is,
// their groups and roles, the access codes they hold, and their session.
export type Me = {
  user: { id: string; email: string; full_name: string; status: string };
  groups: { code: string; name: string; expires_at?: string | null }[];
  roles: string[];
  access: { api: string[]; pages: string[] };
  session: { expires_at?: string; idle_expires_at?: string };
};

// useMe is the signed-in user's access, shared by the menu and the page
// checks. Nothing is fetched while signed out. It's cleared with the rest
// of the cache at log out; an access change shows after the next fetch
// (a minute, or a reload).
export function useMe() {
  const token = useToken();
  return useQuery({
    queryKey: ['iam', 'me'],
    queryFn: () => api<Me>('/iam/me', { auth: true }),
    enabled: !!token,
    staleTime: 60_000,
  });
}

// canPage and canAPI say whether the user holds a page or an API code.
// They decide only what's shown: every call is still checked by the guard.
export function canPage(me: Me | undefined, code: string): boolean {
  return !!me?.access.pages.includes(code);
}

export function canAPI(me: Me | undefined, code: string): boolean {
  return !!me?.access.api.includes(code);
}
