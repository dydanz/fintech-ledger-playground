import type { LabelHTMLAttributes } from 'react';
import { cn } from '@/lib/utils';

// shadcn/ui's Label, wrapping its field: the label's text names the field.
export function Label({ className, ...props }: LabelHTMLAttributes<HTMLLabelElement>) {
  return <label className={cn('grid gap-1.5 text-sm leading-none font-medium select-none', className)} {...props} />;
}

export function Hint({ className, ...props }: LabelHTMLAttributes<HTMLSpanElement>) {
  return <span className={cn('text-xs font-normal text-muted-foreground', className)} {...props} />;
}
