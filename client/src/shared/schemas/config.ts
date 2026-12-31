import { downloadTargetValues } from '@client/shared/config';
import { isValidCron } from 'cron-validator';
import { z } from 'zod/v4';

import { createUserSchema } from './user';

export const torboxCleanupSchema = z.object({
  filmKeepHours: z.number().int().min(6).max(720),
  seriesKeepDays: z.number().int().min(1).max(365),
  queueKeepHours: z.number().int().min(1).max(720),
  stopSeedingSeries: z.boolean(),
});

const baseConfigSchema = z.object({
  localIp: z.ipv4(),
  remoteUrl: z.url().or(z.literal('')),
  admin: createUserSchema,
  deleteAfterHitnrun: z
    .object({
      enabled: z.boolean(),
      cron: z.string(),
    })
    .refine(
      (cronConfig) => {
        if (cronConfig.enabled) {
          return isValidCron(cronConfig.cron);
        }
        return true;
      },
      { path: ['cron'], message: 'Invalid cron expression' },
    ),
  downloadTarget: z.enum(downloadTargetValues),
  // Empty string means no new key (on update: keep the stored key)
  torboxApiKey: z.string().trim(),
  torboxCleanup: torboxCleanupSchema,
});

export const createConfigSchema = baseConfigSchema.refine(
  (config) => config.downloadTarget !== 'torbox' || Boolean(config.torboxApiKey),
  { path: ['torboxApiKey'], message: 'TorBox API key is required.' },
);

export type CreateConfigRequest = z.infer<typeof createConfigSchema>;

// An empty TorBox key on update means "keep the stored key", so no refine here.
export const updateConfigSchema = baseConfigSchema.omit({
  admin: true,
});

export type UpdateConfigRequest = z.infer<typeof updateConfigSchema>;
