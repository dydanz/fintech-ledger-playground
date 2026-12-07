import { applyTheme, currentTheme, setTheme } from './theme';

describe('theme', () => {
  beforeEach(() => {
    localStorage.clear();
    applyTheme('light');
  });

  it('follows the system until a choice is made', () => {
    vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === '(prefers-color-scheme: dark)' }));
    expect(currentTheme()).toBe('dark');
    setTheme('light');
    expect(currentTheme()).toBe('light');
  });

  it('ignores a stored value it does not know', () => {
    localStorage.setItem('ledger-console.theme', 'sepia');
    vi.stubGlobal('matchMedia', () => ({ matches: false }));
    expect(currentTheme()).toBe('light');
  });
});
