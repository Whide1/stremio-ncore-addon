import { describe, expect, it } from 'vitest';

import { createConfigSchema, updateConfigSchema } from './config';
import { createUserSchema } from './user';

const admin = {
  username: 'admin',
  password: 'secret',
  preferredLanguage: 'en',
  preferredResolutions: ['720P'],
};

const baseConfig = {
  localIp: '192.168.1.10',
  remoteUrl: '',
  admin,
  deleteAfterHitnrun: { enabled: false, cron: '0 * * * *' },
  downloadTarget: 'local',
  torboxApiKey: '',
};

function issues(result: { success: boolean; error?: { issues: unknown[] } }) {
  return (result.error?.issues ?? []) as {
    path: (string | number)[];
    message: string;
  }[];
}

describe('createConfigSchema', () => {
  it('accepts a valid local config', () => {
    expect(createConfigSchema.safeParse(baseConfig).success).toBe(true);
  });

  it('requires the TorBox key for the torbox target', () => {
    const result = createConfigSchema.safeParse({
      ...baseConfig,
      downloadTarget: 'torbox',
      torboxApiKey: '',
    });
    expect(result.success).toBe(false);
    expect(issues(result)).toContainEqual(
      expect.objectContaining({
        path: ['torboxApiKey'],
        message: 'TorBox API key is required.',
      }),
    );
  });

  it('rejects an invalid cron when enabled', () => {
    const result = createConfigSchema.safeParse({
      ...baseConfig,
      deleteAfterHitnrun: { enabled: true, cron: 'nope' },
    });
    expect(result.success).toBe(false);
    expect(issues(result)).toContainEqual(
      expect.objectContaining({
        path: ['deleteAfterHitnrun', 'cron'],
        message: 'Invalid cron expression',
      }),
    );
  });

  it('accepts an invalid cron when disabled', () => {
    const result = createConfigSchema.safeParse({
      ...baseConfig,
      deleteAfterHitnrun: { enabled: false, cron: 'nope' },
    });
    expect(result.success).toBe(true);
  });
});

describe('updateConfigSchema', () => {
  it('accepts an empty TorBox key with the torbox target', () => {
    const { admin: _admin, ...rest } = baseConfig;
    const result = updateConfigSchema.safeParse({
      ...rest,
      downloadTarget: 'torbox',
      torboxApiKey: '',
    });
    expect(result.success).toBe(true);
  });
});

describe('createUserSchema', () => {
  it('reports the required-field messages', () => {
    const result = createUserSchema.safeParse({
      username: '',
      password: '',
      preferredLanguage: 'en',
      preferredResolutions: [],
    });
    expect(result.success).toBe(false);
    const messages = issues(result).map((i) => i.message);
    expect(messages).toContain('Username is required');
    expect(messages).toContain('Password is required');
    expect(messages).toContain('At least one resolution is required');
  });
});
