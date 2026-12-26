'use client';

import { useCallback, useEffect, useMemo, useRef } from 'react';
import type { MockRedaction } from '@/lib/session-detail/mock-redactions';
import { fetchRedactionScan, validateRedactionPreview, type RedactionLevel } from '@/lib/share/redactions';
import { otherScanFailure, scanFailureOf, type ScanFailure } from '@/lib/share/scanFailure';
import { countUnreadParts, UnreadPartsCounting, type UnreadParts } from '@/lib/share/unreadParts';
import type { Redaction } from '@/types/messages';

// ---------------------------------------------------------------------------
// The local redaction scan behind every publish surface: a real `redact.Detect`
// per session (GET /sync/redactions), or the deterministic mock when the page
// runs in mock mode.
//
// Results are cached by (level, session). A success and an honest failure are
// both kept, so leaving and returning — to a wizard step, or to a transcript
// and its publish popup — neither repeats the work nor turns a failed scan into
// an all-clear. An entry that is still scanning is kept too, so returning
// during a scan waits for it instead of starting a second one. Only an explicit
// re-scan replaces a kept entry.
// ---------------------------------------------------------------------------

// The engine's rule-activation order, used to decide which mock rules a level
// would fire. It is NOT a menu: SELECTABLE_REDACTION_LEVELS is.
const REDACTION_LEVEL_ORDER = {
  minimal: 0,
  standard: 1,
  maximum: 2,
} as const satisfies Record<RedactionLevel, number>;

/** Apply the fixture's rule-level minimum (the real endpoint filters server-side). */
function filterMockByLevel(items: MockRedaction[], level: RedactionLevel): Redaction[] {
  // Validate the producer before filtering: an invalid inactive mock rule is
  // not a clean empty result, just as an invalid empty wire group is not.
  validateRedactionPreview({ redactions: items, matchCount: items.length });
  if (items.some((item) => !Object.hasOwn(REDACTION_LEVEL_ORDER, item.minimumLevel))) {
    throw new Error('redaction mock has an unknown rule minimum while preparing the local scan; sharing remains blocked. Correct the mock producer and re-scan.');
  }
  return items.filter(
    (item) => REDACTION_LEVEL_ORDER[item.minimumLevel] <= REDACTION_LEVEL_ORDER[level],
  );
}

/** Cache key: a session's scan result is unique per (level, session). */
export function redactionCacheKey(level: RedactionLevel, sessionId: string): string {
  return `${level}:${sessionId}`;
}

/**
 * One cached scan. `version` names the content the scan read, when the caller
 * knows it (the transcript page passes its turn count; the wizard passes none).
 * A successful scan stands only for the same version: a scan of an older count,
 * or one made by a caller that named no version, is re-run on the next
 * automatic scan, so a preview never stands for turns it did not read. A
 * failure is kept whatever the version, so only an explicit re-scan retries it.
 */
export type RedactionCacheEntry =
  /** `startedAt` lets a popup that is closed and reopened say the whole time the scan has run. */
  | { status: 'scanning'; startedAt: number; version?: string }
  /** `unreadParts` is absent only when nothing counted them: example sessions, and entries a test seeds. */
  | { status: 'success'; redactions: Redaction[]; matchCount?: number; unreadParts?: UnreadParts; version?: string }
  | { status: 'failure'; failure: ScanFailure; version?: string };

export type RedactionCache = Map<string, RedactionCacheEntry>;

export type RedactionCacheUpdate = (updater: (prev: RedactionCache) => RedactionCache) => void;

/** A session to scan, with the version of its content when the caller knows it. */
export interface RedactionScanTarget {
  id: string;
  version?: string;
}

/** What is known about the parts peasant can't read; undefined when nothing counts them. */
export function unreadPartsOf(entry: RedactionCacheEntry | undefined): UnreadParts | undefined {
  return entry && 'unreadParts' in entry ? entry.unreadParts : undefined;
}

/** Whether a cached entry still stands for the target's current content. */
function entryIsCurrent(entry: RedactionCacheEntry | undefined, target: RedactionScanTarget): boolean {
  if (!entry) return false;
  if (entry.status !== 'success') return true;
  return entry.version === target.version;
}

function validatedEntry(entry: RedactionCacheEntry): RedactionCacheEntry {
  if (entry.status !== 'success') return entry;
  try {
    validateRedactionPreview({ redactions: entry.redactions, matchCount: entry.matchCount ?? (Array.isArray(entry.redactions) ? entry.redactions.length : NaN) });
    return entry;
  } catch (error) {
    return { status: 'failure', version: entry.version, failure: otherScanFailure(error instanceof Error ? error.message : String(error)) };
  }
}

/** Whether every target has a finished, readable scan and count of its current content. Nothing is published without one. */
export function everyScanPassed(cache: RedactionCache, level: RedactionLevel, targets: readonly RedactionScanTarget[]): boolean {
  return targets.every((target) => {
    const entry = cache.get(redactionCacheKey(level, target.id));
    return reviewSettled(entry) && entryIsCurrent(entry, target);
  });
}

function scanPassed(entry: RedactionCacheEntry | undefined): boolean {
  return entry !== undefined && validatedEntry(entry).status === 'success';
}

/** Whether the review can say everything it has to: the scan passed, and the count arrived or failed. */
function reviewSettled(entry: RedactionCacheEntry | undefined): boolean {
  return scanPassed(entry) && unreadPartsOf(entry) !== UnreadPartsCounting;
}

export interface RedactionPipeline {
  phase: 'scanning' | 'ready';
  scanProgress: number;
  scannedCount: number;
  /** When the running scan started, by this browser's clock; null when none runs. */
  scanStartedAt: number | null;
  failureCount: number;
  /** Successful results for the current level, by session id. */
  sessionRedactions: Map<string, Redaction[]>;
  /** Different details hidden per session; an entry without a count has its whole list. */
  sessionMatchCounts: Map<string, number>;
  /** The parts peasant can't read, by session id: a count, still counting, or null when it failed. */
  sessionUnreadParts: Map<string, UnreadParts>;
  /** A count is still running. The review shows meanwhile, and nothing is published until it ends. */
  counting: boolean;
  /** The first failure, parsed, or null when no session failed. */
  scanError: ScanFailure | null;
  /** Scan the targets; `force` replaces kept entries (the explicit re-scan). */
  runScan: (force?: boolean) => void;
  /** Recheck at the action boundary, including a re-scan not yet rendered. */
  isReviewReady: () => boolean;
}

/** The page's own whole read of a session's current content, or null when it has none. */
export type HeldSession = (sessionId: string) => Promise<object | null> | null;

/**
 * Scan the targets at the level, reading and writing the given cache. The
 * pipeline scans automatically whatever the cache does not hold (or holds only
 * for older content), and never scans a target whose scan is in flight. What
 * peasant can't read is counted after each scan, so a long session's count does
 * not hold back its review.
 */
export function useRedactionPipeline(
  targets: RedactionScanTarget[],
  redactionLevel: RedactionLevel,
  useMock: boolean,
  storedCache: RedactionCache,
  onCacheChange: RedactionCacheUpdate,
  heldSession?: HeldSession,
): RedactionPipeline {
  const cache = useMemo(() => new Map([...storedCache].map(([key, entry]) => [key, validatedEntry(entry)])), [storedCache]);
  // Rejected cached success is failure in this render, never after an effect.
  // Persist the honest failure too, so a revisit cannot silently retry it.
  useEffect(() => {
    if (![...cache].some(([key, entry]) => entry !== storedCache.get(key))) return;
    onCacheChange((prev) => new Map([...prev].map(([key, entry]) => [key, validatedEntry(entry)])));
  }, [storedCache, cache, onCacheChange]);
  const allSettled =
    targets.length === 0 ||
    targets.every((target) => {
      const entry = cache.get(redactionCacheKey(redactionLevel, target.id));
      return entry != null && entry.status !== 'scanning' && entryIsCurrent(entry, target);
    });
  const scanStartedAt = targets.reduce<number | null>((earliest, target) => {
    const entry = cache.get(redactionCacheKey(redactionLevel, target.id));
    return entry?.status === 'scanning' ? Math.min(entry.startedAt, earliest ?? entry.startedAt) : earliest;
  }, null);
  const hasInFlight = scanStartedAt !== null;
  const scannedCount = targets.filter(
    (target) => cache.get(redactionCacheKey(redactionLevel, target.id))?.status === 'success',
  ).length;
  const failureCount = targets.filter(
    (target) => cache.get(redactionCacheKey(redactionLevel, target.id))?.status === 'failure',
  ).length;
  const scanProgress = targets.length === 0 ? 1 : scannedCount / targets.length;

  const sessionRedactions = useMemo(() => {
    const map = new Map<string, Redaction[]>();
    for (const target of targets) {
      const cached = cache.get(redactionCacheKey(redactionLevel, target.id));
      if (cached?.status === 'success' && entryIsCurrent(cached, target)) map.set(target.id, cached.redactions);
    }
    return map;
  }, [targets, redactionLevel, cache]);

  const sessionMatchCounts = useMemo(() => {
    const map = new Map<string, number>();
    for (const target of targets) {
      const cached = cache.get(redactionCacheKey(redactionLevel, target.id));
      if (cached?.status === 'success' && entryIsCurrent(cached, target)) map.set(target.id, cached.matchCount ?? cached.redactions.length);
    }
    return map;
  }, [targets, redactionLevel, cache]);

  const sessionUnreadParts = useMemo(() => {
    const map = new Map<string, UnreadParts>();
    for (const target of targets) {
      const cached = cache.get(redactionCacheKey(redactionLevel, target.id));
      const unreadParts = unreadPartsOf(cached);
      if (cached && unreadParts !== undefined && entryIsCurrent(cached, target)) map.set(target.id, unreadParts);
    }
    return map;
  }, [targets, redactionLevel, cache]);

  const counting = [...sessionUnreadParts.values()].includes(UnreadPartsCounting);

  const scanError = useMemo(() => {
    for (const target of targets) {
      const cached = cache.get(redactionCacheKey(redactionLevel, target.id));
      if (cached?.status === 'failure') return cached.failure;
    }
    return null;
  }, [targets, redactionLevel, cache]);

  // Latest values for use inside the async scan loop without re-creating it.
  const cacheRef = useRef(cache);
  cacheRef.current = cache;
  const heldSessionRef = useRef(heldSession);
  heldSessionRef.current = heldSession;
  // One count at a time: each one reads a whole session.
  const countsRef = useRef<Promise<void>>(Promise.resolve());
  const activeScanRef = useRef<string | null>(null);
  const mountedRef = useRef(false);
  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  const runScan = useCallback(
    (force = false) => {
      if (targets.length === 0) return;

      const contextKey = `${redactionLevel}:${targets.map((target) => `${target.id}@${target.version ?? ''}`).join(',')}`;
      if (activeScanRef.current === contextKey) return;
      activeScanRef.current = contextKey;

      const pending = targets.filter((target) => {
        if (force) return true;
        const entry = cacheRef.current.get(redactionCacheKey(redactionLevel, target.id));
        return !entry || (entry.status !== 'scanning' && !entryIsCurrent(entry, target));
      });
      if (pending.length === 0) {
        activeScanRef.current = null;
        return;
      }

      // A session counts as scanning only while its own request runs, so one
      // that never answers holds back nothing once it is no longer a target.
      (async () => {
        for (const target of pending) {
          if (!mountedRef.current || activeScanRef.current !== contextKey) return;
          const key = redactionCacheKey(redactionLevel, target.id);
          const scanning: RedactionCacheEntry = { status: 'scanning', startedAt: Date.now(), version: target.version };
          cacheRef.current = new Map(cacheRef.current).set(key, scanning);
          onCacheChange((prev) => new Map(prev).set(key, scanning));
          try {
            let result;
            if (useMock) {
              const redactions = filterMockByLevel(
                (await import('@/lib/share/mock-data')).fetchMockRedactionPreview(target.id).map((r) => ({ ...r, status: 'pending' as const })),
                redactionLevel,
              );
              result = { redactions, matchCount: redactions.length };
            } else {
              result = await fetchRedactionScan(target.id, redactionLevel);
            }
            validateRedactionPreview(result);
            const entry: RedactionCacheEntry = { status: 'success', ...result, version: target.version, ...(useMock ? {} : { unreadParts: UnreadPartsCounting }) };
            cacheRef.current = new Map(cacheRef.current).set(key, entry);
            onCacheChange((prev) =>
              new Map(prev).set(key, entry),
            );
            if (useMock) continue;
            // It ends even when this page closes, and a newer scan drops it.
            countsRef.current = countsRef.current.then(async () => {
              // A re-scan reads again: the page's own read may be older.
              const held = force ? null : heldSessionRef.current?.(target.id);
              const unreadParts = await countUnreadParts({ sessionId: target.id }, held);
              const settle = (current: RedactionCache) => (current.get(key) === entry ? new Map(current).set(key, { ...entry, unreadParts }) : current);
              cacheRef.current = settle(cacheRef.current);
              onCacheChange(settle);
            });
          } catch (e: unknown) {
            const entry: RedactionCacheEntry = { status: 'failure', failure: scanFailureOf(e), version: target.version };
            cacheRef.current = new Map(cacheRef.current).set(key, entry);
            onCacheChange((prev) =>
              new Map(prev).set(key, entry),
            );
          }
        }
        if (activeScanRef.current === contextKey) activeScanRef.current = null;
      })();
    },
    [targets, redactionLevel, useMock, onCacheChange],
  );

  // The review has no truthful idle state. Auto-scan what the cache does not
  // hold, then reuse the cache on revisit; this never shows a false empty result
  // while waiting for work that has not run.
  useEffect(() => {
    if (allSettled) return;
    if (hasInFlight) return;
    runScan(false);
  }, [allSettled, hasInFlight, runScan]);

  return {
    phase: allSettled ? 'ready' : 'scanning',
    scanProgress,
    scannedCount,
    scanStartedAt,
    failureCount,
    sessionRedactions,
    sessionMatchCounts,
    sessionUnreadParts,
    counting,
    scanError,
    runScan,
    isReviewReady: () => activeScanRef.current === null && targets.length > 0 && targets.every((target) => {
      const entry = cacheRef.current.get(redactionCacheKey(redactionLevel, target.id));
      return entryIsCurrent(entry, target) && reviewSettled(entry);
    }),
  };
}
