export function formatTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return String(Math.round(n));
}

/**
 * Whether a list can state this session's tokens. A harness that reports none
 * is stored as 0, the same as a session that used none, and a row has no turns
 * to tell the two apart, so a list leaves a zero out rather than state it.
 */
export function hasTokenCount(totalTokens: number): boolean {
  return totalTokens > 0;
}
