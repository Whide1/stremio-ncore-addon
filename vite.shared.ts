import babel from '@rolldown/plugin-babel';
import tailwindcss from '@tailwindcss/vite';
import { devtools } from '@tanstack/devtools-vite';
import { tanstackRouter } from '@tanstack/router-plugin/vite';
import react, { reactCompilerPreset } from '@vitejs/plugin-react';
import type { PluginOption } from 'vite';

/**
 * The client's plugins, used by vite.client.config.ts.
 */
export const clientPlugins = (): PluginOption[] => [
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
];
