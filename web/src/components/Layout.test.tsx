import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { mockFetch, renderApp, signInAs } from '../test/render';

describe('Layout', () => {
  beforeEach(() => {
    signInAs('ops');
    mockFetch({});
  });

  it('links every screen from the main navigation', async () => {
    renderApp('/');
    await screen.findByRole('link', { name: 'Monitor' });
    const nav = screen.getByRole('navigation', { name: 'Main' });
    const hrefs = within(nav)
      .getAllByRole('link')
      .map((a) => [a.textContent, a.getAttribute('href')]);
    expect(hrefs).toEqual([
      ['Monitor', '/'],
      ['Transactions', '/transactions'],
      ['Accounts', '/accounts'],
      ['My account', '/me'],
    ]);
  });

  it('marks only the current screen, including its sub-pages', async () => {
    renderApp('/accounts/01a1c4f9-6f63-7f06-9452-413ef1830b81');
    await screen.findByRole('link', { name: 'Accounts' });
    const nav = screen.getByRole('navigation', { name: 'Main' });
    const active = within(nav)
      .getAllByRole('link')
      .filter((a) => a.classList.contains('on'))
      .map((a) => a.textContent);
    expect(active).toEqual(['Accounts']);
  });
});

describe('the v2 layout', () => {
  beforeEach(() => {
    localStorage.clear();
    document.documentElement.classList.remove('dark');
  });

  it('groups the menu as the mockup does: Operations, then You', async () => {
    signInAs('ops');
    mockFetch({});
    renderApp('/');
    await screen.findByRole('link', { name: 'Monitor' });
    const nav = screen.getByRole('navigation', { name: 'Main' });
    expect(within(nav).getByText('Operations')).toBeInTheDocument();
    expect(within(nav).getByText('You')).toBeInTheDocument();
    expect(nav.textContent).toMatch(/^Operations.*Monitor.*Transactions.*Accounts.*You.*My account$/);
  });

  it('names the screen in the breadcrumb, with its group and parent', async () => {
    signInAs('ops');
    mockFetch({});
    renderApp('/accounts/01a1c4f9-6f63-7f06-9452-413ef1830b81');
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' });
    expect(crumbs).toHaveTextContent('Operations / Accounts / Account');
    expect(within(crumbs).getByText('Account')).toHaveAttribute('aria-current', 'page');
  });

  it('switches to dark mode and back, and remembers the choice', async () => {
    renderApp('/login');
    const toggle = screen.getByRole('button', { name: 'Dark mode' });
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    await userEvent.setup().click(toggle);
    expect(document.documentElement).toHaveClass('dark');
    expect(localStorage.getItem('ledger-console.theme')).toBe('dark');
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
    await userEvent.setup().click(toggle);
    expect(document.documentElement).not.toHaveClass('dark');
    expect(localStorage.getItem('ledger-console.theme')).toBe('light');
  });

  it('starts in the remembered theme', () => {
    localStorage.setItem('ledger-console.theme', 'dark');
    renderApp('/login');
    expect(screen.getByRole('button', { name: 'Dark mode' })).toHaveAttribute('aria-pressed', 'true');
  });
});
