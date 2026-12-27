import { useEffect, useMemo, useRef, useState } from 'react';
import { usePublishState } from '@/contexts/PublishContext';
import { fetchPublications, type LocalPublication } from '@/lib/api/publications';

const NONE: ReadonlyMap<string, LocalPublication> = new Map();

/**
 * The publish state of the sessions on screen, by session id. The list never
 * waits for it: a session is absent until its answer comes.
 *
 * It is one read for a page of rows, and one more only for rows that join it.
 * All of them are read again when a publish settles, and when `revision`
 * changes, which says that the list itself was read again: a publish from a
 * terminal or a Git hook arrives no other way. The old answers stay until the
 * new ones come, also when that read fails; the next change of the rows then
 * asks once more.
 */
export function usePublications(ids: readonly string[], revision: unknown): ReadonlyMap<string, LocalPublication> {
  const { settled } = usePublishState();
  const [known, setKnown] = useState(NONE);
  const mounted = useRef(false);
  const key = useMemo(() => [...new Set(ids)].sort().join(','), [ids]);
  /** The reads are numbered, so an older answer never replaces a newer one. */
  const reads = useRef(0);
  /** The last read that asked for each session, until it fails or is out of date. */
  const asked = useRef(new Map<string, number>());
  /** The read each shown answer came from. */
  const shown = useRef(new Map<string, number>());
  const current = useRef({ settled, revision });

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    if (current.current.settled !== settled || current.current.revision !== revision) {
      current.current = { settled, revision };
      // Also for the rows of other pages: they are asked for when they are back.
      asked.current.clear();
    }
    const wanted = key === '' ? [] : key.split(',').filter((id) => !asked.current.has(id));
    if (wanted.length === 0) return;
    const read = ++reads.current;
    for (const id of wanted) asked.current.set(id, read);
    fetchPublications(wanted)
      .then((answers) => {
        if (!mounted.current) return;
        const fresh = answers.filter(({ sessionId }) => read > (shown.current.get(sessionId) ?? 0));
        for (const { sessionId } of fresh) shown.current.set(sessionId, read);
        setKnown((before) => new Map([...before, ...fresh.map((answer) => [answer.sessionId, answer] as const)]));
      })
      .catch(() => { for (const id of wanted) if (asked.current.get(id) === read) asked.current.delete(id); });
  }, [key, settled, revision]);

  return known;
}
