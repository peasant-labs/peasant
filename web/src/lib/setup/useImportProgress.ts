'use client';

import { useEffect, useState } from 'react';
import { fetchSyncIngestStatus } from '@/lib/kickstart/client';
import type { SyncIngestProgress, SyncIngestProject, SyncIngestStatus } from '@/lib/kickstart/model';
import { SyncIngestStatusState } from '@/lib/kickstart/values';

/** How often a running import is asked how far it is. */
export const IMPORT_PROGRESS_MS = 1000;

export interface ImportProgress extends SyncIngestProgress {
  /** Sessions read since the first count, and the seconds they took. Finding the sessions is not in it. */
  readonly pace: { readonly read: number; readonly seconds: number };
  /** The same count for each project; empty for an import that no list started. */
  readonly projects: readonly SyncIngestProject[];
}

/**
 * How far a running import has read. The live topic says that an import started
 * and how it ended; the counts in between are only on the status route, so the
 * route is asked while `running` holds and at no other time. Each answer goes to
 * `onStatus` too, because the topic says nothing about the end of an import that
 * this page joined or that a stopped server took with it. A read that fails keeps
 * the last count.
 */
export function useImportProgress(running: boolean, onStatus: (status: SyncIngestStatus) => void): ImportProgress | null {
  const [progress, setProgress] = useState<ImportProgress | null>(null);
  useEffect(() => {
    if (!running) return undefined;
    let current = true;
    let first: { readonly done: number; readonly at: number } | null = null;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const ask = async () => {
      try {
        const status = await fetchSyncIngestStatus();
        if (current) onStatus(status);
        if (current && status.progress !== null) {
          const { done, total } = status.progress;
          first ??= { done, at: Date.now() };
          setProgress({ done, total, pace: { read: done - first.done, seconds: (Date.now() - first.at) / 1000 }, projects: status.projects });
        } else if (current && status.state === SyncIngestStatusState.Running) {
          // A new run that is still looking: what the last one counted is not about it.
          setProgress(null);
        }
      } catch {
        // Asked again on the next tick.
      }
      if (current) timer = setTimeout(() => void ask(), IMPORT_PROGRESS_MS);
    };
    void ask();
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [running, onStatus]);
  return progress;
}

/** Whole seconds since `running` first held. It stops counting, and keeps its value, when the import ends. */
export function useElapsedSeconds(running: boolean): number {
  const [seconds, setSeconds] = useState(0);
  useEffect(() => {
    if (!running) return undefined;
    const start = Date.now();
    const timer = setInterval(() => setSeconds(Math.floor((Date.now() - start) / 1000)), 1000);
    return () => clearInterval(timer);
  }, [running]);
  return seconds;
}
