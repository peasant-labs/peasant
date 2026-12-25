import { readWholeSession, type WholeSessionRequest } from '@/components/session-detail/v2/lib/downloadSessionJson';

/** What a count answers: a number, or null when the session could not be counted. */
export type UnreadPartsCount = number | null;

/** The count of a scanned session that has not answered yet. */
export const UnreadPartsCounting = Symbol('counting');

/** What the review knows about a scanned session. */
export type UnreadParts = UnreadPartsCount | typeof UnreadPartsCounting;

/**
 * How many parts of a session peasant can't read. A publish leaves them out,
 * because no review can show them. The whole local session names each one, so
 * its list is counted here and no other number is kept in step with it.
 * A session that cannot be read has no count: it is never reported as zero.
 * `held` is the page's own read of the same content, used instead of another
 * one; when it fails or answers null, the session is read here.
 */
export async function countUnreadParts(request: WholeSessionRequest, held: Promise<object | null> | null = null): Promise<UnreadPartsCount> {
  try {
    const session = await held?.catch(() => null) ?? await readSession(request);
    if (session === null) return null;
    const unread: unknown = 'retainedUnknown' in session ? session.retainedUnknown : undefined;
    if (unread === undefined || unread === null) return 0;
    return Array.isArray(unread) ? unread.length : null;
  } catch {
    return null;
  }
}

async function readSession(request: WholeSessionRequest): Promise<object | null> {
  const read = await readWholeSession(request, { signal: new AbortController().signal, isCurrent: () => true });
  return 'payload' in read ? read.payload : null;
}

/** The review's sentence about what a publish leaves out, or null when it leaves nothing out. */
export function unreadPartsLine(counts: readonly UnreadParts[]): string | null {
  if (counts.includes(UnreadPartsCounting)) return 'counting the parts peasant can’t read…';
  if (counts.includes(null)) return 'peasant couldn’t count the parts it can’t read. they are left out of what you publish.';
  const parts = counts.reduce<number>((sum, count) => sum + (typeof count === 'number' ? count : 0), 0);
  if (parts === 0) return null;
  return parts === 1
    ? '1 part peasant can’t read is left out of what you publish.'
    : `${parts.toLocaleString('en-US')} parts peasant can’t read are left out of what you publish.`;
}

/** A finished scan's quiet note: what is left out, after any note the scan already carries. */
export function scanNoteWithUnreadParts(
  note: { line: string; detail?: string } | undefined,
  counts: readonly UnreadParts[],
): { line: string; detail?: string } | undefined {
  const line = unreadPartsLine(counts);
  if (line === null) return note;
  return note ? { ...note, line: `${note.line} ${line}` } : { line };
}
