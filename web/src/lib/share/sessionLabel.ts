import { summarizePrompt } from '@peasant-labs/fairtrade/ui';

/**
 * How the publish wizard names a session row: its first prompt, its short id,
 * and its date, all in the lowercase chrome the local app uses.
 */

/** The leading characters of a session id that stand for it in a row. */
const SHORT_ID_CHARS = 8;

export function shortSessionId(id: string): string {
  return id.length > SHORT_ID_CHARS ? `${id.slice(0, SHORT_ID_CHARS)}…` : id;
}

/** The row's title: the first prompt, which the list ends in "…" where it cut it, else the short id. */
export function sessionPreviewTitle(preview: string, id: string): string {
  return summarizePrompt(preview) || shortSessionId(id);
}

/** A session's start day, lowercase: "oct 22". */
export function sessionDay(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleDateString('en-US', { month: 'short', day: 'numeric' }).toLowerCase();
}
