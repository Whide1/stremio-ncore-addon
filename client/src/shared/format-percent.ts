/** Formats a 0..1 fraction as a whole percentage, e.g. 0.425 -> "43%". */
export function formatPercent(fraction: number): string {
  return `${Math.round(fraction * 100)}%`;
}
