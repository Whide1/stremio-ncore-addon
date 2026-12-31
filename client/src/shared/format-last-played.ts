const relativeTime = new Intl.RelativeTimeFormat('en', { numeric: 'always' });

const units: [Intl.RelativeTimeFormatUnit, number][] = [
  ['day', 86_400_000],
  ['hour', 3_600_000],
  ['minute', 60_000],
];

function formatAgo(playedAt: number, now: number): string {
  const elapsed = Math.max(0, now - playedAt);
  for (const [unit, size] of units) {
    if (elapsed >= size) {
      return relativeTime.format(-Math.floor(elapsed / size), unit);
    }
  }
  return 'just now';
}

/** "tt123:2:5" -> "S02E05". A film id, or anything else, gives null. */
function formatEpisode(videoId: string | undefined): string | null {
  const match = /^tt\d+:(\d+):(\d+)$/.exec(videoId ?? '');
  if (!match) {
    return null;
  }
  return `S${match[1]!.padStart(2, '0')}E${match[2]!.padStart(2, '0')}`;
}

/**
 * "S02E05, 3 days ago" for a series, "3 days ago" for a film (or an id that
 * is not understood). null when nobody played it.
 */
export function formatLastPlayed(
  lastVideoId: string | undefined,
  lastPlayedAt: number | undefined,
  now: number = Date.now(),
): string | null {
  if (lastPlayedAt === undefined) {
    return null;
  }
  const ago = formatAgo(lastPlayedAt, now);
  const episode = formatEpisode(lastVideoId);
  return episode ? `${episode}, ${ago}` : ago;
}
