import { defineConfig } from 'oxlint';

export default defineConfig({
  plugins: ['typescript', 'import'],
  settings: { react: { version: '19.2.4' } },
  overrides: [
    {
      files: ['./src/client/**/*.{ts,tsx}'],
      plugins: ['react'],
      rules: {
        // The client talks to the server only through the OpenAPI contract.
        'no-restricted-imports': [
          'error',
          {
            patterns: [
              {
                group: ['@server/*'],
                message: 'Use the generated API types in @client/integrations/api.',
              },
            ],
          },
        ],
      },
    },
    {
      files: ['./src/server/**/*.ts'],
      env: {
        node: true,
      },
      rules: {
        'no-console': 'warn',
        'typescript/consistent-type-imports': 'error',
      },
    },
  ],
});
