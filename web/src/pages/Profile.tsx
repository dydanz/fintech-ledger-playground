import { useEffect, useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { session } from '../auth/session';
import { ErrorLine } from '../auth/Notice';
import { useProfile, type Profile as ProfileData } from '../auth/useProfile';
import { OkLine } from '../auth/Notice';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input, Textarea } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';
import { Muted, PageHeader } from '@/components/page';

export function Profile() {
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const profile = useProfile();

  const [fullName, setFullName] = useState('');
  const [bio, setBio] = useState('');
  useEffect(() => {
    if (profile.data) {
      setFullName(profile.data.full_name);
      setBio(profile.data.bio);
    }
  }, [profile.data]);

  const save = useMutation({
    mutationFn: () => api<ProfileData>('/profile', { method: 'PUT', auth: true, body: { full_name: fullName, bio } }),
    onSuccess: (p) => queryClient.setQueryData(['profile'], p),
  });

  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  // A password change ends every session, this one included (auth-api
  // C1.1), so the user logs in again with the new password.
  const change = useMutation({
    mutationFn: () => api('/password', { method: 'PUT', auth: true, body: { current_password: current, new_password: next } }),
    onSuccess: () => {
      session.end('Password changed. Every session was logged out; log in with the new password.');
      queryClient.clear();
      navigate('/login', { replace: true });
    },
  });

  if (profile.isPending || profile.isError)
    return (
      <section className="max-w-lg">
        <PageHeader title="Profile" />
        {profile.isError ? <ErrorLine error={profile.error} /> : <Muted>Loading your profile…</Muted>}
      </section>
    );

  return (
    <section className="max-w-lg space-y-4">
      <PageHeader title="Profile">{profile.data.email}</PageHeader>
      <Card>
        <CardHeader>
          <CardTitle as="h2">Details</CardTitle>
        </CardHeader>
        <CardContent>
          <form
            className="grid gap-4"
            onSubmit={(e: FormEvent) => {
              e.preventDefault();
              save.mutate();
            }}
          >
            <Label>
              Full name
              <Input value={fullName} onChange={(e) => setFullName(e.target.value)} />
            </Label>
            <Label>
              Bio
              <Textarea value={bio} onChange={(e) => setBio(e.target.value)} />
            </Label>
            <ErrorLine error={save.error} />
            {save.isSuccess && <OkLine>Saved.</OkLine>}
            <Button type="submit" className="justify-self-start" disabled={save.isPending}>
              Save
            </Button>
          </form>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle as="h2">Change password</CardTitle>
          <CardDescription>This logs you out everywhere, including here.</CardDescription>
        </CardHeader>
        <CardContent>
          <form
            className="grid gap-4"
            onSubmit={(e: FormEvent) => {
              e.preventDefault();
              change.mutate();
            }}
          >
            <Label>
              Current password
              <Input type="password" autoComplete="current-password" required value={current} onChange={(e) => setCurrent(e.target.value)} />
            </Label>
            <Label>
              <span>
                New password <Hint>8 to 72 characters</Hint>
              </span>
              <Input
                type="password"
                autoComplete="new-password"
                required
                minLength={8}
                value={next}
                onChange={(e) => setNext(e.target.value)}
              />
            </Label>
            <ErrorLine error={change.error} />
            <Button type="submit" className="justify-self-start" disabled={change.isPending}>
              Change password
            </Button>
          </form>
        </CardContent>
      </Card>
    </section>
  );
}
