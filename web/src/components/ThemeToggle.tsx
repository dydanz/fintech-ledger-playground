import { useState } from 'react';
import { Moon, Sun } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { currentTheme, setTheme } from '@/lib/theme';

// ThemeToggle switches between light and dark, and remembers the choice.
export function ThemeToggle() {
  const [dark, setDark] = useState(() => currentTheme() === 'dark');
  function toggle() {
    const next = !dark;
    setTheme(next ? 'dark' : 'light');
    setDark(next);
  }
  return (
    <Button
      variant="outline"
      size="icon"
      aria-label="Dark mode"
      aria-pressed={dark}
      title={dark ? 'Switch to light mode' : 'Switch to dark mode'}
      onClick={toggle}
    >
      {dark ? <Sun aria-hidden /> : <Moon aria-hidden />}
    </Button>
  );
}
