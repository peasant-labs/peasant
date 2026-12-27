'use client';
import { isSyncJobErrorCode, SyncJobErrorCode, SyncJobStep, LocalPublicationState as SchemaLocalPublicationState, SyncLoginStatus as SchemaSyncLoginStatus, SyncPushSessionStatus as SchemaSyncPushSessionStatus, SyncPushStep as SchemaSyncPushStep, SyncPushStepOutcome as SchemaSyncPushStepOutcome } from '@peasant-labs/schema';

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { MoreHorizontal, RotateCw } from 'lucide-react';
import { useRouter } from 'next/navigation';
import type { LocalPublication, LocalPublicationAudienceMember, LocalVillageCollective, SyncJob } from '@peasant-labs/schema';
import { Menu, PublishBar, PublishDialog, PublishJobState, type MenuItem, type PublishDialogState } from '@/lib/ft-ui';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { TooManyPublishesError, usePublishState } from '@/contexts/PublishContext';
import {
  fetchPublicationState,
  fetchVillageAuth,
  fetchVillageCollectives,
  isPublishingError,
  PublishingErrorCode,
  PublishingRequestError,
  startVillageSignIn,
} from '@/lib/share/publishing';
import { SIGN_IN_FAILURE_WORDS, watchVillageSignIn } from '@/lib/share/villageSignIn';
import { useRedactionPipeline, type HeldSession, type RedactionScanTarget } from '@/lib/share/redactionScan';
import { DEFAULT_REDACTION_LEVEL } from '@/lib/share/redactions';
import { guardReviewMatches } from '@/lib/share/reviewMatches';
import { REINDEX_DID_NOT_REPAIR, ReindexActionLabels, ReindexFailureCode, reindexFailureLine, reindexRetryable, ScanFailureCode } from '@/lib/share/scanFailure';
import { checkingStage, timeLeft, type CheckingStep } from '@/lib/share/checkingStage';
import { stepWithReason, unreadableNote } from '@/lib/share/publishFailure';
import { HiddenDetailUnit } from '@/lib/share/hiddenDetails';
import { scanNoteWithUnreadParts } from '@/lib/share/unreadParts';
import { reindexSession, SessionReindexError, unreadableAfterReindex, type UnreadableLine } from '@/lib/api/ingest';
import { fetchSettings } from '@/lib/api/settings';
import { settingsSectionHref } from '@/lib/settings/catalog';
import { usePublishJobs } from '@/contexts/PublishJobsContext';
import { publishSteps, sizeSoFar } from '@/lib/share/publishJobs';
import { AutomaticPublishingError, enableAutomaticPublishing } from './automaticPublishing';
import { privacyNoticeHref } from '@/lib/village/links';
import {
  accessSummary,
  addToDraft,
  barModel,
  changesSummary,
  collectiveChoices,
  collectiveNames,
  compareLoadedTurns,
  scanVersion,
  visibilityOf,
  currentReaderIds,
  initialDraft,
  oneLine,
  publishOutcome,
  pushRequest,
  removeFromDraft,
  reviewMatches,
  type AccessDraft,
  type PublishOutcome,
} from './publishModel';

/** The recovery when village no longer holds the transcript a receipt names. */
const TRANSCRIPT_MISSING = 'peasant online no longer holds this transcript: run peasant village push --force for this session';

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

type PublicationRead =
  | { status: 'loading' }
  | { status: 'ready'; publication: LocalPublication | null; audienceKnown: boolean }
  | { status: 'error'; message: string; transcriptMissing: boolean };

/** Whether this computer is signed in to village, as far as the popup knows. */
type SignIn = 'unknown' | 'signed-in' | 'signed-out' | 'waiting';

/** The sign-in step that failed, as the stopped line names it. */
const SignInStep = Object.freeze({
  Check: 'checking whether this computer is logged in',
  Start: 'starting the github login',
  Finish: 'finishing the github login',
} as const);
type SignInFailure = { step: (typeof SignInStep)[keyof typeof SignInStep]; message: string };

type CollectivesRead =
  | { status: 'idle' }
  | { status: 'loading' }
  | { status: 'ready'; collectives: LocalVillageCollective[] }
  | { status: 'error'; message: string };

/** A step before the push that stopped; retry runs it again. `detail` is the whole reason, for details only. */
type Blocked = { stoppedAt: string; detail?: string; retry?: () => void };
/** The one-session re-index that heals a stale local index. */
type Reindex = { status: 'idle' | 'running' } | { status: 'done'; notes: string[]; unreadable: UnreadableLine[] } | { status: 'failed'; code: ReindexFailureCode; message: string };
type AutomaticPreference = { status: 'loading' | 'ready' | 'error' };

const AUTOMATIC_SETTINGS = settingsSectionHref('automatic-publishing');

export interface TranscriptPublishOptions {
  sessionId: string;
  /** The session title, kept in its case. */
  title: string;
  /** The stored title, absent when the session has none and `title` stands in for it. */
  storedTitle?: string;
  /** Every turn the page received. Counted only when the directory is fully loaded. */
  turns: readonly { timestamp: string }[];
  /** Store revision, when provided. Otherwise the per-session turn count versions the scan. */
  revision: string;
  /** The detail's recorded count, never the number of turns loaded on this page. */
  turnCount?: number;
  /** How much of the directory this page holds. A short read cannot claim there are no new turns. */
  coverage: { loadedSegments: number; totalSegments: number };
  /** Whether the page has the session's detail yet; nothing is scanned before it. */
  loaded: boolean;
  /** The transcript's overflow actions, alongside publishing settings when available. */
  moreItems: MenuItem[];
  /** The route asked to open the popup on arrival (`?publish=open`). */
  openOnArrival: boolean;
  /** Called when the popup closes, so the route can drop its open request. */
  onArrivalHandled: () => void;
  /** The page's own whole read of the version it shows, so the popup need not read it again. */
  heldSession?: HeldSession;
  /** Called when a re-index from the popup finished, so the page reads the session again. */
  onReindexed?: () => void;
}

export interface TranscriptPublish {
  /** The header row's status and primary action. */
  bar: ReactNode;
  /** The same overflow actions, placed by the viewer with other utilities. */
  utilities: ReactNode;
  /** The publish popup, rendered beside the viewer. */
  dialog: ReactNode;
}

/** The time left for the job's bytes, measured since this page first saw its step. */
function useTimeLeft(job: SyncJob | undefined): string | undefined {
  const [measured, setMeasured] = useState<{ step: SyncJobStep; at: number; from: number; left?: string } | null>(null);
  useEffect(() => {
    if (!job?.bytes) {
      setMeasured(null);
      return;
    }
    const { step } = job;
    const done = Number(job.bytes.done);
    const total = Number(job.bytes.total);
    const now = Date.now();
    setMeasured((since) => (since?.step === step && done >= since.from
      ? { ...since, left: timeLeft({ from: since.from, done, total, elapsedMs: now - since.at }) }
      : { step, at: now, from: done }));
  }, [job]);
  return measured?.left;
}

/**
 * The transcript page's publish flow: the bar in the header and the one popup
 * for publish, update and manage. The page owns the state and hands fairtrade's
 * controlled parts what they show; the scans and the publishes in flight live
 * in the app-level publish state, so they outlive this page.
 */
export function useTranscriptPublish(options: TranscriptPublishOptions): TranscriptPublish {
  const router = useRouter();
  const { sessionId, title, storedTitle, turns, revision, turnCount, coverage, loaded, moreItems, openOnArrival, onArrivalHandled, heldSession, onReindexed } = options;
  const { redactionCache, updateRedactionCache, publishing, answered, settled, publish } = usePublishState();
  const { jobs, running, cancel, wasCancelled, dismiss, follow } = usePublishJobs();

  // ── the publication state ────────────────────────────────────────────────
  const settledCount = settled.get(sessionId) ?? 0;
  const [readNonce, setReadNonce] = useState(0);
  const [read, setRead] = useState<PublicationRead>({ status: 'loading' });
  const reread = useCallback(() => {
    setRead({ status: 'loading' });
    setReadNonce((nonce) => nonce + 1);
  }, []);
  useEffect(() => {
    let live = true;
    fetchPublicationState(sessionId)
      .then(({ publication, audienceKnown }) => {
        if (live) setRead({ status: 'ready', publication, audienceKnown });
      })
      .catch((error: unknown) => {
        if (live) {
          setRead({
            status: 'error',
            message: messageOf(error),
            transcriptMissing: isPublishingError(error, PublishingErrorCode.VillageTranscriptMissing),
          });
        }
      });
    return () => {
      live = false;
    };
  }, [sessionId, settledCount, readNonce]);

  const publication = read.status === 'ready' ? read.publication : null;
  const publishedNow: 'publish' | 'update' = publication?.state === SchemaLocalPublicationState.Published ? 'update' : 'publish';
  const comparison = useMemo(
    () => compareLoadedTurns({ ...coverage, turns, publishedAt: publication?.publishedAt }),
    [coverage, publication?.publishedAt, turns],
  );
  const newTurns = comparison.comparable ? comparison.newTurns : undefined;
  const readers = useMemo(() => currentReaderIds(publication), [publication]);
  // A publish belongs to the server: one that another tab sent, or this page
  // before a reload, is publishing here too.
  const job = running.get(sessionId);
  const checkJob = job?.step === SyncJobStep.Checking ? job : undefined;
  const pushJob = checkJob ? undefined : job;
  const sentHere = publishing.get(sessionId);
  const publishingTo = sentHere ?? (pushJob
    ? new Set([...readers, ...(pushJob.collectives?.add ?? [])].filter((id) => !pushJob.collectives?.remove?.includes(id))).size
    : undefined);
  const sentElsewhere = pushJob !== undefined && sentHere === undefined;
  const sawElsewhere = useRef(false);
  useEffect(() => {
    if (!sentElsewhere && sawElsewhere.current) setReadNonce((nonce) => nonce + 1);
    sawElsewhere.current = sentElsewhere;
  }, [sentElsewhere]);

  // ── the popup ────────────────────────────────────────────────────────────
  const [open, setOpen] = useState(false);
  const [signIn, setSignIn] = useState<SignIn>('unknown');
  const [signInFailure, setSignInFailure] = useState<SignInFailure | null>(null);
  // A sign-in that completes inside the popup changes what the publication read
  // reports (a signed-out computer reports every session unpublished).
  const sawSignedOut = useRef(false);
  const openGeneration = useRef(0);
  const [collectivesRead, setCollectivesRead] = useState<CollectivesRead>({ status: 'idle' });
  // Bumped to read the collectives again: on each open, and on retry.
  const [collectivesNonce, setCollectivesNonce] = useState(0);
  const [draft, setDraft] = useState<AccessDraft | null>(null);
  // The heading keeps the mode the popup opened in: a publish that stopped
  // after village took the content still reads as the publish the reader
  // started. Who can read it always follows what village holds now.
  const [openedAs, setOpenedAs] = useState<'publish' | 'update' | null>(null);
  const mode = openedAs ?? publishedNow;
  const [submitting, setSubmitting] = useState(false);
  const [outcome, setOutcome] = useState<PublishOutcome | null>(null);
  const [automaticPreference, setAutomaticPreference] = useState<AutomaticPreference>({ status: 'loading' });
  const [automaticChecked, setAutomaticChecked] = useState(false);
  const [automaticFailure, setAutomaticFailure] = useState<Blocked | null>(null);
  const automaticRuleIds = useRef(new Map<string, string>());

  const openPopup = useCallback(() => {
    openGeneration.current += 1;
    setOutcome(null);
    setSignInFailure(null);
    setSignIn('unknown');
    sawSignedOut.current = false;
    setCollectivesRead({ status: 'idle' });
    setCollectivesNonce((nonce) => nonce + 1);
    setDraft(null);
    setOpenedAs(null);
    setAutomaticPreference({ status: 'loading' });
    setAutomaticChecked(false);
    setAutomaticFailure(null);
    // Read the audience again: who can read it may have changed on village.
    reread();
    setOpen(true);
  }, [reread]);

  const arrived = useRef(false);
  useEffect(() => {
    if (!openOnArrival || arrived.current) return;
    arrived.current = true;
    openPopup();
  }, [openOnArrival, openPopup]);

  const close = useCallback(() => {
    publishGuard.current.ready = false;
    recoveryGuard.current.allowed = false;
    openGeneration.current += 1;
    setOpen(false);
    setOutcome(null);
    setSignInFailure(null);
    if (openOnArrival) onArrivalHandled();
  }, [onArrivalHandled, openOnArrival]);

  // This is the server-effective setup preference, including keep-local
  // precedence. It only selects the optional automatic-setup offer; a checkbox
  // and publish confirmation are still required before any rule is saved or
  // hook installed. A failed read never blocks the manual publish.
  useEffect(() => {
    if (!open) return;
    let live = true;
    setAutomaticPreference({ status: 'loading' });
    fetchSettings().then((settings) => {
      const preference = settings.settings.find((setting) => setting.key === 'push.autoPublishIntent');
      if (!preference || typeof preference.effective !== 'boolean') throw new Error('peasant did not return its effective automatic publishing preference');
      if (live) {
        setAutomaticPreference({ status: 'ready' });
        setAutomaticChecked(preference.effective);
      }
    }).catch(() => {
      if (live) setAutomaticPreference({ status: 'error' });
    });
    return () => { live = false; };
  }, [open]);

  // Whether this computer is signed in to village, asked each time it opens.
  useEffect(() => {
    if (!open || signIn !== 'unknown') return;
    let live = true;
    fetchVillageAuth()
      .then((auth) => {
        if (!live) return;
        setSignIn(auth.authenticated ? 'signed-in' : 'signed-out');
      })
      .catch((error: unknown) => {
        if (live) setSignInFailure({ step: SignInStep.Check, message: messageOf(error) });
      });
    return () => {
      live = false;
    };
  }, [open, signIn]);

  // A sign-in that completed while the popup was open: read the publication
  // again and start the draft over from it.
  useEffect(() => {
    if (signIn === 'signed-out' || signIn === 'waiting') {
      sawSignedOut.current = true;
      return;
    }
    if (signIn !== 'signed-in' || !sawSignedOut.current) return;
    sawSignedOut.current = false;
    setRead({ status: 'loading' });
    setDraft(null);
    setOpenedAs(null);
    reread();
  }, [reread, signIn]);

  // After `continue with github`, wait for the browser sign-in to land.
  useEffect(() => {
    if (!open || signIn !== 'waiting') return;
    const stop = new AbortController();
    void watchVillageSignIn({ signal: stop.signal }).then((outcome) => {
      if (outcome.signedIn) setSignIn('signed-in');
      if (outcome.failure === null) return;
      setSignIn('signed-out');
      setSignInFailure({ step: SignInStep.Finish, message: SIGN_IN_FAILURE_WORDS[outcome.failure] });
    });
    return () => stop.abort();
  }, [open, signIn]);

  const connect = useCallback(() => {
    setSignInFailure(null);
    setSignIn('waiting');
    const generation = openGeneration.current;
    startVillageSignIn()
      .then((result) => {
        if (generation !== openGeneration.current) return;
        if (result.status === SchemaSyncLoginStatus.AlreadyAuthenticated) setSignIn('unknown');
      })
      .catch((error: unknown) => {
        if (generation !== openGeneration.current) return;
        setSignIn('signed-out');
        setSignInFailure({ step: SignInStep.Start, message: messageOf(error) });
      });
  }, []);

  // The collectives the reader can publish to, read once signed in. The read's
  // own status is not a dependency, so marking it loading never cancels it.
  useEffect(() => {
    if (!open || signIn !== 'signed-in') return;
    let live = true;
    setCollectivesRead({ status: 'loading' });
    fetchVillageCollectives(sessionId)
      .then((collectives) => {
        if (live) setCollectivesRead({ status: 'ready', collectives });
      })
      .catch((error: unknown) => {
        if (!live) return;
        if (isPublishingError(error, PublishingErrorCode.VillageSignedOut)) {
          setCollectivesRead({ status: 'idle' });
          setSignIn('signed-out');
          return;
        }
        setCollectivesRead({ status: 'error', message: messageOf(error) });
      });
    return () => {
      live = false;
    };
  }, [collectivesNonce, open, sessionId, signIn]);

  const collectives = useMemo(
    () => (collectivesRead.status === 'ready' ? collectivesRead.collectives : []),
    [collectivesRead],
  );

  // A first publish starts with the suggested collectives; an update with no change.
  useEffect(() => {
    if (!open || draft !== null || signIn !== 'signed-in' || collectivesRead.status !== 'ready' || read.status !== 'ready') return;
    setOpenedAs(publishedNow);
    setDraft((current) => current ?? initialDraft(publishedNow, collectivesRead.collectives));
  }, [collectivesRead, draft, open, publishedNow, read.status, signIn]);

  // ── what leaves the machine: the cached local scan ───────────────────────
  // The scan starts when the popup opens and the session's detail is here,
  // whatever the sign-in: it runs on this computer. Its version uses the store
  // revision or the recorded turn count, never the currently loaded turns.
  // A failure stays until an explicit re-scan.
  const version = scanVersion(revision, turnCount);
  const scanTargets = useMemo<RedactionScanTarget[]>(
    () => (open && loaded && version !== null ? [{ id: sessionId, version }] : []),
    [loaded, open, version, sessionId],
  );
  const scan = useRedactionPipeline(scanTargets, DEFAULT_REDACTION_LEVEL, false, redactionCache, updateRedactionCache, heldSession);
  const scanResult = scan.sessionRedactions.get(sessionId);
  const adaptation = guardReviewMatches(() => scanResult ? reviewMatches(sessionId, scanResult) : []);
  const failure = scan.scanError ?? adaptation.failure;
  const needsReindex = failure?.code === ScanFailureCode.NeedsReindex;

  // A stale local index is healed on request: the scan failed because the
  // session's stored evidence is one the strict publication reader refuses, or
  // its capture is not verified yet, so the popup's re-scan re-indexes this one
  // session, then scans again. A failed scan stays cached until that explicit
  // re-scan. It reads and writes the local index only; nothing leaves the
  // machine, and no redaction rule is relaxed. The re-index answers within its
  // bound, so it never spins on a run that outlived the server.
  const [reindex, setReindex] = useState<Reindex>({ status: 'idle' });
  const reindexRun = useRef<AbortController | null>(null);
  const runScan = scan.runScan;
  useEffect(() => {
    if (open) return;
    reindexRun.current?.abort();
    reindexRun.current = null;
    setReindex({ status: 'idle' });
  }, [open]);
  const healing = reindex.status === 'running';
  const rescan = useCallback(() => {
    if (!needsReindex) {
      runScan(true);
      return;
    }
    if (reindexRun.current) return;
    const controller = new AbortController();
    reindexRun.current = controller;
    setReindex({ status: 'running' });
    reindexSession(sessionId, { signal: controller.signal })
      .then(({ notes, unreadable }) => {
        if (controller.signal.aborted) return;
        setReindex({ status: 'done', notes, unreadable });
        onReindexed?.();
        runScan(true);
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return;
        setReindex({ status: 'failed', code: error instanceof SessionReindexError ? error.code : ReindexFailureCode.Other, message: messageOf(error) });
      })
      .finally(() => { if (reindexRun.current === controller) reindexRun.current = null; });
  }, [needsReindex, onReindexed, runScan, sessionId]);

  // Whether running the re-scan again can change the answer. A failure no
  // scan can change, such as a session over the size limit, offers none. A
  // stale index re-scans by re-indexing, so a re-index that cannot run here,
  // or one that ran while the scan still refuses, offers none either.
  const reindexDone = reindex.status === 'done';
  const reindexFailed = reindex.status === 'failed';
  // A re-index's outcome answers the refusal it ran for, and holds only until
  // a scan of this session settles without that refusal. A stale-index refusal
  // after that, once another ingest moves the version, is a new one: it offers
  // the re-index again. A ready scan with no target settles nothing: no read
  // empties the targets today, so that only guards a refresh that would.
  const reindexOutcome = reindexDone || reindexFailed;
  const scanReady = scan.phase === 'ready';
  const scanSettled = scanReady && scanTargets.length > 0;
  useEffect(() => {
    if (reindexOutcome && scanSettled && !needsReindex) setReindex({ status: 'idle' });
  }, [needsReindex, reindexOutcome, scanSettled]);
  const retryHelps = failure == null || (needsReindex
    ? !reindexDone && (!reindexFailed || reindexRetryable(reindex.code))
    : failure.code.retryable);

  const scanClean = scanReady && failure == null && scanResult !== undefined;
  // A failed scan shows one short line, and its whole reason behind details,
  // never the transport status or JSON envelope. A stale index offers the one
  // action that fixes it: re-index this session, here. A re-index that did not
  // finish says what stopped it and offers to run again when that can help;
  // one that ran while the scan still refuses says so, with the run's notes.
  // A re-index that could not read a recording line leaves the copy before
  // it: said once, never a reason to block the publish. The re-index may have
  // run here or from the transcript page's not-indexed state.
  const unreadable = unreadableNote(reindexDone ? reindex.unreadable : unreadableAfterReindex(sessionId));
  const failureShown: { line: string; detail?: string; action?: { label: string; onSelect: () => void } } | null = failure == null
    ? null
    : needsReindex && reindexFailed
      ? {
        line: reindexFailureLine(reindex.code),
        detail: `${reindex.message}\n\n${failure.message}`,
        action: retryHelps ? { label: ReindexActionLabels.Again, onSelect: rescan } : undefined,
      }
      : needsReindex && reindexDone
        ? { line: REINDEX_DID_NOT_REPAIR, detail: [failure.message, ...reindex.notes].join('\n\n') }
        : needsReindex
          ? { line: failure.line, detail: failure.message, action: { label: ReindexActionLabels.Reindex, onSelect: rescan } }
          // A line that already says the whole reason has no details behind it.
          : { line: failure.line, detail: failure.lineSaysAll ? undefined : failure.message };
  const scanProp = healing
    ? undefined
    : failureShown != null
    ? { failure: failureShown.line, failureDetail: failureShown.detail, failureAction: failureShown.action }
    : scanResult
      ? { matches: adaptation.matches, total: scanResult.length, matchCount: scan.sessionMatchCounts.get(sessionId), unit: HiddenDetailUnit, note: scanNoteWithUnreadParts(unreadable, [...scan.sessionUnreadParts.values()]) }
      : undefined;

  // ── who can read it ──────────────────────────────────────────────────────
  const activeDraft = useMemo<AccessDraft>(() => (sentElsewhere
    ? { add: pushJob?.collectives?.add ?? [], remove: pushJob?.collectives?.remove ?? [] }
    : draft ?? initialDraft(publishedNow, collectives)), [collectives, draft, publishedNow, pushJob, sentElsewhere]);
  const choices = useMemo(
    () => collectiveChoices({ publication, collectives, draft: activeDraft }),
    [activeDraft, collectives, publication],
  );
  const names = useMemo(() => collectiveNames(collectives, publication), [collectives, publication]);
  const readerCount = choices.filter((choice) => choice.checked).length;
  const listed = useMemo(() => choices.map((choice) => choice.id), [choices]);

  // A step before the push that stopped, and how to retry it. The publication
  // and its audience must be known before anything is offered: a popup that
  // guessed them would publish as a first publish, or update a list it cannot
  // show.
  const blocked: Blocked | null = loaded && version === null
    ? { stoppedAt: 'checking this session: its revision and turn count are missing; refresh the session or re-index it before publishing' }
    : automaticFailure !== null
    ? automaticFailure
    : signInFailure != null
    ? {
      stoppedAt: stepWithReason(signInFailure.step, signInFailure.message),
      detail: signInFailure.message,
      retry: signInFailure.step !== SignInStep.Check ? connect : () => { setSignInFailure(null); setSignIn('unknown'); },
    }
    : read.status === 'error'
      ? {
        stoppedAt: read.transcriptMissing ? `reading whether this is published: ${TRANSCRIPT_MISSING}` : stepWithReason('reading whether this is published', read.message),
        detail: read.message,
        retry: read.transcriptMissing ? undefined : reread,
      }
      : read.status === 'ready' && publication === null
        ? { stoppedAt: 'reading this session: it is not indexed on this computer yet; run peasant ingest, then retry', retry: reread }
        : read.status === 'ready' && publication?.state === SchemaLocalPublicationState.Published && !read.audienceKnown
        ? { stoppedAt: 'reading who can read it online', retry: reread }
        : null;

  // Collectives that could not be read are said inside "who can read it", with
  // their own retry, not as a stopped publish: nothing was attempted yet.
  // Publishing stays off until they load.
  const accessFailure = collectivesRead.status === 'error'
    ? {
      line: `${stepWithReason('your collectives can’t load', collectivesRead.message)}.`,
      detail: collectivesRead.message,
      onRetry: () => setCollectivesNonce((nonce) => nonce + 1),
    }
    : undefined;

  // Publish only from a clean scan of the content now on the page, signed in,
  // with what village holds known. The automatic-setup preference is NOT a
  // gate: it selects an optional offer, and a failed read must not disable the
  // manual publish.
  // An update can be sent before the collectives list arrives: its draft is
  // "no change" until the reader makes one.
  const canPublish = scanClean && !scan.counting && signIn === 'signed-in' && blocked === null && read.status === 'ready' && accessFailure === undefined
    && (draft !== null || publishedNow === 'update');
  const publishGuard = useRef({ ready: false, check: scan.isReviewReady });
  publishGuard.current = { ready: open && canPublish && publishingTo === undefined && !submitting, check: scan.isReviewReady };
  useEffect(() => () => { publishGuard.current.ready = false; }, []);
  // Recovery only re-reads a prerequisite. It may run before an audience or
  // scan exists, but never through an explicitly refused review or stale open.
  const recoveryGuard = useRef<{ allowed: boolean; run?: () => void }>({ allowed: false });
  recoveryGuard.current = { allowed: open && failure === null && !submitting && publishingTo === undefined, run: blocked?.retry };
  const recover = useCallback(() => {
    const current = recoveryGuard.current;
    if (current.allowed) current.run?.();
  }, []);
  useEffect(() => () => { recoveryGuard.current.allowed = false; }, []);

  const publishGeneration = openGeneration.current;
  const runPublish = useCallback(async () => {
    if (publishGeneration !== openGeneration.current || !publishGuard.current.ready || !publishGuard.current.check()) return;
    publishGuard.current.ready = false;
    const request = pushRequest(sessionId, DEFAULT_REDACTION_LEVEL, activeDraft, { listed, readers });
    const audienceBefore = publication?.audience ?? [];
    setOutcome(null);
    setCancelling(null);
    setSubmitting(true);
    try {
      const enableAutomatic = automaticChecked && publication?.autoPublish !== true;
      const selectedCollectives = choices.filter((choice) => choice.checked).map((choice) => choice.id);
      const response = await publish(sessionId, request, readerCount, enableAutomatic ? async (response) => {
        const result = response.sessions.find((item) => item.sessionId === sessionId);
        if (!result || result.status === SchemaSyncPushSessionStatus.Error || result.status === SchemaSyncPushSessionStatus.Held) return;
        const accepted = publishOutcome({ response, sessionId, names, audienceBefore, requestedAdds: request.collectives?.add ?? [], fallbackUrl: publication?.transcriptUrl });
        if (accepted.kind === 'stopped') return;
        let ruleId = automaticRuleIds.current.get(sessionId);
        if (!ruleId) {
          ruleId = crypto.randomUUID();
          automaticRuleIds.current.set(sessionId, ruleId);
        }
        await enableAutomaticPublishing(ruleId, sessionId, selectedCollectives, () => wasCancelled(sessionId));
      } : undefined, storedTitle);
      // Who can read it now comes from the same read the bar uses.
      let audienceAfter: readonly LocalPublicationAudienceMember[] | undefined;
      try {
        const after = await fetchPublicationState(sessionId);
        // The popup's rows follow this read at once, so a reader removed on
        // the next screen is a reader the push takes the transcript back from.
        setRead({ status: 'ready', publication: after.publication, audienceKnown: after.audienceKnown });
        if (after.audienceKnown && after.publication?.state === SchemaLocalPublicationState.Published) audienceAfter = after.publication.audience ?? [];
      } catch {
        // The bar re-reads on its own; the push's steps stand in here.
      }
      setOutcome(publishOutcome({
        response,
        sessionId,
        names,
        audienceBefore,
        audienceAfter,
        requestedAdds: request.collectives?.add ?? [],
        fallbackUrl: publication?.transcriptUrl,
        cancelled: wasCancelled(sessionId),
      }));
      // The draft now describes what was asked; a retry starts from what
      // village holds, keeping the adds village did not take.
      const removed = new Set(response.sessions.find((item) => item.sessionId === sessionId)?.steps
        ?.filter((step) => step.step === SchemaSyncPushStep.RemoveCollective && step.outcome === SchemaSyncPushStepOutcome.Succeeded)
        .map((step) => step.collectiveId) ?? []);
      setDraft((current) => (current ? { add: current.add, remove: current.remove.filter((id) => !removed.has(id)) } : current));
    } catch (error) {
      if (error instanceof AutomaticPublishingError) {
        setAutomaticFailure({ stoppedAt: `${stepWithReason(error.step, error.cause)}. ${error.remedy}`, detail: error.message });
        reread();
      } else if (error instanceof PublishingRequestError && error.status === 401) {
        setSignIn('signed-out');
      } else if (error instanceof PublishingRequestError && isSyncJobErrorCode(error.code) && error.code === SyncJobErrorCode.PushRunning) {
        // Another page publishes this session: the list of running publishes has it now.
        setOutcome(null);
      } else if (error instanceof TooManyPublishesError) {
        setOutcome({ kind: 'stopped', stoppedAt: stepWithReason('starting it', error.message), detail: error.message });
      } else {
        setOutcome({ kind: 'stopped', stoppedAt: stepWithReason('sending it to peasant online', messageOf(error)), detail: messageOf(error) });
      }
    } finally {
      setSubmitting(false);
    }
  }, [activeDraft, automaticChecked, canPublish, choices, listed, names, publication, publish, publishGeneration, readerCount, readers, reread, sessionId, publishingTo, submitting, wasCancelled]);

  // The order matters: a finished publish shows its link; anything that stops
  // the flow before the push (a failed read, a sign-in) comes next; then the
  // scan, so a re-scan that fails or runs after a stop turns publish and retry
  // off; and a stopped push last.
  const stoppedPush = outcome?.kind === 'stopped' ? outcome : null;
  const dialogState: PublishDialogState = (() => {
    if (publishingTo !== undefined || submitting) return 'publishing';
    if (outcome && !stoppedPush) return outcome.kind;
    if (blocked) return 'stopped';
    if (signIn === 'waiting') return 'waiting-github';
    if (signIn === 'signed-out') return 'connect';
    if (signIn === 'unknown' || read.status === 'loading' || scan.phase === 'scanning' || healing) return 'checking';
    if (failure != null) return 'scan-failed';
    if (stoppedPush) return 'stopped';
    // A first publish starts with the suggested collectives ticked, so it waits for
    // them: without this the button would look ready and take no click.
    if (publishedNow === 'publish' && draft === null && accessFailure === undefined) return 'checking';
    return 'ready';
  })();
  // The review shows while the parts peasant can't read are counted, and publish
  // or its retry waits. The popup turns that button off when it gets both of
  // these handlers, and then calls neither.
  const publishWaits = blocked === null && scan.counting;
  // While the check runs, the popup names the step and, after a while, what
  // is slow: the check runs on this computer and publish waits for it.
  const checkingStep: CheckingStep | null = dialogState !== 'checking'
    ? null
    : healing
      ? 'reindexing'
      : scan.phase === 'scanning'
        ? 'scanning'
        : scanResult === undefined && failure == null
          ? 'preparing'
          : 'reading';
  const [stepClock, setStepClock] = useState<{ step: CheckingStep | null; startedAt: number; now: number }>({ step: null, startedAt: 0, now: 0 });
  useEffect(() => {
    if (checkingStep === null) return;
    // The scan outlives this popup, so its time counts from its own start. No
    // other step runs while a scan does.
    const now = Date.now();
    setStepClock({ step: checkingStep, startedAt: scan.scanStartedAt ?? now, now });
    const timer = window.setInterval(() => setStepClock((clock) => ({ ...clock, now: Date.now() })), 1000);
    return () => window.clearInterval(timer);
  }, [checkingStep, scan.scanStartedAt]);
  // A step's first render, before its clock starts, has run for no time yet.
  const stepElapsedMs = stepClock.step === checkingStep ? stepClock.now - stepClock.startedAt : 0;
  const scanning = checkingStep === 'scanning';
  useEffect(() => (scanning ? follow() : undefined), [follow, scanning]);
  const left = useTimeLeft(scanning ? checkJob : pushJob);
  const stage = checkingStep === null ? undefined : checkingStage(checkingStep, { turns: comparison.comparable ? turns.length : 0, elapsedMs: stepElapsedMs, left: scanning ? left : undefined });
  const checkedBytes = scanning ? checkJob?.bytes : undefined;
  const checkedSize = checkedBytes && sizeSoFar(checkedBytes);
  const checking = stage && {
    ...stage,
    ...(scanning && unreadable && !stage.note ? { note: unreadable.line } : {}),
    ...(checkedBytes && checkedSize ? { progress: { done: Number(checkedBytes.done), total: Number(checkedBytes.total), label: checkedSize } } : {}),
  };

  // ── while it publishes ───────────────────────────────────────────────────
  // Closing the popup changes nothing: the publish runs in the peasant server.
  const [cancelling, setCancelling] = useState<{ refused?: string } | null>(null);
  const isPublishing = dialogState === 'publishing';
  useEffect(() => { if (!isPublishing) setCancelling(null); }, [isPublishing]);
  const cancelPublish = useCallback(() => {
    setCancelling({});
    void cancel(sessionId).then((refused) => { if (refused) setCancelling({ refused }); });
  }, [cancel, sessionId]);
  const listedJob = jobs.find((entry) => entry.id === sessionId);
  const isAnswered = answered.has(sessionId) && pushJob === undefined;
  const nameOf = (id: string) => names.get(id) ?? 'a collective';
  const steps = isPublishing
    ? publishSteps({
      job: pushJob,
      answered: isAnswered,
      hidden: scanResult && (scan.sessionMatchCounts.get(sessionId) ?? scanResult.length),
      adds: activeDraft.add.filter((id) => !readers.includes(id)).map(nameOf),
      removes: activeDraft.remove.map(nameOf),
      automatic: sentHere !== undefined && publication?.autoPublish !== true && (automaticChecked || isAnswered),
      left,
      refused: cancelling?.refused,
    })
    : undefined;
  // The popup already says how it ended, so the corner list does not repeat it.
  const endedHere = open && outcome !== null && listedJob?.state !== undefined && listedJob.state !== PublishJobState.Active;
  useEffect(() => { if (endedHere) dismiss(sessionId); }, [dismiss, endedHere, sessionId]);

  const stopped = dialogState === 'stopped'
    ? (blocked ?? (stoppedPush ? { ...stoppedPush, retry: /push --force/.test(stoppedPush.stoppedAt) ? undefined : () => { void runPublish(); } } : null))
    : null;

  const menuItems = publication?.autoPublish || automaticFailure
    ? [...moreItems, { label: 'automatic publishing settings', onSelect: () => router.push(AUTOMATIC_SETTINGS) }]
    : moreItems;
  const bar = read.status === 'ready' && read.publication
    ? (
      <PublishBar
        {...barModel({ publication: read.publication, audienceKnown: read.audienceKnown, newTurns, publishingTo })}
        onAction={openPopup}
      />
    )
    : (
      <span role="group" aria-label="publish" className="inline-flex items-center gap-3">
        {read.status === 'error' && (
          <>
            <span role="alert" className="font-mono text-[14px] text-ink-2" title={read.message}>
              {read.transcriptMissing ? TRANSCRIPT_MISSING : 'the publish state could not be read'}
            </span>
            {!read.transcriptMissing && <button type="button" className="btn btn-ghost btn-sm" onClick={reread}>
              <RotateCw size={14} aria-hidden="true" /> retry
            </button>}
          </>
        )}
      </span>
    );

  // The switch is offered once the setting was read. When it could not be, the
  // switch starts off (never inferred on) and says so; turning it on is the
  // developer's own consent, so it works the same.
  const automaticOffer = publication?.autoPublish === true || automaticFailure !== null || automaticPreference.status === 'loading'
    ? undefined
    : {
      checked: automaticChecked,
      onChange: setAutomaticChecked,
      settingsHref: AUTOMATIC_SETTINGS,
      hint: automaticPreference.status === 'error' ? 'your setting could not be read, so this starts off.' : undefined,
    };

  const dialog = (
    <PublishDialog
      open={open}
      onClose={close}
      title={title}
      mode={mode}
      state={dialogState}
      scan={scanProp}
      checking={checking}
      primaryLabel={checkingStep !== null && checkingStep !== 'reading' ? 'checking' : undefined}
      onRescan={retryHelps ? rescan : undefined}
      changes={mode === 'update' ? { summary: comparison.comparable ? changesSummary(comparison.newTurns) : comparison.reason } : undefined}
      collectives={choices}
      visibility={visibilityOf(publication)}
      onToggleCollective={(id, checked) => setDraft((current) => (checked
        ? addToDraft(current ?? activeDraft, id)
        : removeFromDraft(current ?? activeDraft, id, readers)))}
      autoPublish={automaticOffer}
      accessSummary={mode === 'update' ? accessSummary(activeDraft, names) : undefined}
      onPublish={() => { void runPublish(); }}
      onConnect={connect}
      noticeHref={privacyNoticeHref()}
      steps={steps}
      onCancelPublish={cancelPublish}
      cancelling={(cancelling !== null && cancelling.refused === undefined) || listedJob?.cancelling === true}
      stoppedAt={stopped?.stoppedAt}
      stoppedDetail={stopped?.detail}
      cancelled={blocked === null && stoppedPush?.cancelled === true}
      accessFailure={accessFailure}
      onRecover={publishWaits || blocked?.retry ? recover : undefined}
      onRetry={publishWaits ? recover : blocked === null ? stopped?.retry : undefined}
      done={outcome && outcome.kind !== 'stopped' ? outcome.done : undefined}
      panelProps={feedbackMaskProps(MaskCategory.SensitiveInputs)}
    />
  );

  const utilities = <Menu icon={MoreHorizontal} ariaLabel="more" align="end" items={menuItems} />;
  return { bar, utilities, dialog };
}
