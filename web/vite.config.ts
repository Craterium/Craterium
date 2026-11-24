import { sveltekit } from '@sveltejs/kit/vite';
import adapter from '@sveltejs/adapter-static';
import { defineConfig } from 'vite';

// The panel (Go) serves the built app from its binary. During development Vite
// serves the UI and forwards API and agent traffic to the panel.
const panel = process.env.CRATERIUM_PANEL_DEV_URL ?? 'http://localhost:8420';

export default defineConfig({
  plugins: [
    sveltekit({
      // single page app: every route falls back to index.html, the panel handles it
      adapter: adapter({ fallback: 'index.html', precompress: false }),
      // hashes for SvelteKit's inline bootstrap script; nothing loads from other origins
      csp: {
        mode: 'hash',
        directives: {
          'default-src': ['self'],
          'script-src': ['self'],
          'style-src': ['self', 'unsafe-inline'],
          'img-src': ['self', 'data:'],
          'font-src': ['self'],
          'connect-src': ['self'],
          'object-src': ['none'],
          'base-uri': ['self'],
          'form-action': ['self'],
        },
      },
      version: { pollInterval: 0 },
    }),
  ],
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': { target: panel, ws: true },
      '/healthz': panel,
    },
  },
  build: {
    target: 'es2023',
  },
});
