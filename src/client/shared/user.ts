export const UserRole = {
  USER: 'user',
  ADMIN: 'admin',
} as const;
export type UserRole = (typeof UserRole)[keyof typeof UserRole];

export const Language = {
  EN: 'en',
  HU: 'hu',
} as const;
export type Language = (typeof Language)[keyof typeof Language];

// Same members and string values as the Resolution enum of
// @ctrl/video-filename-parser (declaration order kept: it drives option order).
export const Resolution = {
  R2160P: '2160P',
  R1080P: '1080P',
  R720P: '720P',
  R576P: '576P',
  R540P: '540P',
  R480P: '480P',
  R360P: '360P',
} as const;
export type Resolution = (typeof Resolution)[keyof typeof Resolution];

export const resolutionValues: Resolution[] = [
  Resolution.R480P,
  Resolution.R540P,
  Resolution.R576P,
  Resolution.R720P,
  Resolution.R1080P,
  Resolution.R2160P,
] as const;

export const languageValues = [Language.EN, Language.HU] as const;
