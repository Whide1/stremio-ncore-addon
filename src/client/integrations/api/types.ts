import type { DownloadTarget } from '@client/shared/config';
import type { Language, Resolution, UserRole } from '@client/shared/user';

import type { components } from './schema.gen';

type Schemas = components['schemas'];

export type User = Schemas['User'];
export type Configuration = Schemas['Configuration'];
export type TorrentSummary = Schemas['TorrentSummary'];
export type TorrentFileSummary = Schemas['TorrentFileSummary'];
export type DeleteUnnecessaryTorrentsResponse =
  Schemas['DeleteUnnecessaryTorrentsResponse'];

// The client's own enums must match the contract: a mismatch fails `pnpm typecheck`.
type Equals<A, B> =
  (<T>() => T extends A ? 1 : 2) extends <T>() => T extends B ? 1 : 2 ? true : false;
type Assert<T extends true> = T;

type _EnumChecks = [
  Assert<Equals<UserRole, Schemas['UserRole']>>,
  Assert<Equals<Language, Schemas['Language']>>,
  Assert<Equals<Resolution, Schemas['Resolution']>>,
  Assert<Equals<DownloadTarget, Schemas['DownloadTarget']>>,
];
