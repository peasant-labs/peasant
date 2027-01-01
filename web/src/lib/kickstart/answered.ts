import type { KickstartScope } from './values';

/**
 * Which fields were answered in a setup session and not saved yet. The server
 * keeps a session in memory, so it can be gone while a page still shows it; then
 * these are the answers the page puts into the next one. Every tab of this browser
 * shares the note, and it outlives a reload. It holds field names, never a value.
 */
interface Note {
  readonly session: string;
  readonly fields: readonly string[];
}

// For a browser with storage off: this page still knows its own answers.
const notes = new Map<string, Note>();

const keyOf = (scope: KickstartScope) => `peasant.setup-answered.${scope.wire}`;

function read(scope: KickstartScope): Note | null {
  const key = keyOf(scope);
  try {
    const raw: unknown = JSON.parse(window.localStorage.getItem(key) ?? 'null');
    if (raw === null || typeof raw !== 'object') return null;
    const { session, fields } = raw as Partial<Note>;
    return typeof session === 'string' && Array.isArray(fields) ? { session, fields: fields.map(String) } : null;
  } catch {
    return notes.get(key) ?? null;
  }
}

/** The fields answered in this session. None when it was saved, in any tab. */
export function answeredFields(scope: KickstartScope, session: string): ReadonlySet<string> {
  const note = read(scope);
  return new Set(note?.session === session ? note.fields : []);
}

export function noteAnswered(scope: KickstartScope, session: string, fields: readonly string[]): void {
  const note: Note = { session, fields: [...new Set([...answeredFields(scope, session), ...fields])] };
  notes.set(keyOf(scope), note);
  try {
    window.localStorage.setItem(keyOf(scope), JSON.stringify(note));
  } catch {
    // Storage is off: the note above serves this page.
  }
}

/** The session was saved: nothing in it can be lost any more. */
export function forgetAnswered(scope: KickstartScope): void {
  notes.delete(keyOf(scope));
  try {
    window.localStorage.removeItem(keyOf(scope));
  } catch {
    // Storage is off, so nothing was kept there.
  }
}
