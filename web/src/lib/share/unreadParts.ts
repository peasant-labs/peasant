import { readWholeSession, type WholeSessionRequest } from '@/components/session-detail/v2/lib/downloadSessionJson';

/** What a finished scan knows: a count, or null when the session could not be counted. */
export type UnreadPartsCount = number | null;

/**
 * How many parts of a session peasant can't read. A publish leaves them out,
 * because no review can show them. The whole local session names each one, so
 * its list is counted here and no other number is kept in step with it.
 * A session that cannot be read has no count: it is never reported as zero.
 */
export async function countUnreadParts(request: WholeSessionRequest): Promise<UnreadPartsCount> {
  try {
    const read = await readWholeSession(request, { signal: new AbortController().signal, isCurrent: () => true });
    if (!('payload' in read)) return null;
    const unread: unknown = 'retainedUnknown' in read.payload ? read.payload.retainedUnknown : undefined;
    if (unread === undefined || unread === null) return 0;
    return Array.isArray(unread) ? unread.length : null;
  } catch {
    return null;
  }
}

/** The review's sentence about what a publish leaves out, or null when it leaves nothing out. */
export function unreadPartsLine(counts: readonly UnreadPartsCount[]): string | null {
  if (counts.includes(null)) return 'peasant couldn’t count the parts it can’t read. they are left out of what you publish.';
  const parts = counts.reduce<number>((sum, count) => sum + (count ?? 0), 0);
  if (parts === 0) return null;
  return parts === 1
    ? '1 part peasant can’t read is left out of what you publish.'
    : `${parts.toLocaleString('en-US')} parts peasant can’t read are left out of what you publish.`;
}

/** A finished scan's quiet note: what is left out, after any note the scan already carries. */
export function scanNoteWithUnreadParts(
  note: { line: string; detail?: string } | undefined,
  counts: readonly UnreadPartsCount[],
): { line: string; detail?: string } | undefined {
  const line = unreadPartsLine(counts);
  if (line === null) return note;
  return note ? { ...note, line: `${note.line} ${line}` } : { line };
}
