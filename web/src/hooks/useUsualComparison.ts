'use client';

import { useEffect, useState } from 'react';
import { compareWithUsual, type UsualComparison } from '@peasant-labs/fairtrade/analytics';
import { fetchSessions } from '@/lib/api/sessions';
import { metricsSessions } from '@/lib/adapters/metrics';

/**
 * This session next to the person's others: its time, tokens and tool calls.
 * Null while there is nothing to compare: the list is still being read, the read
 * failed, the session is not on it, or there are too few others.
 *
 * The list is read once, after `ready`, so it never competes with the transcript
 * for the first screen and a session indexed meanwhile does not redraw it.
 */
export function useUsualComparison(sessionId: string, ready: boolean): UsualComparison[] | null {
  const [usual, setUsual] = useState<UsualComparison[] | null>(null);

  useEffect(() => {
    setUsual(null);
    if (!ready) return undefined;
    const controller = new AbortController();
    void fetchSessions(controller.signal)
      .then((sessions) => {
        if (!controller.signal.aborted) setUsual(compareWithUsual(metricsSessions(sessions, []), sessionId));
      })
      .catch(() => undefined);
    return () => controller.abort();
  }, [sessionId, ready]);

  return usual;
}
