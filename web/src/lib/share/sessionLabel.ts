import { sessionName } from '@/lib/sessionName';
import type { ShareSession } from './types';

/**
 * How the publish wizard names a session row: by its name, as home shows it, its
 * short id, and its date.
 */

/** The leading characters of a session id that stand for it in a row. */
const SHORT_ID_CHARS = 8;

export function shortSessionId(id: string): string {
  return id.length > SHORT_ID_CHARS ? `${id.slice(0, SHORT_ID_CHARS)}…` : id;
}

type Named = Pick<ShareSession, 'id' | 'title' | 'preview'>;

/** The row's title: the session's name, else its short id. */
export function sessionTitle({ id, title, preview }: Named): string {
  return sessionName(title, preview)?.text ?? shortSessionId(id);
}

/** Whether the row's title holds somebody's words, which feedback has to hide. */
export const titleHoldsWords = ({ title, preview }: Named): boolean => sessionName(title, preview) !== null;

/** A session's start day, lowercase: "oct 22". */
export function sessionDay(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleDateString('en-US', { month: 'short', day: 'numeric' }).toLowerCase();
}
