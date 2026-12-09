'use client';

import { useCallback, useEffect, useMemo, useSyncExternalStore } from 'react';
import { type LocalOwnerStatus } from '@peasant-labs/schema';
import { fetchLocalOwnerStatus } from '@/lib/api/localOwner';

/**
 * The local owner status, read once per page load and shared: the app-wide
 * claim prompt and the settings row both need it, so concurrent readers share
 * one in-flight read instead of paying the full status read (which creates the
 * local owner on first use) twice — and every mounted reader sees the same
 * settled state. A claim or a decline recorded on one surface (the settings
 * row's fresh read after its decision) rewrites the shared state, so the
 * prompt banner stands down on the spot instead of waiting for a navigation
 * or reload. A reader that asks for a fresh read bypasses the shared in-flight
 * slot; an older read that settles late never clobbers a newer one's answer.
 */

/** The state every mounted reader sees. */
interface SharedState {
  /** null while the status is being read or could not be read. */
  status: LocalOwnerStatus | null;
  /** The reason a refused or unreadable status gives, for the row's alert. */
  error: string | null;
}

// One copy of the state serves every mounted reader; each subscribes and is
// notified whenever a settled read rewrites it.
let shared: SharedState = { status: null, error: null };
const listeners = new Set<() => void>();
// One in-flight read serves every concurrent reader. The slot clears as soon
// as the read settles, so a later read is never served a stale answer.
let inFlight: Promise<LocalOwnerStatus> | null = null;
// The newest read started. An older read that answers late (a timeout from an
// earlier surface's decision) must not overwrite what a newer read found.
let epoch = 0;

function emit() {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

function getSnapshot(): SharedState {
  return shared;
}

function beginRead(fresh: boolean): void {
  const id = ++epoch;
  // The reset keeps the identity it already has when nothing has arrived yet,
  // so a read that changes nothing never re-renders (and never re-runs an
  // effect that reads).
  if (shared.status !== null || shared.error !== null) {
    shared = { status: null, error: null };
    emit();
  }
  const pending = fresh || !inFlight ? fetchLocalOwnerStatus() : inFlight;
  if (pending !== inFlight) inFlight = pending;
  void pending.then(
    (status) => {
      if (inFlight === pending) inFlight = null;
      if (id === epoch) {
        shared = { status, error: null };
        emit();
      }
    },
    (failure) => {
      if (inFlight === pending) inFlight = null;
      if (id === epoch) {
        shared = { status: null, error: failure instanceof Error ? failure.message : String(failure) };
        emit();
      }
    },
  );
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
  const state = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  const read = useCallback((fresh = false) => { beginRead(fresh); }, []);
  useEffect(() => { read(); }, [read]);

  // A stable identity: the settings page lists this read in a callback's
  // dependency list, so a fresh object per render would re-run that effect —
  // and each run re-reads, re-renders, and loops without end.
  return useMemo(() => ({ ...state, read }), [state, read]);
}
