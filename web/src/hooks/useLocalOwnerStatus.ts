'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { type LocalOwnerStatus } from '@peasant-labs/schema';
import { fetchLocalOwnerStatus } from '@/lib/api/localOwner';

/**
 * The local owner status, read once per page load and shared: the app-wide
 * claim prompt and the settings row both need it, so concurrent readers share
 * one in-flight read instead of paying the full status read (which creates the
 * local owner on first use) twice. A reader that asks for a fresh read — after
 * a claim or a decline recorded its decision — bypasses the shared slot.
 */

// One in-flight read serves every mounted reader. The slot clears as soon as
// the read settles, so a later read is never served a stale answer.
let inFlight: Promise<LocalOwnerStatus> | null = null;

function sharedRead(): Promise<LocalOwnerStatus> {
  if (!inFlight) {
    inFlight = fetchLocalOwnerStatus().finally(() => { inFlight = null; });
  }
  return inFlight;
}

export interface LocalOwnerRead {
  /** null while the status is being read or could not be read. */
  status: LocalOwnerStatus | null;
  /** The reason a refused or unreadable status gives, for the row's alert. */
  error: string | null;
  /** Read the status again. `fresh` skips the shared in-flight slot. */
  read: (fresh?: boolean) => void;
}

/** The local owner status, with the shared read. */
export function useLocalOwnerStatus(): LocalOwnerRead {
  const [state, setState] = useState<{ status: LocalOwnerStatus | null; error: string | null }>({ status: null, error: null });
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);

  const read = useCallback((fresh = false) => {
    // The reset keeps the identity it already has when nothing has arrived
    // yet, so a read that changes nothing never re-renders (and never re-runs
    // an effect that reads).
    setState((current) => (current.status === null && current.error === null ? current : { status: null, error: null }));
    void (fresh ? fetchLocalOwnerStatus() : sharedRead()).then(
      (status) => { if (alive.current) setState({ status, error: null }); },
      (failure) => {
        if (alive.current) setState({ status: null, error: failure instanceof Error ? failure.message : String(failure) });
      },
    );
  }, []);

  useEffect(() => { read(); }, [read]);

  // A stable identity: the settings page lists this read in a callback's
  // dependency list, so a fresh object per render would re-run that effect —
  // and each run re-reads, re-renders, and loops without end.
  return useMemo(() => ({ ...state, read }), [state, read]);
}
