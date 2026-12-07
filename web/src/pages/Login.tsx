import { useState, type FormEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router';
import { api } from '../api/client';
import { safeNext, session } from '../auth/session';
import { ErrorLine, Notice } from '../auth/Notice';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Muted, PageHeader, link } from '@/components/page';

type LoginResponse = { access_token: string };

export function Login() {
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await api<LoginResponse>('/auth/login', { method: 'POST', body: { email, password } });
      session.set(res.access_token);
      navigate(safeNext(params.get('next')), { replace: true });
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="mx-auto max-w-sm pt-6">
      <PageHeader title="Log in" />
      <div className="mb-4 empty:hidden">
        <Notice />
      </div>
      <Card>
        <CardContent>
          <form onSubmit={submit} className="grid gap-4">
            <Label>
              Email
              <Input type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
            </Label>
            <Label>
              Password
              <Input type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
            </Label>
            <ErrorLine error={error} />
            <Button type="submit" disabled={busy}>
              {busy ? 'Logging in…' : 'Log in'}
            </Button>
          </form>
        </CardContent>
      </Card>
      <Muted className="mt-4">
        No account yet?{' '}
        <Link className={`${link} text-foreground underline`} to="/register">
          Register
        </Link>
      </Muted>
    </section>
  );
}
