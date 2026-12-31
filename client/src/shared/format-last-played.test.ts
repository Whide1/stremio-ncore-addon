import { formatLastPlayed } from './format-last-played';

const now = Date.UTC(2026, 11, 30, 12);
const hours = (n: number) => n * 3_600_000;

describe('formatLastPlayed', () => {
  it('shows the episode and the age for a series', () => {
    expect(formatLastPlayed('tt123:2:5', now - hours(72), now)).toBe(
      'S02E05, 3 days ago',
    );
  });

  it('shows only the age for a film', () => {
    expect(formatLastPlayed('tt123', now - hours(5), now)).toBe('5 hours ago');
    expect(formatLastPlayed(undefined, now - hours(72), now)).toBe('3 days ago');
  });

  it('shows only the age for an id it does not understand', () => {
    expect(formatLastPlayed('tt123:x:y', now - hours(48), now)).toBe('2 days ago');
    expect(formatLastPlayed('garbage', now - hours(48), now)).toBe('2 days ago');
  });

  it('is null when nobody played it', () => {
    expect(formatLastPlayed(undefined, undefined, now)).toBeNull();
    expect(formatLastPlayed('tt123:1:1', undefined, now)).toBeNull();
  });

  it('handles minutes and a clock that runs behind', () => {
    expect(formatLastPlayed('tt1', now - 5 * 60_000, now)).toBe('5 minutes ago');
    expect(formatLastPlayed('tt1', now - 10_000, now)).toBe('just now');
    expect(formatLastPlayed('tt1', now + 10_000, now)).toBe('just now');
  });
});
