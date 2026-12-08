import { useId } from 'react';
import { localInput, maxExpiryInput } from './format';
import { Input } from '@/components/ui/input';
import { Hint, Label } from '@/components/ui/label';

// ExpiryField is an optional expiry, in the user's local time, at most 90
// days away (the server's rule, checked again before sending).
export function ExpiryField({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const hintId = useId();
  return (
    <div className="grid gap-1.5">
      <Label>
        Expires
        <Input
          type="datetime-local"
          value={value}
          min={localInput(Date.now())}
          max={maxExpiryInput()}
          aria-describedby={hintId}
          onChange={(e) => onChange(e.target.value)}
        />
      </Label>
      <Hint id={hintId}>Optional, at most 90 days away. Leave it empty for a permanent membership.</Hint>
    </div>
  );
}
