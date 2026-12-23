'use client';

import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { SyncJobStep, zSessionsPayload, type LocalPublication, type SyncJob } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { summarizePrompt } from '@peasant-labs/fairtrade/ui';
import { fetchPublications } from '@/lib/api/publications';
import { fetchSyncJobs, stopSyncJob } from '@/lib/api/syncJobs';
import { decodeLocalAnswer, localRefusal, readLocalAnswer } from '@/lib/api/validated-local';
import { parseProjectHash, transcriptHref } from '@/lib/navigation/projectRoutes';
import { endedView, runningView, type PublishJobView } from '@/lib/share/publishJobs';
import { shortSessionId } from '@/lib/share/sessionLabel';

/** How often the running publishes are read while there is one. */
export const JOBS_POLL_MS = 1_000;
/** How long to wait after a read that failed. */
export const JOBS_RETRY_MS = 5_000;

export interface PublishJob extends PublishJobView {
  id: string;
  title: string;
  /** The session's transcript on this computer. */
  href?: string;
  cancelling: boolean;
}

export interface PublishJobs {
  /** The running publishes, and those this page saw end, oldest first. */
  jobs: readonly PublishJob[];
  /** Stop one. The job stays listed and then says what was already sent. */
  cancel: (sessionId: string) => void;
  /** Take an ended publish off the list. */
  dismiss: (sessionId: string) => void;
  /** Read the list for as long as a push this page sent has no answer. */
  watch: (push: Promise<unknown>) => void;
}

/** Outside the provider nothing is listed. A publish runs the same without its list. */
const NOTHING_LISTED: PublishJobs = Object.freeze({ jobs: [], cancel: () => {}, dismiss: () => {}, watch: () => {} });

const PublishJobsContext = createContext<PublishJobs>(NOTHING_LISTED);

export const usePublishJobs = (): PublishJobs => useContext(PublishJobsContext);

interface Tracked {
  job: SyncJob;
  title: string;
  href?: string;
  /** Resolves to the publication as it was when the publish was first seen. */
  before: Promise<LocalPublication | null>;
  cancelled: boolean;
  /** Why the last cancel did not work. */
  refused?: string;
  ended?: PublishJobView;
}

async function readPublication(sessionId: string): Promise<LocalPublication | null> {
  return (await fetchPublications([sessionId]).catch(() => []))[0] ?? null;
}

async function readNames(ids: readonly string[]): Promise<Map<string, { title: string; href?: string }>> {
  const path = `${LocalRoute.GetSessionSummariesByID.path()}?${new URLSearchParams({ ids: ids.join(',') })}`;
  const answer = await readLocalAnswer(path);
  if (!answer.ok) throw localRefusal(LocalRoute.GetSessionSummariesByID.path(), answer);
  const { sessions } = decodeLocalAnswer(LocalRoute.GetSessionSummariesByID.path(), answer, zSessionsPayload);
  return new Map((sessions ?? []).map((session) => {
    const project = parseProjectHash(session.projectHash);
    return [session.id, {
      title: summarizePrompt(session.preview ?? '') || shortSessionId(session.id),
      ...(project ? { href: transcriptHref(project, session.id) } : {}),
    }];
  }));
}

function usePublishJobsStore(): PublishJobs {
  const [tracked, setTracked] = useState<ReadonlyMap<string, Tracked>>(() => new Map());
  const latest = useRef(tracked);
  const waiting = useRef(0);
  const timer = useRef<number | undefined>(undefined);
  const reading = useRef(false);
  const live = useRef(false);
  const settling = useRef(new WeakSet<SyncJob>());

  const change = useCallback((next: (previous: ReadonlyMap<string, Tracked>) => ReadonlyMap<string, Tracked>) => {
    if (!live.current) return;
    latest.current = next(latest.current);
    setTracked(latest.current);
  }, []);
  const edit = useCallback((id: string, patch: Partial<Tracked>, only?: SyncJob) => change((previous) => {
    const entry = previous.get(id);
    // `only`: a later publish of the same session took the entry over.
    if (!entry || (only && entry.job !== only)) return previous;
    return new Map(previous).set(id, { ...entry, ...patch });
  }), [change]);

  const settle = useCallback(async (id: string, entry: Tracked) => {
    if (settling.current.has(entry.job)) return;
    settling.current.add(entry.job);
    const [before, after] = await Promise.all([entry.before, readPublication(id)]);
    const cancelled = latest.current.get(id)?.cancelled ?? entry.cancelled;
    edit(id, { ended: endedView({ job: entry.job, before, after, cancelled }) }, entry.job);
  }, [edit]);

  const read = useCallback(async () => {
    if (reading.current) return;
    reading.current = true;
    window.clearTimeout(timer.current);
    let wait = JOBS_POLL_MS;
    try {
      // A privacy check publishes nothing and ends with the page that shows it.
      const running = (await fetchSyncJobs()).filter((job) => job.step !== SyncJobStep.Checking);
      const now = new Map(running.map((job) => [job.sessionId, job]));
      const previous = latest.current;
      const added = running.filter((job) => !previous.has(job.sessionId) || previous.get(job.sessionId)!.ended);
      change((entries) => {
        const next = new Map(entries);
        for (const job of running) {
          const entry = next.get(job.sessionId);
          if (entry && !entry.ended) { next.set(job.sessionId, { ...entry, job }); continue; }
          next.delete(job.sessionId);
          next.set(job.sessionId, { job, title: entry?.title ?? shortSessionId(job.sessionId), href: entry?.href, before: readPublication(job.sessionId), cancelled: false });
        }
        return next;
      });
      if (added.length > 0) {
        readNames(added.map((job) => job.sessionId))
          .then((names) => { for (const [id, name] of names) edit(id, name); })
          // The short id stands in for a title that could not be read.
          .catch(() => {});
      }
      for (const [id, entry] of latest.current) if (!entry.ended && !now.has(id)) void settle(id, entry);
    } catch {
      // No answer says nothing about how a publish ended, so the list stays as it is.
      wait = JOBS_RETRY_MS;
    } finally {
      reading.current = false;
      const running = [...latest.current.values()].some((entry) => !entry.ended && !settling.current.has(entry.job));
      if (live.current && (running || waiting.current > 0)) timer.current = window.setTimeout(() => void read(), wait);
    }
  }, [change, edit, settle]);

  // A reload, or a tab that comes back, finds what the server still runs.
  useEffect(() => {
    live.current = true;
    void read();
    const onVisible = () => { if (!document.hidden) void read(); };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      live.current = false;
      window.clearTimeout(timer.current);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [read]);

  const watch = useCallback((push: Promise<unknown>) => {
    waiting.current += 1;
    void read();
    const done = () => { waiting.current -= 1; void read(); };
    push.then(done, done);
  }, [read]);

  const cancel = useCallback((id: string) => {
    edit(id, { cancelled: true, refused: undefined });
    stopSyncJob(id).then(read, (error: unknown) => {
      edit(id, { cancelled: false, refused: error instanceof Error ? error.message : String(error) });
    });
  }, [edit, read]);

  const dismiss = useCallback((id: string) => change((previous) => {
    const next = new Map(previous);
    if (next.get(id)?.ended) next.delete(id);
    return next;
  }), [change]);

  const jobs = useMemo(() => [...tracked].map(([id, entry]): PublishJob => ({
    id,
    title: entry.title,
    href: entry.href,
    cancelling: entry.cancelled && !entry.ended,
    ...(entry.ended ?? runningView(entry.job)),
    ...(entry.refused && !entry.ended ? { line: `it was not cancelled. ${entry.refused}` } : {}),
  })), [tracked]);

  return useMemo(() => ({ jobs, cancel, dismiss, watch }), [jobs, cancel, dismiss, watch]);
}

/** Mounted once in the app shell, above every page. */
export function PublishJobsProvider({ children }: { children: ReactNode }) {
  return <PublishJobsContext.Provider value={usePublishJobsStore()}>{children}</PublishJobsContext.Provider>;
}
