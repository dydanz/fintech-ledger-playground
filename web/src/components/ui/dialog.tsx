import { useEffect, useId, useRef, type ReactNode } from 'react';
import { cn } from '@/lib/utils';

// Dialog is shadcn/ui's Dialog on the native <dialog> element, opened modal
// when it mounts. Radix Dialog isn't used: its scroll lock injects a
// <style> element, which the console's CSP (default-src 'self') refuses.
// Escape and the close button call onClose; the caller unmounts it.
export function Dialog({
  title,
  description,
  onClose,
  className,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  onClose: () => void;
  className?: string;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const descId = useId();
  useEffect(() => {
    const d = ref.current;
    if (d && !d.open) d.showModal();
    return () => {
      if (d?.open) d.close();
    };
  }, []);
  return (
    <dialog
      ref={ref}
      aria-labelledby={titleId}
      aria-describedby={description ? descId : undefined}
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
      className={cn(
        'm-auto w-[min(32rem,calc(100vw-2rem))] rounded-xl border bg-background p-6 text-foreground shadow-lg backdrop:bg-black/50',
        className,
      )}
    >
      <div className="mb-4 space-y-1.5">
        <h2 id={titleId} className="text-lg leading-none font-semibold">
          {title}
        </h2>
        {description && (
          <div id={descId} className="text-sm text-muted-foreground">
            {description}
          </div>
        )}
      </div>
      {children}
    </dialog>
  );
}
