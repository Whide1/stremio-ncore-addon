export const downloadTargetValues = ['local', 'torbox'] as const;
export type DownloadTarget = (typeof downloadTargetValues)[number];

/** The defaults of the TorBox cleanup settings, as the server uses them. */
export const defaultTorboxCleanup = {
  filmKeepHours: 12,
  seriesKeepDays: 14,
  queueKeepHours: 24,
  stopSeedingSeries: true,
};
