import { formatPercent } from './format-percent';

describe('formatPercent', () => {
  it.each([
    [0, '0%'],
    [0.425, '43%'],
    [0.999, '100%'],
    [1, '100%'],
  ])('formats %s as %s', (fraction, expected) => {
    expect(formatPercent(fraction)).toBe(expected);
  });
});
