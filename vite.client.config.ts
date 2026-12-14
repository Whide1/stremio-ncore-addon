import { defineConfig } from 'vite';

import { clientPlugins } from './vite.shared';

/** Paths the Go server answers; the dev server forwards them to it. */
const goServer = 'http://localhost:3000';
const goRoutes = [
  '/api',
  '/manifest.json',
  '/torbox-downloading.mp4',
  '/stremio-ncore-addon-logo-rounded.png',
];

/**
 * Client-only build for the Go server, which embeds the output
 * (src/server-go/internal/web). `pnpm build` still builds the client with
 * the TS server through vite.config.ts.
 */
export default defineConfig({
  root: 'src/client',
  resolve: {
    tsconfigPaths: true,
  },
  build: {
    outDir: '../server-go/internal/web/dist',
    emptyOutDir: true,
  },
  server: {
    allowedHosts: true,
    proxy: Object.fromEntries(goRoutes.map((route) => [route, goServer])),
  },
  plugins: clientPlugins(),
});
