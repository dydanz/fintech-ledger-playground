import type { HTMLAttributes, ReactNode } from 'react';
import { cn } from '@/lib/utils';

// The building blocks every screen shares: the title and its line, muted
// text, the KPI tiles and a two-column grid (mockup v2).

export function PageHeader({ title, children }: { title: ReactNode; children?: ReactNode }) {
  return (
    <div className="mb-5">
      <h1>{title}</h1>
      {children && <div className="mt-1 text-sm text-muted-foreground">{children}</div>}
    </div>
  );
}

export function Muted({ className, ...props }: HTMLAttributes<HTMLParagraphElement>) {
  return <p className={cn('text-sm text-muted-foreground', className)} {...props} />;
}

export function Tiles({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('mb-5 grid grid-cols-[repeat(auto-fill,minmax(200px,1fr))] gap-3', className)} {...props} />;
}

export function Tile({ k, v, s, tone, testId }: { k: ReactNode; v: ReactNode; s?: ReactNode; tone?: string; testId?: string }) {
  return (
    <div className="rounded-xl border bg-card p-4 shadow-xs">
      <div className="text-xs font-medium text-muted-foreground">{k}</div>
      <div className={cn('mt-1 text-2xl font-semibold tracking-tight tabular-nums', tone)} data-testid={testId}>
        {v}
      </div>
      {s && <div className="mt-1 text-xs text-muted-foreground">{s}</div>}
    </div>
  );
}

export function TwoColumns({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('grid items-start gap-4 lg:grid-cols-[1.6fr_1fr]', className)} {...props} />;
}

// Facts is a definition list of label and value pairs.
export function Facts({ className, ...props }: HTMLAttributes<HTMLDListElement>) {
  return (
    <dl
      className={cn('grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm [&_dd]:break-all [&_dt]:text-muted-foreground', className)}
      {...props}
    />
  );
}

export const mono = 'font-mono text-xs text-muted-foreground';
export const link = 'underline-offset-4 hover:underline';
