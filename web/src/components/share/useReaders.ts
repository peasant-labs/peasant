import { useCallback, useEffect, useState } from 'react';
import type { SyncPushResponse } from '@peasant-labs/schema';
import { fetchPublications } from '@/lib/api/publications';
import { readersOf, type Readers } from '@/lib/share/pushSummary';

export interface ReadersRead {
  /** Null until the first read answers. A later read keeps the earlier one on screen. */
  readers: Readers | null;
  error: string | null;
  retry: () => void;
}

/** Who can read the sessions, asked of peasant online once per push answer. */
export function useReaders(sessionIds: readonly string[], answer: SyncPushResponse | null): ReadersRead {
  const [readers, setReaders] = useState<Readers | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [nonce, setNonce] = useState(0);
  const retry = useCallback(() => setNonce((value) => value + 1), []);

  useEffect(() => {
    if (!answer) {
      setReaders(null);
      setError(null);
      return;
    }
    let live = true;
    setError(null);
    fetchPublications(sessionIds, { audience: true })
      .then((publications) => { if (live) setReaders(readersOf(publications)); })
      .catch((cause: unknown) => {
        if (!live) return;
        // What an earlier push left may be out of date by now.
        setReaders(null);
        setError(cause instanceof Error ? cause.message : String(cause));
      });
    return () => { live = false; };
  }, [answer, nonce, sessionIds]);

  return { readers, error, retry };
}
