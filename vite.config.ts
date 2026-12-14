import path from 'node:path';

import fullstack from '@vite-fullstack/plugin';
import { defineConfig } from 'vite';
import { viteStaticCopy } from 'vite-plugin-static-copy';

import { clientPlugins } from './vite.shared';

export default defineConfig({
  build: {
    emptyOutDir: true,
  },
  server: {
    allowedHosts: true,
  },
  plugins: [
    ...clientPlugins(),
    fullstack(),
    viteStaticCopy({
      environment: 'server',
      targets: [
        {
          src: [path.resolve(import.meta.dirname, './src/server/db/migrations/**/*')],
          dest: './migrations',
          rename: { stripBase: 3 },
        },
      ],
    }),
  ],
});
