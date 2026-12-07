import { clsx, type ClassValue } from 'clsx';
import { twMerge } from 'tailwind-merge';

// cn joins class names, a later Tailwind utility winning over an earlier
// one (shadcn/ui's helper).
export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}
