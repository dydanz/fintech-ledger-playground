import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';

// `npm run dev` proxies the console API to a running ledger-console, so the
// app can be developed with live reload against `make up`.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  // "@/..." is src/, as in shadcn/ui's components.
  resolve: { alias: { '@': new URL('./src', import.meta.url).pathname } },
  server: { proxy: { '/console/api': 'http://localhost:8090' } },
  // TZ pins clock times in tests; the app shows the viewer's local time.
  test: { environment: 'jsdom', globals: true, setupFiles: ['./src/test/setup.ts'], env: { TZ: 'UTC' } },
});
