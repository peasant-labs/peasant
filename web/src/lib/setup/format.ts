const countFormat = new Intl.NumberFormat('en-US');

export function formatCount(value: number): string {
  return countFormat.format(value);
}

/** Seconds an import is watched before its speed says anything. */
const ESTIMATE_AFTER_SECONDS = 5;
const ESTIMATE_STEP_SECONDS = 5;

/**
 * About how long the rest takes, from the `read` sessions seen to finish in
 * `seconds`: "about 20 s left", or null while that is too little to go by. It is
 * rounded up, so it never says that nothing is left while something is.
 */
export function formatTimeLeft({ read, left, seconds }: { read: number; left: number; seconds: number }): string | null {
  if (read < 1 || left < 1 || seconds < ESTIMATE_AFTER_SECONDS) return null;
  const rest = (seconds / read) * left;
  const stepped = Math.max(1, Math.ceil(rest / ESTIMATE_STEP_SECONDS)) * ESTIMATE_STEP_SECONDS;
  return stepped < 60 ? `about ${stepped} s left` : `about ${Math.ceil(rest / 60)} min left`;
}

/** Elapsed time as setup says it: "38 s", then "2 min 5 s". */
export function formatElapsed(seconds: number): string {
  if (seconds < 60) return `${seconds} s`;
  const rest = seconds % 60;
  return `${Math.floor(seconds / 60)} min${rest === 0 ? '' : ` ${rest} s`}`;
}
