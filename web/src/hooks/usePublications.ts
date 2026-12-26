import { useEffect, useMemo, useRef, useState } from 'react';
import { fetchPublications, type LocalPublication } from '@/lib/api/publications';

const NONE: ReadonlyMap<string, LocalPublication> = new Map();

/**
 * The publish state of the sessions on screen, by session id: one read for a
 * page of rows, and one more only for rows that join it later. The list never
 * waits for it. A session is absent until its answer comes, and stays absent
 * when the read fails; the next change of the rows asks for it again.
 */
export function usePublications(ids: readonly string[]): ReadonlyMap<string, LocalPublication> {
  const [known, setKnown] = useState(NONE);
  const asked = useRef(new Set<string>());
  const mounted = useRef(false);
  const key = useMemo(() => [...new Set(ids)].sort().join(','), [ids]);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    const missing = key === '' ? [] : key.split(',').filter((id) => !asked.current.has(id));
    if (missing.length === 0) return;
    for (const id of missing) asked.current.add(id);
    fetchPublications(missing)
      .then((answers) => {
        if (mounted.current) setKnown((before) => new Map([...before, ...answers.map((answer) => [answer.sessionId, answer] as const)]));
      })
      .catch(() => { for (const id of missing) asked.current.delete(id); });
  }, [key]);

  return known;
}
