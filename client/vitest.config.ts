import tailwindcss from '@tailwindcss/vite';
import { playwright } from '@vitest/browser-playwright';
import { defineConfig } from 'vitest/config';

import { allowClipboard } from './src/test-utils/commands';

export default defineConfig({
  // Tests render with the app's real styles: shadcn/ui components are sized and
  // laid out by Tailwind utilities.
  plugins: [tailwindcss()],
  resolve: {
    tsconfigPaths: true,
  },
  test: {
    globals: true,
    sequence: {
      shuffle: true,
    },
    reporters: ['default'],
    coverage: {
      include: ['**/src/**/*.ts', '**/src/**/*.tsx'],
      provider: 'istanbul',
      reportsDirectory: './coverage',
      reporter: ['text', 'json-summary', 'cobertura'],
      clean: true,
      enabled: true,
      exclude: [
        '**/*.test.ts',
        '**/*.test.tsx',
        'coverage/**',
        '**/src/test-utils/**',
        '**/*.constants.ts',
        '**/mocks/**',
        '**/*.gen.ts',
        '**/constants/**',
      ],
    },
    projects: [
      // client
      {
        extends: true,
        test: {
          include: ['src/**/*.test.ts', 'src/**/*.test.tsx'],
          setupFiles: ['./src/test-utils/setup.ts'],
          browser: {
            enabled: true,
            provider: playwright(),
            headless: true,
            instances: [{ browser: 'chromium' }],
            screenshotFailures: false,
            commands: {
              allowClipboard,
            },
          },
        },
      },
    ],
  },
});
