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

/** A table cell for a figure or name nobody recorded: a dash to see, "not recorded" to hear. */
export function NotRecorded() {
  return <><span aria-hidden="true">—</span><span className="sr-only">not recorded</span></>;
}
