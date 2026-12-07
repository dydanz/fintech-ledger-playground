import type { HTMLAttributes } from 'react';
import { cva, type VariantProps } from 'class-variance-authority';
import { cn } from '@/lib/utils';

// shadcn/ui's Alert, with the console's tones.
const alertVariants = cva(
  'relative w-full rounded-lg border px-4 py-3 text-sm [&>svg]:absolute [&>svg]:top-3.5 [&>svg]:left-4 [&>svg~*]:pl-7',
  {
    variants: {
      tone: {
        default: 'bg-card text-card-foreground',
        ok: 'border-ok-line bg-ok-bg text-ok',
        warn: 'border-warn-line bg-warn-bg text-foreground [&>svg]:text-warn',
        bad: 'border-bad-line bg-bad-bg text-bad',
      },
    },
    defaultVariants: { tone: 'default' },
  },
);

export function Alert({ className, tone, ...props }: HTMLAttributes<HTMLDivElement> & VariantProps<typeof alertVariants>) {
  return <div className={cn(alertVariants({ tone }), className)} {...props} />;
}
