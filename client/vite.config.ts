import babel from '@rolldown/plugin-babel';
import tailwindcss from '@tailwindcss/vite';
import { devtools } from '@tanstack/devtools-vite';
import { tanstackRouter } from '@tanstack/router-plugin/vite';
import react, { reactCompilerPreset } from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

/** Paths the Go server answers; the dev server forwards them to it. */
const goServer = 'http://localhost:3000';
const goRoutes = [
  '/api',
  '/manifest.json',
  '/torbox-downloading.mp4',
  '/stremio-ncore-addon-logo-rounded.png',
];

/**
 * Client-only build. client/Dockerfile serves the output (dist) with nginx; the
 * Go server proxies to that container.
 */
export default defineConfig({
  root: 'src',
  publicDir: '../public',
  resolve: {
    tsconfigPaths: true,
  },
  build: {
    outDir: '../dist',
    emptyOutDir: true,
  },
  server: {
    allowedHosts: true,
    proxy: Object.fromEntries(goRoutes.map((route) => [route, goServer])),
  },
  plugins: [
    devtools(),
    tanstackRouter({
      target: 'react',
      autoCodeSplitting: true,
      routesDirectory: './routes',
      generatedRouteTree: './routeTree.gen.ts',
    }),
    react(),
    babel({
      presets: [reactCompilerPreset()],
    }),
    tailwindcss(),
  ],
});
