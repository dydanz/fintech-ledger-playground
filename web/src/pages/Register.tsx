import { useState, type FormEvent } from 'react';
import { Link, useNavigate } from 'react-router';
import { api } from '../api/client';
import { ErrorLine } from '../auth/Notice';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';
import { Muted, PageHeader, link } from '@/components/page';

export function Register() {
  const navigate = useNavigate();
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await api('/auth/register', { method: 'POST', body: { email, password } });
      navigate('/login', { state: { notice: 'Account created. Log in to continue.' } });
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="mx-auto max-w-sm pt-6">
      <PageHeader title="Register" />
      <Card>
        <CardContent>
          <form onSubmit={submit} className="grid gap-4">
            <Label>
              Email
              <Input type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
            </Label>
            <Label>
              <span>
                Password <Hint>8 to 72 characters</Hint>
              </span>
              <Input
                type="password"
                autoComplete="new-password"
                required
                minLength={8}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
              />
            </Label>
            <ErrorLine error={error} />
            <Button type="submit" disabled={busy}>
              {busy ? 'Creating…' : 'Create account'}
            </Button>
          </form>
        </CardContent>
      </Card>
      <Muted className="mt-4">
        Already registered?{' '}
        <Link className={`${link} text-foreground underline`} to="/login">
          Log in
        </Link>
      </Muted>
    </section>
  );
}
