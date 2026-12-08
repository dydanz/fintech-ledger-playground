import { useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ErrorLine } from '../auth/Notice';
import { iam } from './api';
import { Card, CardContent } from '@/components/ui/card';
import { Input, NativeSelect } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Muted, PageHeader } from '@/components/page';
import { cn } from '@/lib/utils';

// Access (IAM M4.5): the catalog, read only. It comes from code
// (internal/iam/catalog) and is synced at iam-api's start; roles grant its
// entries. Filters live in the address.
export function Access() {
  const [params, setParams] = useSearchParams();
  const kind = params.get('kind') ?? '';
  const service = params.get('service') ?? '';
  const text = params.get('q') ?? '';
  const status = params.get('status') ?? 'live';
  const q = useQuery({ queryKey: ['iam', 'access'], queryFn: iam.access });
  const set = (key: string, value: string, empty = '') =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (value && value !== empty) next.set(key, value);
        else next.delete(key);
        return next;
      },
      { replace: true },
    );
  const all = q.data ?? [];
  const services = [...new Set(all.map((e) => e.service))].sort();
  const t = text.trim().toLowerCase();
  const shown = all
    .filter((e) => (!kind || e.kind === kind) && (!service || e.service === service))
    .filter((e) => (status === 'any' ? true : status === 'retired' ? !!e.retired_at : !e.retired_at))
    .filter((e) => !t || `${e.code} ${e.path} ${e.description}`.toLowerCase().includes(t))
    .sort((a, b) => a.service.localeCompare(b.service) || a.code.localeCompare(b.code));
  return (
    <section>
      <PageHeader title="Access catalog">
        Every API route and console page that needs access, and its code. It comes from the code and changes only with a release; roles grant its entries.
      </PageHeader>
      <form role="search" aria-label="Filter the catalog" className="mb-4 flex flex-wrap items-end gap-3" onSubmit={(e) => e.preventDefault()}>
        <Label className="min-w-64 flex-1">
          Search
          <Input type="search" value={text} onChange={(e) => set('q', e.target.value)} placeholder="Code, path or description" />
        </Label>
        <Label>
          Kind
          <NativeSelect value={kind} onChange={(e) => set('kind', e.target.value)}>
            <option value="">Any kind</option>
            <option value="api">API</option>
            <option value="page">Page</option>
          </NativeSelect>
        </Label>
        <Label>
          Service
          <NativeSelect value={service} onChange={(e) => set('service', e.target.value)}>
            <option value="">Any service</option>
            {services.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
            {service && !services.includes(service) && <option value={service}>{service}</option>}
          </NativeSelect>
        </Label>
        <Label>
          Status
          <NativeSelect value={status} onChange={(e) => set('status', e.target.value, 'live')}>
            <option value="live">Live</option>
            <option value="retired">Retired</option>
            <option value="any">Any</option>
          </NativeSelect>
        </Label>
      </form>
      <ErrorLine error={q.error} />
      {q.isSuccess && (
        <Card>
          <CardContent>
            <Table aria-label="Access catalog">
              <TableHeader>
                <TableRow>
                  <TableHead>Code</TableHead>
                  <TableHead>Kind</TableHead>
                  <TableHead>Service</TableHead>
                  <TableHead>Route or path</TableHead>
                  <TableHead>Description</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {shown.map((e) => (
                  <TableRow key={e.id} className={cn(e.retired_at && 'text-muted-foreground')}>
                    <TableCell className="font-mono text-xs">
                      {e.code} {e.retired_at && <span className="chip c-muted">Retired</span>}
                    </TableCell>
                    <TableCell>{e.kind === 'api' ? 'API' : e.kind === 'page' ? 'Page' : e.kind}</TableCell>
                    <TableCell>{e.service}</TableCell>
                    <TableCell className="font-mono text-xs">{e.method ? `${e.method} ${e.path}` : e.path}</TableCell>
                    <TableCell>{e.description}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <Muted className="mt-3">
              {shown.length} of {all.length} entries.
            </Muted>
          </CardContent>
        </Card>
      )}
    </section>
  );
}
