import { useState } from 'react';
import type { AccessEntry } from './api';
import { Input, NativeSelect } from '@/components/ui/input';
import { Label } from '@/components/ui/label';

// AccessPicker chooses one entry of the live catalog (iam.access.list) to
// grant a role. Retired entries and those the role already holds aren't
// offered; the list filters by text, kind and service.
export function AccessPicker({
  entries,
  held,
  value,
  onChange,
}: {
  entries: AccessEntry[];
  held: Set<string>;
  value: string;
  onChange: (id: string) => void;
}) {
  const [text, setText] = useState('');
  const [kind, setKind] = useState('');
  const [service, setService] = useState('');
  const live = entries.filter((e) => !e.retired_at && !held.has(e.id));
  const services = [...new Set(live.map((e) => e.service))].sort();
  const t = text.trim().toLowerCase();
  const shown = live
    .filter((e) => (!kind || e.kind === kind) && (!service || e.service === service))
    .filter((e) => !t || `${e.code} ${e.path} ${e.description}`.toLowerCase().includes(t))
    .sort((a, b) => a.code.localeCompare(b.code));
  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap items-end gap-2">
        <Label className="min-w-40 flex-1">
          Filter entries
          <Input type="search" value={text} onChange={(e) => setText(e.target.value)} placeholder="Code, path or description" autoComplete="off" />
        </Label>
        <Label>
          Kind
          <NativeSelect value={kind} onChange={(e) => setKind(e.target.value)}>
            <option value="">Any kind</option>
            <option value="api">API</option>
            <option value="page">Page</option>
          </NativeSelect>
        </Label>
        <Label>
          Service
          <NativeSelect value={service} onChange={(e) => setService(e.target.value)}>
            <option value="">Any service</option>
            {services.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </NativeSelect>
        </Label>
      </div>
      <fieldset className="max-h-64 overflow-y-auto rounded-md border p-2">
        <legend className="px-1 text-sm font-medium">Entry ({shown.length})</legend>
        {shown.length === 0 && <p className="p-2 text-sm text-muted-foreground">No entry matches.</p>}
        {shown.map((e) => (
          <label key={e.id} className="flex cursor-pointer items-start gap-2 rounded px-2 py-1.5 text-sm hover:bg-accent">
            <input type="radio" name="access-entry" value={e.id} checked={value === e.id} onChange={() => onChange(e.id)} className="mt-1" />
            <span className="grid gap-0.5">
              <span className="font-mono text-xs">{e.code}</span>
              <span className="text-xs text-muted-foreground">
                {e.kind === 'api' ? `${e.service} · ${e.method ?? ''} ${e.path}` : `${e.service} · page ${e.path}`}
                {e.description ? ` · ${e.description}` : ''}
              </span>
            </span>
          </label>
        ))}
      </fieldset>
    </div>
  );
}
