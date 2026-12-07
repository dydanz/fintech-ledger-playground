// The colour theme: light or dark, kept in localStorage. Without a choice
// it follows the system. Applied as the `dark` class on <html>; main.tsx
// imports this first, so the class is set before React renders (there's no
// inline script: the CSP allows none).

export type Theme = 'light' | 'dark';

const KEY = 'ledger-console.theme';

function stored(): Theme | null {
  try {
    const v = localStorage.getItem(KEY);
    return v === 'light' || v === 'dark' ? v : null;
  } catch {
    return null;
  }
}

export function currentTheme(): Theme {
  const s = stored();
  if (s) return s;
  return typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

export function applyTheme(t: Theme) {
  document.documentElement.classList.toggle('dark', t === 'dark');
}

export function setTheme(t: Theme) {
  try {
    localStorage.setItem(KEY, t);
  } catch {
    /* private mode: the choice lasts for this page only */
  }
  applyTheme(t);
}

applyTheme(currentTheme());
