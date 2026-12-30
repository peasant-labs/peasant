'use client';

import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { SyncJobStep, zSessionsPayload, type LocalPublication, type SyncJob, type SyncPushResponse, type SyncPushSessionResult } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { fetchPublications } from '@/lib/api/publications';
import { fetchSyncJobs, stopSyncJob } from '@/lib/api/syncJobs';
import { decodeLocalAnswer, localRefusal, readLocalAnswer } from '@/lib/api/validated-local';
import { parseProjectHash, transcriptHref } from '@/lib/navigation/projectRoutes';
import { endedView, runningView, type PublishJobView } from '@/lib/share/publishJobs';
import { shortSessionId } from '@/lib/share/sessionLabel';
import { sessionName } from '@/lib/sessionName';

/** How often the running publishes are read while there is one. */
export const JOBS_POLL_MS = 1_000;
/** How long to wait after a read that failed. */
export const JOBS_RETRY_MS = 5_000;
/** How long a cancel looks for a publish that was sent and is not listed yet. */
const CANCEL_TRIES = 8;
const CANCEL_RETRY_MS = 250;
/** Where the pages of this browser tell each other what was cancelled. */
export const CANCELS_CHANNEL = 'peasant-publish-cancels';
const NEVER_LISTED = 'peasant does not list this publish yet. try again.';

/** Sent between pages: the press of a cancel, and its withdrawal when the server refused it. */
export interface CancelNotice {
  sessionId: string;
  cancelled: boolean;
}

function isCancelNotice(value: unknown): value is CancelNotice {
  return typeof value === 'object' && value !== null
    && 'sessionId' in value && typeof value.sessionId === 'string'
    && 'cancelled' in value && typeof value.cancelled === 'boolean';
}

export interface PublishJob extends PublishJobView {
  id: string;
  title: string;
  /** The session's transcript on this computer. */
  href?: string;
  cancelling: boolean;
}

/** A session of a push, with its stored title when the page that sent it has one. */
export interface WatchedSession {
  id: string;
  title?: string;
}

export interface PublishJobs {
  /** The running publishes, and those this page saw end, oldest first. */
  jobs: readonly PublishJob[];
  /** What the server ran when it was last read, by session, privacy checks included. */
  running: ReadonlyMap<string, SyncJob>;
  /** Stop one. The job stays listed and then says what was already sent. Resolves to why it was refused, if it was. */
  cancel: (sessionId: string) => Promise<string | undefined>;
  /** Whether the session's current or last publish was cancelled, on this page or another one. */
  wasCancelled: (sessionId: string) => boolean;
  /** Take an ended publish off the list. */
  dismiss: (sessionId: string) => void;
  /**
   * This page sent a push of these sessions: forget how their last publish
   * ended, read the list until the answer, and let it say how each one ended.
   * The list names a session by the stored title given here, else by its first
   * message: no read it makes carries the stored title.
   */
  watch: (sessions: readonly WatchedSession[], push: Promise<SyncPushResponse>) => void;
  /** Read the list until the returned function is called. */
  follow: () => () => void;
  /**
   * Be told of publishes that ended and that no page of this tab sent, all that
   * ended by one read of the list together. A push given to `watch` is not told:
   * its sender knows its end. Returns how to stop.
   */
  onEndedElsewhere: (listener: (sessionIds: readonly string[]) => void) => () => void;
}

/** Outside the provider nothing is listed. A publish runs the same without its list. */
const NOTHING_LISTED: PublishJobs = Object.freeze({ jobs: [], running: new Map(), cancel: async () => undefined, wasCancelled: () => false, dismiss: () => {}, watch: () => {}, follow: () => () => {}, onEndedElsewhere: () => () => {} });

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

async function readNames(ids: readonly string[], titles: ReadonlyMap<string, string>): Promise<Map<string, { title: string; href?: string }>> {
  const path = `${LocalRoute.GetSessionSummariesByID.path()}?${new URLSearchParams({ ids: ids.join(',') })}`;
  const answer = await readLocalAnswer(path);
  if (!answer.ok) throw localRefusal(LocalRoute.GetSessionSummariesByID.path(), answer);
  const { sessions } = decodeLocalAnswer(LocalRoute.GetSessionSummariesByID.path(), answer, zSessionsPayload);
  return new Map((sessions ?? []).map((session) => {
    const project = parseProjectHash(session.projectHash);
    return [session.id, {
      title: sessionName(titles.get(session.id), session.preview)?.text ?? shortSessionId(session.id),
      ...(project ? { href: transcriptHref(project, session.id) } : {}),
    }];
  }));
}

function usePublishJobsStore(): PublishJobs {
  const [tracked, setTracked] = useState<ReadonlyMap<string, Tracked>>(() => new Map());
  const [running, setRunning] = useState<ReadonlyMap<string, SyncJob>>(() => new Map());
  const cancelled = useRef(new Set<string>());
  /** The stored titles this page's pushes came with. */
  const titles = useRef(new Map<string, string>());
  // What this page's own pushes say of each session, until it was used.
  const answers = useRef(new Map<string, Promise<SyncPushSessionResult | undefined>>());
  /** The sessions of this page's pushes that have no answer yet. */
  const unanswered = useRef(new Set<string>());
  const channel = useRef<BroadcastChannel | null>(null);
  const latest = useRef(tracked);
  const waiting = useRef(0);
  const timer = useRef<number | undefined>(undefined);
  const reading = useRef(false);
  const live = useRef(false);
  const settling = useRef(new WeakSet<SyncJob>());
  const listeners = useRef(new Set<(sessionIds: readonly string[]) => void>());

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
    const own = answers.current.get(id);
    const answer = await own;
    if (answers.current.get(id) === own) answers.current.delete(id);
    const [before, after] = await Promise.all([entry.before, readPublication(id)]);
    const cancelled = latest.current.get(id)?.cancelled ?? entry.cancelled;
    edit(id, { ended: endedView({ job: entry.job, before, after, cancelled, answer }) }, entry.job);
  }, [edit]);

  const read = useCallback(async () => {
    if (reading.current) return;
    reading.current = true;
    window.clearTimeout(timer.current);
    let wait = JOBS_POLL_MS;
    try {
      const listed = await fetchSyncJobs();
      if (live.current) setRunning(new Map(listed.map((job) => [job.sessionId, job])));
      // A privacy check publishes nothing and ends with the page that shows it.
      const running = listed.filter((job) => job.step !== SyncJobStep.Checking);
      const now = new Map(running.map((job) => [job.sessionId, job]));
      const previous = latest.current;
      const added = running.filter((job) => !previous.has(job.sessionId) || previous.get(job.sessionId)!.ended);
      change((entries) => {
        const next = new Map(entries);
        for (const job of running) {
          const entry = next.get(job.sessionId);
          if (entry && !entry.ended) { next.set(job.sessionId, { ...entry, job }); continue; }
          // A publish that replaces an ended one was sent by another page: the
          // cancel belonged to the one before.
          if (entry?.ended) cancelled.current.delete(job.sessionId);
          next.delete(job.sessionId);
          next.set(job.sessionId, { job, title: entry?.title ?? shortSessionId(job.sessionId), href: entry?.href, before: readPublication(job.sessionId), cancelled: cancelled.current.has(job.sessionId) });
        }
        return next;
      });
      if (added.length > 0) {
        readNames(added.map((job) => job.sessionId), titles.current)
          .then((names) => { for (const [id, name] of names) edit(id, name); })
          // The short id stands in for a title that could not be read.
          .catch(() => {});
      }
      const over = [...latest.current].filter(([id, entry]) => !entry.ended && !now.has(id) && !settling.current.has(entry.job));
      const elsewhere = over.map(([id]) => id).filter((id) => !answers.current.has(id));
      for (const [id, entry] of over) void settle(id, entry);
      if (elsewhere.length > 0) for (const listener of listeners.current) listener(elsewhere);
    } catch {
      // No answer says nothing about how a publish ended, so the list stays as it is.
      wait = JOBS_RETRY_MS;
    } finally {
      reading.current = false;
      const running = [...latest.current.values()].some((entry) => !entry.ended && !settling.current.has(entry.job));
      if (live.current && (running || waiting.current > 0)) timer.current = window.setTimeout(() => void read(), wait);
    }
  }, [change, edit, settle]);

  const mark = useCallback((notice: CancelNotice) => {
    if (notice.cancelled) cancelled.current.add(notice.sessionId); else cancelled.current.delete(notice.sessionId);
    edit(notice.sessionId, { cancelled: notice.cancelled });
  }, [edit]);

  // A reload, or a tab that comes back, finds what the server still runs.
  useEffect(() => {
    live.current = true;
    void read();
    const onVisible = () => { if (!document.hidden) void read(); };
    document.addEventListener('visibilitychange', onVisible);
    const cancels = typeof BroadcastChannel === 'undefined' ? null : new BroadcastChannel(CANCELS_CHANNEL);
    channel.current = cancels;
    if (cancels) cancels.onmessage = ({ data }: MessageEvent<unknown>) => {
      if (!isCancelNotice(data)) return;
      // Only for a publish this page follows: the mark of any other would wait
      // here for the session's next publish.
      const entry = latest.current.get(data.sessionId);
      if (unanswered.current.has(data.sessionId) || (entry && !entry.ended)) mark(data);
    };
    return () => {
      live.current = false;
      cancels?.close();
      channel.current = null;
      window.clearTimeout(timer.current);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [mark, read]);

  const follow = useCallback(() => {
    waiting.current += 1;
    void read();
    let following = true;
    return () => {
      if (!following) return;
      following = false;
      waiting.current -= 1;
      void read();
    };
  }, [read]);

  const onEndedElsewhere = useCallback((listener: (sessionIds: readonly string[]) => void) => {
    listeners.current.add(listener);
    return () => { listeners.current.delete(listener); };
  }, []);

  const cancel = useCallback(async (id: string) => {
    const tell = (pressed: boolean) => {
      const notice: CancelNotice = { sessionId: id, cancelled: pressed };
      mark(notice);
      channel.current?.postMessage(notice);
    };
    edit(id, { refused: undefined });
    tell(true);
    try {
      // A push this page has just sent may not be listed yet. Without this a
      // cancel in that moment would stop nothing and say it did.
      for (let left = CANCEL_TRIES; !(await stopSyncJob(id)) && unanswered.current.has(id); left -= 1) {
        if (left === 0) throw new Error(NEVER_LISTED);
        await new Promise((next) => window.setTimeout(next, CANCEL_RETRY_MS));
      }
      void read();
      return undefined;
    } catch (error) {
      const refused = error instanceof Error ? error.message : String(error);
      tell(false);
      edit(id, { refused });
      return refused;
    }
  }, [edit, mark, read]);
  const wasCancelled = useCallback((id: string) => cancelled.current.has(id), []);

  const dismiss = useCallback((id: string) => change((previous) => {
    if (!previous.get(id)?.ended) return previous;
    cancelled.current.delete(id);
    const next = new Map(previous);
    next.delete(id);
    return next;
  }), [change]);

  const watch = useCallback((sessions: readonly WatchedSession[], push: Promise<SyncPushResponse>) => {
    const done = follow();
    void push.then(done, done);
    for (const { id, title } of sessions) {
      if (title) titles.current.set(id, title);
      cancelled.current.delete(id);
      dismiss(id);
      const answer = push.then((response) => response.sessions.find((session) => session.sessionId === id), () => undefined);
      answers.current.set(id, answer);
      unanswered.current.add(id);
      void answer.then(() => {
        unanswered.current.delete(id);
        // Nobody settles a publish that ended before the list showed it.
        if (!latest.current.has(id) && answers.current.get(id) === answer) answers.current.delete(id);
      });
    }
  }, [dismiss, follow]);

  const jobs = useMemo(() => [...tracked].map(([id, entry]): PublishJob => ({
    id,
    title: entry.title,
    href: entry.href,
    cancelling: entry.cancelled && !entry.ended,
    ...(entry.ended ?? runningView(entry.job)),
    ...(entry.refused && !entry.ended ? { line: `it was not cancelled. ${entry.refused}` } : {}),
  })), [tracked]);

  return useMemo(() => ({ jobs, running, cancel, wasCancelled, dismiss, watch, follow, onEndedElsewhere }), [jobs, running, cancel, wasCancelled, dismiss, watch, follow, onEndedElsewhere]);
}

/** Mounted once in the app shell, above every page. */
export function PublishJobsProvider({ children }: { children: ReactNode }) {
  return <PublishJobsContext.Provider value={usePublishJobsStore()}>{children}</PublishJobsContext.Provider>;
}
