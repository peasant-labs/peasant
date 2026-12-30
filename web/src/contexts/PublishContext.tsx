'use client';

import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import type { SyncPushRequest, SyncPushResponse } from '@peasant-labs/schema';
import type { RedactionCache, RedactionCacheUpdate } from '@/lib/share/redactionScan';
import { usePublishJobs, type WatchedSession } from '@/contexts/PublishJobsContext';
import { publishSessions } from '@/lib/share/publishing';

/**
 * The publish state that outlives a page: the redaction scan cache and the
 * publishes in flight.
 *
 * The scan cache is keyed by (level, session) and keeps successes, honest
 * failures, and scans still running. Living above the pages, it lets a reader
 * close the publish popup, leave the transcript, or walk the share wizard's
 * steps and come back without starting a second scan or turning a failed scan
 * into an all-clear.
 *
 * A publish is one request; it keeps running when its page unmounts. The
 * in-flight mark lives here so a transcript that is left and reopened while it
 * runs still says it is publishing and offers no second publish.
 *
 * The settled count tells a page or a list to read the publication state again.
 * It counts every publish the app follows, and only here: one of a session's own
 * page (`publish`), one sent by another page of this tab (`follow`), and one that
 * another tab sent.
 */
export interface PublishState {
  redactionCache: RedactionCache;
  updateRedactionCache: RedactionCacheUpdate;
  /** Sessions whose publish is running, with how many collectives it publishes to. */
  publishing: ReadonlyMap<string, number>;
  /** Sessions whose last publish was answered, while `publishing` can still run its follow-up. */
  answered: ReadonlySet<string>;
  /** How many publishes of each session have finished, success or not. */
  settled: ReadonlyMap<string, number>;
  /** Publish one session. The promise settles with the server's answer. A cancelled publish skips `afterPublish`. `title` is the stored one, for the list of running publishes. */
  publish: (sessionId: string, body: SyncPushRequest, collectives: number, afterPublish?: (response: SyncPushResponse) => Promise<void>, title?: string) => Promise<SyncPushResponse>;
  /** Follow a push another page sends: it is listed while it runs, and its sessions settle together when it is done. */
  follow: (sessions: readonly WatchedSession[], push: Promise<SyncPushResponse>) => void;
}

/**
 * How many publishes one page keeps open. Each holds a connection until its
 * answer, and a browser opens six to one server, so more would leave none for
 * the pages themselves.
 */
export const MAX_OPEN_PUBLISHES = 4;

/** The page already keeps as many publishes open as it can. Nothing was sent. */
export class TooManyPublishesError extends Error {
  constructor() {
    super(`${MAX_OPEN_PUBLISHES} are already publishing. try again when one is done`);
    this.name = 'TooManyPublishesError';
  }
}

const PublishContext = createContext<PublishState | null>(null);

/** What a consumer outside the provider is told, naming the missing provider and its fix. */
const MISSING_PUBLISH_PROVIDER =
  'usePublishState() was called with no PublishProvider above this component, so the app-level '
  + 'publish state — the redaction scan cache and the in-flight publish guard — is unavailable. '
  + 'The app shell mounts PublishProvider once in LayoutShell, above every page; a component '
  + 'outside it would fall back to page-local state that loses the cache and the guard on '
  + 'navigation. Mount <PublishProvider> around this component (production already does in '
  + 'LayoutShell; an isolated test or demo must mount it explicitly).';

function usePublishStateStore(): PublishState {
  const [redactionCache, setRedactionCache] = useState<RedactionCache>(() => new Map());
  const [publishing, setPublishing] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [settled, setSettled] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [answered, setAnswered] = useState<ReadonlySet<string>>(() => new Set());
  const running = useRef(new Map<string, Promise<SyncPushResponse>>());
  const { watch, wasCancelled, onEndedElsewhere } = usePublishJobs();

  /** One change for all of them, so one publish leads to one read. */
  const settle = useCallback((sessionIds: readonly string[]) => setSettled((prev) => {
    const next = new Map(prev);
    for (const id of sessionIds) next.set(id, (prev.get(id) ?? 0) + 1);
    return next;
  }), []);
  useEffect(() => onEndedElsewhere(settle), [onEndedElsewhere, settle]);
  const follow = useCallback((sessions: readonly WatchedSession[], push: Promise<SyncPushResponse>) => {
    watch(sessions, push);
    const done = () => settle(sessions.map(({ id }) => id));
    void push.then(done, done);
  }, [settle, watch]);

  const publish = useCallback((sessionId: string, body: SyncPushRequest, collectives: number, afterPublish?: (response: SyncPushResponse) => Promise<void>, title?: string) => {
    const existing = running.current.get(sessionId);
    if (existing) return existing;
    if (running.current.size >= MAX_OPEN_PUBLISHES) {
      return Promise.reject(new TooManyPublishesError());
    }
    setPublishing((prev) => new Map(prev).set(sessionId, collectives));
    setAnswered((prev) => { const next = new Set(prev); next.delete(sessionId); return next; });
    const push = publishSessions(body);
    watch([{ id: sessionId, title }], push);
    const run = push.then(async (response) => {
      setAnswered((prev) => new Set(prev).add(sessionId));
      if (!wasCancelled(sessionId)) await afterPublish?.(response);
      return response;
    }).finally(() => {
      running.current.delete(sessionId);
      setPublishing((prev) => {
        const next = new Map(prev);
        next.delete(sessionId);
        return next;
      });
      settle([sessionId]);
    });
    running.current.set(sessionId, run);
    return run;
  }, [settle, wasCancelled, watch]);

  return useMemo(
    () => ({ redactionCache, updateRedactionCache: setRedactionCache, publishing, answered, settled, publish, follow }),
    [redactionCache, publishing, answered, settled, publish, follow],
  );
}

/** Mounted once in the app shell, above every page. */
export function PublishProvider({ children }: { children: ReactNode }) {
  const state = usePublishStateStore();
  return <PublishContext.Provider value={state}>{children}</PublishContext.Provider>;
}

/**
 * The app-level publish state. It fails loudly outside `PublishProvider`: a
 * silent page-local fallback would lose the shared scan cache and the in-flight
 * publish guard without anyone noticing.
 */
export function usePublishState(): PublishState {
  const state = useContext(PublishContext);
  if (state === null) throw new Error(MISSING_PUBLISH_PROVIDER);
  return state;
}
