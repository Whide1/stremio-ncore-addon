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
  torboxCleanup: {
    filmKeepHours: 12,
    seriesKeepDays: 14,
    queueKeepHours: 24,
    stopSeedingSeries: true,
  },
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

describe('torboxCleanup', () => {
  const withCleanup = (patch: object) => ({
    ...baseConfig,
    torboxCleanup: { ...baseConfig.torboxCleanup, ...patch },
  });

  it('is required on create and update', () => {
    const { torboxCleanup: _, ...without } = baseConfig;
    expect(createConfigSchema.safeParse(without).success).toBe(false);
    const { admin: __, ...updateWithout } = without;
    expect(updateConfigSchema.safeParse(updateWithout).success).toBe(false);
  });

  it.each([
    ['filmKeepHours', 5, false],
    ['filmKeepHours', 6, true],
    ['filmKeepHours', 720, true],
    ['filmKeepHours', 721, false],
    ['filmKeepHours', 1.5, false],
    ['seriesKeepDays', 0, false],
    ['seriesKeepDays', 365, true],
    ['seriesKeepDays', 366, false],
    ['queueKeepHours', 0, false],
    ['queueKeepHours', 720, true],
    ['queueKeepHours', 721, false],
    ['queueKeepHours', Number.NaN, false],
  ])('%s = %s is valid: %s', (key, value, valid) => {
    expect(createConfigSchema.safeParse(withCleanup({ [key]: value })).success).toBe(
      valid,
    );
  });
});
