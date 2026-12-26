import { cleanSessionTitle } from '@peasant-labs/fairtrade/ui';

/** The longest first message shown as a name before it is cut with an ellipsis. */
const MESSAGE_LIMIT = 96;

export interface SessionName {
  readonly text: string;
  /** Whether it is the stored title; otherwise it is the session's first message. */
  readonly stored: boolean;
}

/**
 * What a session is called, the same in every list: its stored title, else its
 * first message, else nothing, and the list shows the short id. Both are the
 * person's or the harness's own words, so their case is never changed.
 */
export function sessionName(title: string | undefined, message: string | undefined): SessionName | null {
  const stored = cleanSessionTitle(title);
  if (stored) return { text: stored, stored: true };
  const words = cleanSessionTitle(message);
  if (!words) return null;
  return { text: words.length > MESSAGE_LIMIT ? `${words.slice(0, MESSAGE_LIMIT - 1).trimEnd()}…` : words, stored: false };
}
