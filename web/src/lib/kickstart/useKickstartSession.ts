'use client';

/**
 * The live kickstart session of one scope, for any page that edits it.
 *
 * The wizard (`scope: full`) and the standalone selection page (`scope:
 * selection`) mount the same hook. It holds nothing the server owns: the
 * session snapshot, the scan, the forest and the import state are what the
 * server last said, and every answer is sent as a PATCH whose result and
 * pushed echo replace the snapshot.
 *
 * How it stays in step with other tabs, with no poll loop and no reload:
 *
 *   - mount opens (or joins) the scope's session, subscribes to the shared
 *     `kickstart` topic, and loads the forest;
 *   - every pushed event for this session replaces the matching part of the
 *     state; one for another session is ignored;
 *   - the forest is read again only when a scan finishes;
 *   - a write carries the revision this tab last rendered. The server applies
 *     it even when it is stale and names the fields it replaced, which the
 *     hook keeps as `overwritten` until the page dismisses them;
 *   - the socket coming back after a drop re-reads the snapshot once, or, once
 *     the session is saved, asks once how the import stands when the panel shows
 *     it running;
 *   - the import's progress is pushed, for every import that starts while the
 *     saved session is kept, whoever starts it. After "import now" is accepted
 *     the status route is read once, to show an end that was already pushed;
 *   - a closed event with reason `committed` ends editing and carries the finish
 *     body;
 *   - a session the server no longer has (Peasant restarted, or the page was not
 *     connected for a long time) is replaced by a new one, with the answers that
 *     were not saved put into it. The page shows what it showed until that is
 *     done. Only when the new session does not take them does the page end with
 *     `expired`, and {@link KickstartSessionApi.reopen} is the way forward.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { LocalKickstartErrorCode } from '@peasant-labs/schema';
import { useKickstartTopic } from '@/contexts/WebSocketContext';
import {
  commitKickstartSession,
  fetchKickstartSession,
  fetchKickstartTree,
  KickstartCommitRefused,
  KickstartRequestError,
  openKickstartSession,
  patchKickstartSession,
  fetchSyncIngestStatus,
  scanKickstartSession,
  startKickstartImport,
  type KickstartAnswers,
} from './client';
import {
  acceptKickstartEvent,
  type KickstartClosedEvent,
  type KickstartCommitted,
  type KickstartConflict,
  type KickstartEvent,
  type KickstartIngest,
  type KickstartIngestEvent,
  type KickstartOverwrite,
  type KickstartScan,
  type KickstartScanEvent,
  type KickstartSession,
  type KickstartSnapshotEvent,
  type KickstartTree,
  type LocalSettingValue,
  type SyncIngestStatus,
  ingestEndOf,
} from './model';
import { answeredFields, forgetAnswered, noteAnswered } from './answered';
import { treeField } from './view';
import {
  KickstartCloseReason,
  KickstartFieldKind,
  KickstartIngestState,
  KickstartScanState,
  type KickstartConnectAnswer,
  KickstartResolution,
  type KickstartScope,
} from './values';

/** How a session ended. A commit carries the finish body; an expiry carries none. */
export interface KickstartEnding {
  readonly reason: KickstartCloseReason;
  readonly committed: KickstartCommitted | null;
}

export interface KickstartSessionApi {
  /** The latest snapshot, or null until the session opens. */
  readonly session: KickstartSession | null;
  /** True from mount until the first snapshot or the first failure. */
  readonly opening: boolean;
  /** Why the session could not open. */
  readonly openError: Error | null;
  /** The discovery job as last pushed. */
  readonly scan: KickstartScan | null;
  /** The import as last pushed, or as the commit reported it. */
  readonly ingest: KickstartIngest | null;
  /** The forest, or null before the first read. */
  readonly tree: KickstartTree | null;
  readonly treeLoading: boolean;
  readonly treeError: Error | null;
  /** Set once the session closed; editing is over. */
  readonly ending: KickstartEnding | null;
  /** Fields a stale write of this tab replaced in another tab, until dismissed. */
  readonly overwritten: readonly KickstartOverwrite[];
  /** The rows of the last refused commit, until the next commit or answer. */
  readonly refusal: readonly KickstartConflict[];
  readonly committing: boolean;
  readonly commitError: Error | null;
  /** Why "import now" did not start an import, until the next try. */
  readonly importError: Error | null;
  /** Why the last answer was refused, until the next answer. */
  readonly answerError: Error | null;
  /** Answers sent and not yet settled. */
  readonly pending: number;

  /**
   * Each write resolves true once the server applied it and false when it was
   * refused or could not be sent (see `answerError`), so a caller moves on only
   * after a recorded answer.
   */
  answer(key: string, value: LocalSettingValue): Promise<boolean>;
  selectIds(ids: readonly string[]): Promise<boolean>;
  resolve(field: string, resolution: KickstartResolution): Promise<boolean>;
  answerConnect(answer: KickstartConnectAnswer): Promise<boolean>;
  commit(): Promise<void>;
  rescan(): Promise<void>;
  reloadTree(): Promise<void>;
  importNow(): Promise<void>;
  /**
   * Take what the status route says about the import: one that runs is joined, and
   * the end of the one on screen is shown. Anything else is about another import.
   */
  followImport(status: SyncIngestStatus): void;
  reopen(): Promise<void>;
  dismissOverwritten(): void;
}

const RUNNING: KickstartIngest = { state: KickstartIngestState.Running, note: null, error: null, new: 0, updated: 0 };

/**
 * After this long without an answer a person was away. The server drops a session
 * nobody has open after the same time.
 */
const AWAY_MS = 30 * 60 * 1000;

function asError(failure: unknown): Error {
  return failure instanceof Error ? failure : new Error(String(failure));
}

/**
 * Whether a refusal says the server no longer has this session: nobody had it
 * open for a while, it was saved elsewhere, or the server restarted. The server names it with its
 * own code; a 404 for another reason (a forest row that is gone) does not end
 * the session.
 */
function sessionIsGone(failure: unknown): boolean {
  return failure instanceof KickstartRequestError && failure.code === LocalKickstartErrorCode.SessionNotFound;
}

/**
 * The tree field's answer as text, to tell when it changed between snapshots.
 * Node states are computed by the server and only the tree route carries them,
 * so the forest is read again when the answer moves.
 */
function selectionOf(view: KickstartSession): string | null {
  for (const stop of view.stops) {
    const field = treeField(stop);
    if (field !== undefined) return JSON.stringify(field.value);
  }
  return null;
}

/** Every field's value, by key. */
function valuesOf(view: KickstartSession): ReadonlyMap<string, string> {
  return new Map(view.stops.flatMap((stop) => stop.fields.map((field) => [field.key, JSON.stringify(field.value)] as const)));
}

function sameValues(a: KickstartSession, b: KickstartSession): boolean {
  const mine = valuesOf(a);
  const theirs = valuesOf(b);
  return mine.size === theirs.size && [...mine].every(([key, value]) => theirs.get(key) === value);
}

/** An answer without the revision it is sent at. */
type Unsent = Omit<KickstartAnswers, 'revision'>;

/** An answer of a lost session, with the saved value it was given over. */
interface Given {
  readonly mine: LocalSettingValue;
  readonly before: string | undefined;
}

/** A session the server no longer has, as the page last showed it. */
interface LostSession {
  readonly view: KickstartSession;
  /** Its list of sessions, by id, or null when there was none to tick. */
  readonly listed: ReadonlyMap<string, string> | null;
  readonly away: boolean;
  /** Every answer that is not saved, by field. */
  readonly given: Map<string, Given>;
  connectAnswer: KickstartConnectAnswer | undefined;
  /** Whether a new session refused the answers once. */
  refused: boolean;
}

/** An answer whose saved value changed while its session was gone: the person settles it. */
interface Unsettled extends Given {
  readonly row: KickstartConflict;
}

/** The fields of an answer and their values, the ticks included. */
function valuesIn(unsent: Unsent, view: KickstartSession): [string, LocalSettingValue][] {
  const tree = unsent.selectedIds === undefined ? undefined : view.stops.map(treeField).find((field) => field !== undefined);
  return [
    ...Object.entries(unsent.values ?? {}),
    ...(tree === undefined ? [] : [[tree.key, [...unsent.selectedIds!]] as [string, LocalSettingValue]]),
  ];
}

/** What of a lost session still has to go into the one that replaces it. */
interface Restoring {
  /** The answers whose saved value is what it was, or null when there are none. */
  readonly unsent: Unsent | null;
  /** The answers whose saved value is another one now. */
  readonly changed: ReadonlyMap<string, Unsettled>;
}

/**
 * Compare the answers of a lost session with the one that replaces it. One that is
 * there already needs nothing. Sessions that were not listed when the person ticked
 * say nothing about a change of the saved choice.
 */
function restoringOf(lost: LostSession, now: KickstartSession): Restoring {
  const values: Record<string, LocalSettingValue> = {};
  const changed = new Map<string, Unsettled>();
  let selectedIds: readonly string[] | undefined;
  for (const stop of now.stops) {
    const tree = treeField(stop);
    for (const field of stop.fields) {
      const given = lost.given.get(field.key);
      if (given === undefined) continue;
      const isTree = field === tree;
      const ticked = (value: unknown): string[] | null =>
        isTree && Array.isArray(value) ? value.map(String).filter((id) => lost.listed?.has(id) ?? true).sort() : null;
      const text = (value: unknown) => JSON.stringify(ticked(value) ?? value);
      const theirs = text(field.value);
      if (theirs === text(given.mine)) continue;
      const before = given.before === undefined ? undefined : text(JSON.parse(given.before));
      // An action is not a saved setting, so nobody can have changed it.
      if (before !== theirs && field.kind !== KickstartFieldKind.Action) {
        const shown = (value: LocalSettingValue) => ticked(value)?.map((id) => lost.listed?.get(id) ?? id) ?? value;
        changed.set(field.key, { ...given, row: { field: field.key, stop: stop.key, label: field.label, mine: shown(given.mine), theirs: shown(field.value) } });
      } else if (isTree) {
        selectedIds = Array.isArray(given.mine) ? given.mine.map(String) : undefined;
      } else {
        values[field.key] = given.mine;
      }
    }
  }
  const unsent: Unsent = {
    ...(Object.keys(values).length > 0 && { values }),
    ...(selectedIds !== undefined && { selectedIds }),
    ...(lost.connectAnswer !== undefined && { connectAnswer: lost.connectAnswer }),
  };
  return { unsent: Object.keys(unsent).length > 0 ? unsent : null, changed };
}

const NOTHING_UNSETTLED: ReadonlyMap<string, Unsettled> = new Map();

export function useKickstartSession(scope: KickstartScope): KickstartSessionApi {
  const [session, setSession] = useState<KickstartSession | null>(null);
  const [opening, setOpening] = useState(true);
  const [openError, setOpenError] = useState<Error | null>(null);
  const [scan, setScan] = useState<KickstartScan | null>(null);
  const [ingest, setIngest] = useState<KickstartIngest | null>(null);
  const [tree, setTree] = useState<KickstartTree | null>(null);
  const [treeLoading, setTreeLoading] = useState(false);
  const [treeError, setTreeError] = useState<Error | null>(null);
  const [ending, setEnding] = useState<KickstartEnding | null>(null);
  const [overwritten, setOverwritten] = useState<readonly KickstartOverwrite[]>([]);
  const [refusal, setRefusal] = useState<readonly KickstartConflict[]>([]);
  const [committing, setCommitting] = useState(false);
  const [commitError, setCommitError] = useState<Error | null>(null);
  const [importError, setImportError] = useState<Error | null>(null);
  const [answerError, setAnswerError] = useState<Error | null>(null);
  const [unsettled, setUnsettled] = useState(NOTHING_UNSETTLED);
  const [pending, setPending] = useState(0);

  // What the next write must carry, and what events may be ignored, live in
  // refs: they change with every event and must never wait for a render.
  const sessionId = useRef<string | null>(null);
  const viewRevision = useRef(-1);
  const scanRevision = useRef(-1);
  const scanState = useRef<KickstartScan | null>(null);
  const selection = useRef<string | null>(null);
  const ingestSeen = useRef(false);
  // The import as the panel shows it, and how many ingest events the topic has
  // pushed: an end read from the status route is shown only if nothing was pushed
  // while it was being read, because a push is the newer word.
  const ingestShown = useRef<KickstartIngest | null>(null);
  const ingestPushes = useRef(0);
  const ended = useRef(false);
  const alive = useRef(true);
  const buffered = useRef<KickstartEvent[]>([]);
  const writes = useRef<Promise<unknown>>(Promise.resolve());
  const treeRead = useRef({ inFlight: false, queued: false });
  const generation = useRef(0);
  const socketDropped = useRef(false);
  const socketSeen = useRef(false);
  // While a lost session is being replaced, `held` keeps the page as it was: what
  // the new one says goes into the refs, and onto the screen once it is ready.
  const held = useRef(false);
  const latest = useRef<KickstartSession | null>(null);
  /** Ends the wait for the new session's scan: with nothing when it ended, or with why it never will. */
  const scanEnd = useRef<((failure: unknown) => void) | null>(null);
  /** The lost session, until its answers are in a new one. */
  const lost = useRef<LostSession | null>(null);
  const lastAnswer = useRef(Date.now());
  /** The sessions of the last list, by id, with their titles. */
  const listedSessions = useRef<ReadonlyMap<string, string>>(new Map());
  const unsettledNow = useRef(NOTHING_UNSETTLED);
  const recovery = useRef<(attempt: Unsent) => Promise<boolean>>(() => Promise.resolve(false));

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const takeUnsettled = useCallback((next: ReadonlyMap<string, Unsettled>): void => {
    unsettledNow.current = next;
    setUnsettled(next);
  }, []);

  const loadTree = useCallback(async (): Promise<void> => {
    const id = sessionId.current;
    // A session with no tree field has no forest to draw, so none is read.
    if (id === null || selection.current === null || held.current) return;
    if (treeRead.current.inFlight) {
      treeRead.current.queued = true;
      return;
    }
    treeRead.current.inFlight = true;
    const mine = generation.current;
    setTreeLoading(true);
    try {
      const next = await fetchKickstartTree(id);
      if (alive.current && mine === generation.current) {
        setTree(next);
        listedSessions.current = new Map(next.nodes.map((node) => [node.id, node.label]));
        setTreeError(null);
      }
    } catch (failure) {
      if (alive.current && mine === generation.current) setTreeError(asError(failure));
    } finally {
      treeRead.current.inFlight = false;
      if (alive.current && mine === generation.current) setTreeLoading(false);
      if (treeRead.current.queued) {
        treeRead.current.queued = false;
        if (alive.current && mine === generation.current) void loadTree();
      }
    }
  }, []);

  /**
   * Take a scan state. Returns true when it reads the forest again: the forest
   * is not in any event, so it is read when a scan this page saw running ends.
   * The first scan state seen is not that: the open reads the forest itself.
   */
  const takeScan = useCallback((next: KickstartScan, revision: number): boolean => {
    if (revision < scanRevision.current) return false;
    const previous = scanState.current;
    scanRevision.current = revision;
    scanState.current = next;
    if (next.state !== KickstartScanState.Running) scanEnd.current?.(null);
    if (!held.current) setScan(next);
    const ended = previous !== null && previous.state !== KickstartScanState.Done && next.state === KickstartScanState.Done;
    if (ended) void loadTree();
    return ended;
  }, [loadTree]);

  const takeSession = useCallback((view: KickstartSession): boolean => {
    if (view.id !== sessionId.current || view.revision < viewRevision.current) return false;
    viewRevision.current = view.revision;
    latest.current = view;
    if (!held.current) setSession(view);
    const answer = selectionOf(view);
    const moved = selection.current !== null && answer !== selection.current;
    selection.current = answer;
    const reloaded = takeScan(view.scan, view.revision);
    if (moved && !reloaded) void loadTree();
    return reloaded || moved;
  }, [loadTree, takeScan]);

  const takeIngest = useCallback((next: KickstartIngest, pushed = false): void => {
    ingestSeen.current = true;
    ingestShown.current = next;
    if (pushed) ingestPushes.current += 1;
    setIngest(next);
  }, []);

  const followImport = useCallback((status: SyncIngestStatus): void => {
    const end = ingestEndOf(status);
    if (end === null) {
      if (ingestShown.current === null) takeIngest(RUNNING);
    } else if (ingestShown.current?.state === KickstartIngestState.Running) {
      takeIngest(end);
    }
  }, [takeIngest]);

  const finish = useCallback((reason: KickstartCloseReason, committed: KickstartCommitted | null): void => {
    ended.current = true;
    if (reason === KickstartCloseReason.Committed) forgetAnswered(scope);
    setEnding((current) => current ?? { reason, committed });
    if (committed !== null && !ingestSeen.current) takeIngest(committed.ingest);
  }, [scope, takeIngest]);

  /** The session is gone. Replace it behind the writes that are under way. */
  const replaceLost = useCallback((failure: unknown): void => {
    if (scanEnd.current !== null) {
      // The one that was to replace it is gone too: give up instead of trying on.
      scanEnd.current(failure);
      return;
    }
    const gone = sessionId.current;
    writes.current = writes.current.then(async () => {
      if (sessionId.current === gone && !ended.current) await recovery.current({});
    });
  }, []);

  const applyEvent = useCallback((event: KickstartEvent): void => {
    acceptKickstartEvent(event, {
      snapshot: (e: KickstartSnapshotEvent) => {
        if (e.sessionId === sessionId.current) takeSession(e.view);
      },
      scan: (e: KickstartScanEvent) => {
        if (e.sessionId === sessionId.current) takeScan(e.scan, e.revision);
      },
      ingest: (e: KickstartIngestEvent) => {
        if (e.sessionId === sessionId.current) takeIngest(e.ingest, true);
      },
      closed: (e: KickstartClosedEvent) => {
        if (e.sessionId !== sessionId.current) return;
        if (e.view !== null) takeSession(e.view);
        if (e.reason === KickstartCloseReason.Expired) replaceLost(new Error(e.reason.label));
        else finish(e.reason, e.committed);
      },
    });
  }, [finish, replaceLost, takeIngest, takeScan, takeSession]);

  const onEvent = useCallback((event: KickstartEvent): void => {
    // Events can land between the POST being sent and its answer being read.
    // Keep them, then replay those for the session that opened.
    if (sessionId.current === null) {
      buffered.current.push(event);
      return;
    }
    applyEvent(event);
  }, [applyEvent]);

  const { connected } = useKickstartTopic(onEvent);

  /** Forget the session in the refs, and return the generation the next one is read in. */
  const startOver = useCallback((): number => {
    generation.current += 1;
    // A wait of the generation before ends here, so nothing queued behind it is stuck.
    scanEnd.current?.(null);
    scanEnd.current = null;
    sessionId.current = null;
    viewRevision.current = -1;
    scanRevision.current = -1;
    scanState.current = null;
    selection.current = null;
    ingestSeen.current = false;
    ingestShown.current = null;
    ingestPushes.current = 0;
    ended.current = false;
    buffered.current = [];
    return generation.current;
  }, []);

  const join = useCallback((view: KickstartSession): void => {
    sessionId.current = view.id;
    lastAnswer.current = Date.now();
    takeSession(view);
    for (const event of buffered.current) applyEvent(event);
    buffered.current = [];
  }, [applyEvent, takeSession]);

  const open = useCallback(async (): Promise<void> => {
    const mine = startOver();
    held.current = false;
    lost.current = null;
    takeUnsettled(NOTHING_UNSETTLED);
    setOpening(true);
    setOpenError(null);
    setEnding(null);
    setOverwritten([]);
    setRefusal([]);
    setCommitError(null);
    setImportError(null);
    setAnswerError(null);
    setIngest(null);
    setTree(null);
    setTreeError(null);
    try {
      const view = await openKickstartSession(scope);
      if (!alive.current || mine !== generation.current) return;
      join(view);
      setOpening(false);
      void loadTree();
    } catch (failure) {
      if (!alive.current || mine !== generation.current) return;
      setOpenError(asError(failure));
      setOpening(false);
    }
  }, [join, loadTree, scope, startOver, takeUnsettled]);

  /**
   * Replace a session the server no longer has. The page keeps its step and what it
   * shows; `attempt` is the answer that found the session gone. Resolves true when
   * every answer is in the new session. It tries once. When that fails the answers
   * are kept, and the page offers another try, which is `reopen`.
   */
  const recover = useCallback(async (attempt: Unsent): Promise<boolean> => {
    if (latest.current === null) return false;
    if (lost.current === null) {
      const view = latest.current;
      const before = answeredFields(scope, view.id);
      const given = new Map<string, Given>(
        view.stops.flatMap((stop) => stop.fields).filter((field) => before.has(field.key)).map((field) => [field.key, { mine: field.value, before: before.get(field.key) }]),
      );
      for (const [key, { mine, before: was }] of unsettledNow.current) given.set(key, { mine, before: was });
      lost.current = {
        view,
        listed: selection.current !== null && scanState.current?.state === KickstartScanState.Done ? listedSessions.current : null,
        away: Date.now() - lastAnswer.current >= AWAY_MS,
        given,
        connectAnswer: undefined,
        refused: false,
      };
    }
    const old = lost.current;
    const shown = valuesOf(old.view);
    for (const [key, mine] of valuesIn(attempt, old.view)) old.given.set(key, { mine, before: old.given.get(key)?.before ?? shown.get(key) });
    old.connectAnswer = attempt.connectAnswer ?? old.connectAnswer;
    const mine = startOver();
    held.current = true;
    setEnding(null);
    setPending((count) => count + 1);
    const current = () => alive.current && mine === generation.current;
    let sent = false;
    try {
      const view = await openKickstartSession(scope);
      if (!current()) return false;
      join(view);
      if (old.listed !== null) {
        // Ticks need the list of sessions, which the new session scans for first.
        if (scanState.current?.state === KickstartScanState.Running) {
          const failure = await new Promise<unknown>((resolve) => { scanEnd.current = resolve; });
          if (!current()) return false;
          scanEnd.current = null;
          if (failure !== null) throw asError(failure);
          // The end of a scan does not say which sessions the saved choice ticks.
          const scanned = await fetchKickstartSession(view.id);
          if (!current()) return false;
          takeSession(scanned);
        }
        if (scanState.current?.state === KickstartScanState.Error) throw new Error(scanState.current.error ?? scanState.current.state.label);
      }
      const now = latest.current ?? view;
      const before = valuesOf(now);
      const { unsent, changed } = restoringOf(old, now);
      if (unsent !== null) {
        sent = true;
        const result = await patchKickstartSession(view.id, { ...unsent, revision: viewRevision.current });
        if (!current()) return false;
        if (result.view !== null) takeSession(result.view);
      }
      const given = [...old.given].filter(([key]) => before.has(key));
      if (given.length > 0) noteAnswered(scope, view.id, new Map(given.map(([key, { before: was }]) => [key, (changed.has(key) ? was : undefined) ?? before.get(key)!])));
      takeUnsettled(changed);
      setAnswerError(null);
      lost.current = null;
      return changed.size === 0;
    } catch (failure) {
      if (!current()) return false;
      const refused = sent && failure instanceof KickstartRequestError && failure.status === 400;
      if (refused && old.refused) {
        // It will not take them, however often it is asked. Go on without them.
        lost.current = null;
        setAnswerError(asError(failure));
      } else {
        old.refused ||= refused;
        if (sent && old.away) finish(KickstartCloseReason.Expired, null);
        else setOpenError(asError(failure));
      }
      return false;
    } finally {
      if (alive.current) setPending((count) => count - 1);
      if (current()) {
        held.current = false;
        setOverwritten([]);
        setRefusal([]);
        if (latest.current !== null) setSession(latest.current);
        if (scanState.current !== null) setScan(scanState.current);
        void loadTree();
      }
    }
  }, [finish, join, loadTree, scope, startOver, takeSession, takeUnsettled]);
  useEffect(() => {
    recovery.current = recover;
  }, [recover]);

  const reopen = useCallback(async (): Promise<void> => {
    if (lost.current === null) return open();
    // The answers are not in a new session yet. Try that again.
    setOpenError(null);
    await recover({});
  }, [open, recover]);

  useEffect(() => {
    void open();
    return () => {
      generation.current += 1;
    };
  }, [open]);

  /**
   * Ask once how the import stands, and show its end if it already ended. This
   * is the fallback for a push the page may have missed (the socket was down, or
   * the import ended before the page was told it started), never a poll: a run
   * that is still going is left to the topic, and a push that arrives while the
   * answer is on its way is the newer word.
   */
  const readIngestEnd = useCallback(async (): Promise<void> => {
    const mine = generation.current;
    const pushes = ingestPushes.current;
    try {
      const end = ingestEndOf(await fetchSyncIngestStatus());
      if (!alive.current || mine !== generation.current || pushes !== ingestPushes.current) return;
      if (end !== null) takeIngest(end);
    } catch (failure) {
      if (!alive.current || mine !== generation.current) return;
      setImportError(new Error(
        `the import is running, but peasant did not say how it ended: ${asError(failure).message} ` +
        'it keeps running; reload this page to see how it ended.',
      ));
    }
  }, [takeIngest]);

  // The socket coming back after a drop: events were missed, so read once. A
  // saved session has no snapshot to read; what it can have missed is the end of
  // the import it shows running.
  useEffect(() => {
    if (!connected) {
      if (socketSeen.current) socketDropped.current = true;
      return;
    }
    socketSeen.current = true;
    if (!socketDropped.current) return;
    socketDropped.current = false;
    if (ended.current) {
      if (ingestShown.current?.state === KickstartIngestState.Running) void readIngestEnd();
      return;
    }
    const id = sessionId.current;
    if (id === null) return;
    const mine = generation.current;
    fetchKickstartSession(id)
      .then((view) => {
        if (!alive.current || mine !== generation.current) return;
        const reloaded = takeSession(view);
        if (!reloaded && view.scan.state === KickstartScanState.Done) void loadTree();
      })
      .catch((failure: unknown) => {
        if (!alive.current || mine !== generation.current) return;
        // The server forgot the session while this tab was away.
        if (sessionIsGone(failure)) replaceLost(failure);
        else setAnswerError(asError(failure));
      });
  }, [connected, loadTree, readIngestEnd, replaceLost, takeSession]);

  /** Queue one write behind the ones before it, so each carries the revision its predecessor left. */
  const write = useCallback((unsent: Unsent): Promise<boolean> => {
    const run = writes.current.then(async (): Promise<boolean> => {
      const id = sessionId.current;
      if (id === null || ended.current) return false;
      const mine = generation.current;
      const before = latest.current;
      setPending((count) => count + 1);
      try {
        const result = await patchKickstartSession(id, { revision: viewRevision.current, ...unsent });
        if (!alive.current || mine !== generation.current) return false;
        lastAnswer.current = Date.now();
        setAnswerError(null);
        setRefusal([]);
        if (result.stale && result.overwritten.length > 0) {
          setOverwritten((current) => [...current, ...result.overwritten]);
        }
        if (result.view !== null) takeSession(result.view);
        if (before !== null) {
          const was = valuesOf(before);
          const answered = valuesIn(unsent, before).map(([key]) => key).filter((key) => was.has(key));
          noteAnswered(scope, id, new Map(answered.map((key) => [key, unsettledNow.current.get(key)?.before ?? was.get(key)!])));
          if (answered.some((key) => unsettledNow.current.has(key))) {
            takeUnsettled(new Map([...unsettledNow.current].filter(([key]) => !answered.includes(key))));
          }
        }
        return true;
      } catch (failure) {
        if (alive.current && mine === generation.current) {
          if (sessionIsGone(failure)) return await recovery.current(unsent);
          setAnswerError(asError(failure));
        }
        return false;
      } finally {
        if (alive.current) setPending((count) => count - 1);
      }
    });
    writes.current = run.then(() => undefined);
    return run;
  }, [scope, takeSession, takeUnsettled]);

  const answer = useCallback(
    (key: string, value: LocalSettingValue) => write({ values: { [key]: value } }),
    [write],
  );
  const selectIds = useCallback(
    (ids: readonly string[]) => write({ selectedIds: ids }),
    [write],
  );
  const resolve = useCallback(
    async (field: string, resolution: KickstartResolution) => {
      const open = unsettledNow.current.get(field);
      if (open === undefined) return write({ resolutions: { [field]: resolution } });
      // The server does not know this row: its session opened after the change.
      const { mine } = open;
      const isTree = latest.current?.stops.some((stop) => treeField(stop)?.key === field) ?? false;
      if (resolution === KickstartResolution.Mine) return write(isTree && Array.isArray(mine) ? { selectedIds: mine.map(String) } : { values: { [field]: mine } });
      takeUnsettled(new Map([...unsettledNow.current].filter(([key]) => key !== field)));
      setRefusal([]);
      return true;
    },
    [takeUnsettled, write],
  );
  const answerConnect = useCallback(
    (connectAnswer: KickstartConnectAnswer) => write({ connectAnswer }),
    [write],
  );

  const commit = useCallback(async (): Promise<void> => {
    await writes.current;
    const id = sessionId.current;
    if (id === null || ended.current) return;
    setCommitError(null);
    setRefusal([...unsettledNow.current.values()].map(({ row }) => row));
    if (unsettledNow.current.size > 0) return;
    setCommitting(true);
    /** Save one session. Returns the refusal when the server no longer has it. */
    const save = async (target: string): Promise<Error | null> => {
      const mine = generation.current;
      try {
        const committed = await commitKickstartSession(target);
        if (alive.current && mine === generation.current) finish(KickstartCloseReason.Committed, committed);
      } catch (failure) {
        if (!alive.current || mine !== generation.current) return null;
        if (sessionIsGone(failure)) return asError(failure);
        if (failure instanceof KickstartCommitRefused) setRefusal(failure.conflicts);
        else setCommitError(asError(failure));
      }
      return null;
    };
    try {
      if ((await save(id)) === null) return;
      const shown = latest.current;
      const recovered = recovery.current({});
      writes.current = recovered.then(() => undefined);
      if (!(await recovered)) return;
      // The person pressed save on what the page showed. The new session is saved
      // only when it says the same; otherwise they see it first.
      const now = latest.current;
      if (shown === null || now === null || !sameValues(shown, now)) return;
      const failure = await save(now.id);
      if (failure !== null) setOpenError(failure);
    } finally {
      if (alive.current) setCommitting(false);
    }
  }, [finish]);

  const rescan = useCallback(async (): Promise<void> => {
    const id = sessionId.current;
    if (id === null || ended.current) return;
    const mine = generation.current;
    try {
      const accepted = await scanKickstartSession(id);
      if (alive.current && mine === generation.current) takeScan(accepted, Math.max(scanRevision.current, viewRevision.current));
    } catch (failure) {
      if (alive.current && mine === generation.current) {
        if (sessionIsGone(failure)) replaceLost(failure);
        else setAnswerError(asError(failure));
      }
    }
  }, [replaceLost, takeScan]);

  const importNow = useCallback(async (): Promise<void> => {
    setImportError(null);
    let started: boolean;
    try {
      ({ started } = await startKickstartImport());
    } catch (failure) {
      if (alive.current) setImportError(asError(failure));
      return;
    }
    if (!alive.current) return;
    if (!started) {
      // An import is running that this setup did not start. If it began after
      // the save, the topic pushes its end here; if it began before, it says
      // nothing about this setup, and a new one is the way to import it.
      takeIngest({
        state: KickstartIngestState.Busy,
        note: 'an import is already running; its selection may predate this save. choose import now again when it ends.',
        error: null,
        new: 0,
        updated: 0,
      });
      return;
    }
    // Started now. The topic pushes its end; one read of the status shows an end
    // that was pushed before the page could be told it began.
    takeIngest(RUNNING);
    await readIngestEnd();
  }, [readIngestEnd, takeIngest]);

  const shownSession = useMemo(
    () => (session === null || unsettled.size === 0 ? session : { ...session, conflicts: [...[...unsettled.values()].map(({ row }) => row), ...session.conflicts] }),
    [session, unsettled],
  );

  const dismissOverwritten = useCallback(() => setOverwritten([]), []);

  return {
    session: shownSession,
    opening,
    openError,
    scan,
    ingest,
    tree,
    treeLoading,
    treeError,
    ending,
    overwritten,
    refusal,
    committing,
    commitError,
    importError,
    answerError,
    pending,
    answer,
    selectIds,
    resolve,
    answerConnect,
    commit,
    rescan,
    reloadTree: loadTree,
    importNow,
    followImport,
    reopen,
    dismissOverwritten,
  };
}
