import type { KickstartScope } from './values';

/**
 * Which fields were answered in a setup session and not saved yet, each with the
 * value it was changed from. The server keeps a session in memory, so it can be
 * gone while a page still shows it; then these are the answers the page puts into
 * the next one, and the old value tells whether the saved settings changed
 * meanwhile. Every tab of this browser shares the note, and it outlives a reload.
 */
interface Note {
  readonly session: string;
  /** The value before the first answer, as JSON, by field. */
  readonly fields: Readonly<Record<string, string>>;
}

// For a browser with storage off or full: this page still knows its own answers.
const notes = new Map<string, Note>();

const keyOf = (scope: KickstartScope) => `peasant.setup-answered.${scope.wire}`;

function read(scope: KickstartScope): Note | null {
  const key = keyOf(scope);
  const mine = notes.get(key) ?? null;
  try {
    const raw: unknown = JSON.parse(window.localStorage.getItem(key) ?? 'null');
    if (raw === null || typeof raw !== 'object') return mine;
    const { session, fields } = raw as Partial<Note>;
    return typeof session === 'string' && fields !== null && typeof fields === 'object' ? { session, fields } : mine;
  } catch {
    return mine;
  }
}

/** The fields answered in this session, with what each was before. None when it was saved, in any tab. */
export function answeredFields(scope: KickstartScope, session: string): ReadonlyMap<string, string> {
  const note = read(scope);
  return new Map(note?.session === session ? Object.entries(note.fields) : []);
}

/** Add answered fields. A field that is noted already keeps the value it had before its first answer. */
export function noteAnswered(scope: KickstartScope, session: string, before: ReadonlyMap<string, string>): void {
  const note: Note = { session, fields: Object.fromEntries([...before, ...answeredFields(scope, session)]) };
  notes.set(keyOf(scope), note);
  try {
    window.localStorage.setItem(keyOf(scope), JSON.stringify(note));
    notes.delete(keyOf(scope));
  } catch {
    // Storage is off or full: the note above serves this page, and an older one must not.
    forgetStored(scope);
  }
}

/** The session was saved: nothing in it can be lost any more. */
export function forgetAnswered(scope: KickstartScope): void {
  notes.delete(keyOf(scope));
  forgetStored(scope);
}

function forgetStored(scope: KickstartScope): void {
  try {
    window.localStorage.removeItem(keyOf(scope));
  } catch {
    // Storage is off, so nothing was kept there.
  }
}
