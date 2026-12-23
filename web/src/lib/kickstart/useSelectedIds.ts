'use client';

import { useCallback, useRef, useState } from 'react';

/**
 * The selected ids a tree works from, and the write that changes them.
 *
 * A tree computes the next selection from the ids it holds. The served answer
 * moves only when a write settles, so a second tick made before that would be
 * computed without the first and would undo it. The ids last sent stand in for
 * the answer until their write settles; a refused write gives way to the served
 * answer again.
 */
export function useSelectedIds(
  served: readonly string[],
  write: (ids: readonly string[]) => Promise<boolean>,
): { ids: readonly string[]; select: (ids: readonly string[]) => void } {
  const [sent, setSent] = useState<readonly string[] | null>(null);
  const latest = useRef<readonly string[] | null>(null);
  const select = useCallback(
    (ids: readonly string[]) => {
      latest.current = ids;
      setSent(ids);
      void write(ids).finally(() => {
        if (latest.current !== ids) return;
        latest.current = null;
        setSent(null);
      });
    },
    [write],
  );
  return { ids: sent ?? served, select };
}
