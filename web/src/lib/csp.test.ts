import html from '../../index.html?raw';

// The console's CSP is default-src 'self' (internal/console/server.go): no
// inline <style>, style attribute or inline script in the page, and nothing
// loaded from another origin. The theme is set by lib/theme.ts, not by an
// inline script in index.html.
describe('index.html under the CSP', () => {
  it('has no inline style or script, and no other origin', () => {
    expect(html).not.toMatch(/<style/i);
    expect(html).not.toMatch(/\sstyle=/i);
    const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)];
    expect(scripts.length).toBeGreaterThan(0);
    for (const [, attrs, body] of scripts) {
      expect(attrs).toMatch(/\bsrc="\/[^/]/);
      expect(body.trim()).toBe('');
    }
    expect(html).not.toMatch(/(src|href)="(https?:)?\/\//i);
  });
});
