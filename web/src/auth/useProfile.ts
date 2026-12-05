import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { useToken } from './session';

// groups are the codes of the user's groups (IAM M2.4, which replaced role).
export type Profile = { id: string; email: string; full_name: string; bio: string; groups: string[] };

// isOps: the user may see the ops screens, as a member of operations or a
// super admin. The console checks each request's access code anyway; this
// only decides what's shown, until M4 reads /api/v1/iam/me.
export function isOps(p: Profile | undefined): boolean {
  return !!p?.groups?.some((g) => g === 'operations' || g === 'super-admins');
}

// useProfile is the signed-in user's profile (auth-api, through the
// console), shared by the Profile page, the nav and the ops guard. Nothing is
// fetched while signed out.
export function useProfile() {
  const token = useToken();
  return useQuery({ queryKey: ['profile'], queryFn: () => api<Profile>('/profile', { auth: true }), enabled: !!token });
}
