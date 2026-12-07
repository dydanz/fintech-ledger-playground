import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { useToken } from './session';

// groups are the codes of the user's groups (IAM M2.4, which replaced role).
export type Profile = { id: string; email: string; full_name: string; bio: string; groups: string[] };

// useProfile is the signed-in user's profile (iam-api, through the
// console), for the Profile page. Nothing is fetched while signed out. What
// the user may see comes from useMe.
export function useProfile() {
  const token = useToken();
  return useQuery({ queryKey: ['profile'], queryFn: () => api<Profile>('/profile', { auth: true }), enabled: !!token });
}
