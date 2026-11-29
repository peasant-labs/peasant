'use client';

import { Fragment, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { Copy, Link as LinkIcon, X } from 'lucide-react';
import { TrajectoryGraph } from '@peasant-labs/fairtrade/graph';
// The demo's drop-in composite + its one wire→view adapter, plus the shared
// transcript helpers, all render the SAME composite as the demo.
import {
  TranscriptViewer,
  UnverifiedPullRequests,
  ToastProvider,
  useToast,
  adaptTranscript,
  annotateTranscript,
  cleanSessionTitle,
  computeAnalytics,
  DEFAULT_TRANSCRIPT_FILTERS,
  applyFilterIntent,
  encodeFilterIntent,
  type AdaptTranscriptOptions,
  type TranscriptInitialPosition,
  type TranscriptTab,
} from '@peasant-labs/fairtrade/ui';
import type { UnverifiedPullRequestSource } from '@peasant-labs/schema';
import { useTheme } from '@/hooks/useTheme';
import { useSessionExtras } from '@/hooks/useSessionExtras';
import '@xyflow/react/dist/style.css';
import { Button, FeedbackPanel, Skeleton, type MenuItem } from '@/lib/ft-ui';
import { useChannel } from '@/contexts/WebSocketContext';
import { isRetryableConnectionFault, TranscriptWindowEvidence } from '@/lib/faults';
import { subscribe } from '@/types/messages';
import type {
  SessionDetailPayload,
  SessionDetailReadPayload,
  SessionRelationshipNavigation,
} from '@/types/messages';
import { detectPhases } from '@/lib/insights';
import { displayProject } from '@/lib/quality/utils';
import { sessionsHref, transcriptHref, EarlierHistoryParam, PublishParam, TranscriptScope, type ProjectHash, type TranscriptRouteQuery } from '@/lib/navigation/projectRoutes';
import { useEntryLabels } from './lib/useEntryLabels';
import { relationshipLinkHref } from './lib/relationshipLink';
import { useTranscriptReadingState } from './lib/useTranscriptReadingState';
import { toTranscriptGitContext } from './lib/transcriptGit';
import {
  clearScopeQuery,
  originCrumb,
  prefilterTurns,
  scopeChipLabel,
  scopeTurns,
  TurnParam,
  turnsToMarkdown,
  type CrumbItem,
} from './lib/scopeTurns';
import { TurnLabelPopover } from './canvas/TurnLabelPopover';
import { DetectedPullRequests } from './panels/DetectedPullRequests';
import { useTranscriptPublish } from './publish/useTranscriptPublish';
import { SessionNotIndexed } from './SessionNotIndexed';
import { cookSegment, heldRefCoversTurn } from './lib/transcriptSegments';
import { useTranscriptSegments } from './lib/useTranscriptSegments';
import { useEarlierHistory } from './lib/useEarlierHistory';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

/**
 * The heading shown for a session that has no generated title yet. The hero
 * always receives a title, because the alternative — letting the viewer derive
 * one from the first prompt — puts recorded harness markup in the heading.
 */
export const UNTITLED_SESSION_TITLE = 'Untitled session';

interface SessionDetailV2Props {
  sessionId: string;
  projectHash: ProjectHash;
  projectName: string;
  routeQuery: TranscriptRouteQuery;
}

/**
 * The mounted `session_detail` payload: the durable validated detail with the
 * local read's additive metadata at the JSON root: the stored title, the
 * personal medians at the store revision, that revision, the authorized
 * relationship navigation, and the recorded teammate identity. The generated
 * flat-read type marks its inherited durable fields optional, so the durable
 * contract is intersected back in here rather than weakening every consumer.
 */
type SessionDetailWire = SessionDetailPayload &
  Pick<SessionDetailReadPayload, 'title' | 'medians' | 'revision' | 'relationshipNavigation' | 'teammate'>;

/**
 * The personal-medians baseline the scorecard compares one session against.
 * The wire marks every field nullable; the scorecard's shape admits only an
 * absent field, so the host narrows null to absent before passing it on.
 */
type ScorecardMedians = {
  retryShare?: number;
  specQualityScore?: number;
  withinSessionReverts?: number;
};

/** The disclosed retained-history sections, keyed the way the viewer keys them. */
type EarlierHistoryOpen = Record<string, boolean>;

const FILTER_INTENT_KEY = 'peasant.transcript.filter-intent';
type TranscriptFilters = NonNullable<React.ComponentProps<typeof TranscriptViewer>['filters']>;

function readTranscriptFilters(): TranscriptFilters {
  try {
    const stored = window.localStorage.getItem(FILTER_INTENT_KEY);
    return applyFilterIntent(DEFAULT_TRANSCRIPT_FILTERS, stored ? JSON.parse(stored) : undefined);
  } catch {
    return applyFilterIntent(DEFAULT_TRANSCRIPT_FILTERS, undefined);
  }
}

const attachmentUrl = (ref: string) => `/api/v1/attachments/${encodeURIComponent(ref)}`;

/**
 * Renders the demo's drop-in composite (`TranscriptViewer`) through the one
 * wire-to-view adapter (`adaptTranscript`). Peasant owns the *data layer* (the
 * WebSocket `session_detail` read payload, phase detection, the annotation REST
 * client) and feeds it into the package via props/callbacks; the package owns
 * all rendering + view state.
 *
 * Peasant additionally owns the scoping layer: the viewer is the
 * destination of every "why" click from Map/Review, so it can open aimed —
 * `?scope=task|file|change&scopeVal=…` filters the turn list client-side and
 * `?origin=Map|Review` prepends an origin breadcrumb.
 * Scoping POLICY lives in this adapter; the rendering seams (`turns`,
 * harness-derived provider) are package contract. A turn's file paths stay in
 * its tool-call rows, and the viewer's Files tab lists every touched file, so
 * the adapter adds no per-turn file surface.
 */
export function SessionDetailV2(props: SessionDetailV2Props) {
  const [mounted, setMounted] = useState(false);

  useEffect(() => {
    setMounted(true);
  }, []);

  if (!mounted) {
    return <SessionDetailSkeleton />;
  }

  // useSearchParams requires a Suspense boundary above it for static export
  // (Next 15 CSR bailout); own it here so mounting pages need no changes.
  return (
    <Suspense fallback={<SessionDetailSkeleton />}>
      <ToastProvider placement="top-right" max={1} duration={1800}>
        <SessionDetailV2Inner {...props} />
      </ToastProvider>
    </Suspense>
  );
}

function SessionDetailV2Inner({ sessionId, projectHash, projectName, routeQuery }: SessionDetailV2Props) {
  const toast = useToast();
  const [filters, setFilters] = useState<TranscriptFilters>(readTranscriptFilters);
  const changeFilters = useCallback((next: TranscriptFilters) => {
    try {
      if (next === DEFAULT_TRANSCRIPT_FILTERS) {
        window.localStorage.removeItem(FILTER_INTENT_KEY);
      } else if (next.categories?.system !== filters.categories?.system) {
        const intent = encodeFilterIntent(next);
        // The encoder emits deviations. Preserve an explicit decision to hide.
        if (next.categories?.system === false) intent.system = false;
        window.localStorage.setItem(FILTER_INTENT_KEY, JSON.stringify(intent));
      }
    } catch {
      // Storage may be unavailable; the current reading session still works.
    }
    setFilters(next);
  }, [filters]);
  const { data: detail, channelFault: detailFault, connectionFault, refresh: refreshDetail } = useChannel<SessionDetailWire>(
    subscribe.sessionDetail(sessionId),
  );
  // The canonical wire permits `null` for an empty turn collection. Normalize
  // once at the mounted app boundary so every view/filter sees one stable list.
  const turns = useMemo(() => detail?.turns ?? [], [detail?.turns]);
  // Authorized current-target navigation from the flat local read, kept separate
  // from the durable payload it was read beside.
  const relationshipNavigation = detail?.relationshipNavigation;
  // The session's own commits and detected pull requests. These are additive,
  // display-only reads beside the transcript: both degrade to empty on failure.
  const { commits: sessionCommits, pullRequests, unverifiedPullRequests } = useSessionExtras(sessionId);

  const searchParams = useSearchParams();
  const pathname = usePathname();
  const router = useRouter();
  const scope = routeQuery;
  // Clearing the scope removes the scope params but keeps the session (and
  // the origin params, so the origin breadcrumb still offers the way back).
  const clearScope = useCallback(() => {
    router.replace(`${pathname}${clearScopeQuery(searchParams)}`);
  }, [router, pathname, searchParams]);

  // The host's route decision for an authorized navigation entry: the exact
  // stored target's own production transcript route, or nothing when the entry
  // is not linkable. The authority is the stored exact target, never list
  // selection, so a stored but unselected parent stays reachable. The child's
  // reading state is kept per session by the hook below, so Back restores it.
  const navigateToRelationship = useCallback(
    (entry: SessionRelationshipNavigation) => {
      const href = relationshipLinkHref(projectHash, entry);
      if (!href) return;
      router.push(href);
    },
    [router, projectHash],
  );

  // Retained-history disclosure is READER state, and Back must restore it. The
  // route carries exactly the sections the reader disclosed, so returning to
  // this page (browser Back, a reload, or a copied link) re-opens them and the
  // child comes back as it was left. Switching sections never re-positions the
  // stream: the route's `turn` target is untouched.
  const earlierHistoryOpen = useMemo<EarlierHistoryOpen>(
    () => Object.fromEntries(routeQuery.earlierHistoryOpen.map((section) => [section, true])),
    [routeQuery.earlierHistoryOpen],
  );
  const setEarlierHistoryOpen = useCallback(
    (open: EarlierHistoryOpen) => {
      const next = new URLSearchParams(searchParams);
      next.delete(EarlierHistoryParam);
      for (const section of Object.keys(open).filter((id) => open[id]).sort()) {
        next.append(EarlierHistoryParam, section);
      }
      const query = next.toString();
      router.replace(`${pathname}${query ? `?${query}` : ''}`);
    },
    [pathname, router, searchParams],
  );

  // The read payload carries the session's stored title and the library-wide
  // personal medians, both served by the server at one store revision. The
  // transcript no longer subscribes to the full quality topic: the medians are a
  // server-computed aggregate over the complete library, so a reader that never
  // receives the full list can still render its scorecard comparison.
  //
  // A re-index rewrites the session's detail, its stored title, and the medians
  // revision; the one channel is sent again on refresh, so the page reads it
  // again.
  const readSessionAgain = useCallback(() => {
    refreshDetail();
  }, [refreshDetail]);
  // The revision is the cache key the server stamps on the medians. A read at a
  // new revision must hand the scorecard the new baseline rather than a value
  // memoized from an earlier payload. The wire marks each field nullable, so the
  // host narrows null to absent before the scorecard sees a baseline.
  const medians = useMemo<ScorecardMedians | undefined>(() => {
    const read = detail?.medians;
    if (!read) return undefined;
    const normalized: ScorecardMedians = {};
    if (typeof read.retryShare === 'number') normalized.retryShare = read.retryShare;
    if (typeof read.specQualityScore === 'number') normalized.specQualityScore = read.specQualityScore;
    if (typeof read.withinSessionReverts === 'number') normalized.withinSessionReverts = read.withinSessionReverts;
    return Object.keys(normalized).length > 0 ? normalized : undefined;
  }, [detail?.revision, detail?.medians]);

  // The stored title for THIS session, read from the same payload. The durable
  // `SessionDetailPayload` carries no title, and the server only stores one for
  // some sessions, so this stays optional and the breadcrumb falls back to the
  // short id.
  const sessionTitle = useMemo(() => {
    const clean = detail?.title ? cleanSessionTitle(detail.title) : '';
    return clean ? clean : undefined;
  }, [detail?.title]);

  // The viewer's tab, lifted so the host can react to it. The composite
  // renders its keyboard-hint strip on every tab; peasant shows it only on
  // `highlights` (see `.txn-hints-hidden` in globals.css), which needs to know
  // which tab is active. 'trace' is the composite's own default, so lifting the
  // state does not change which tab you land on.
  const [activeTab, setActiveTab] = useState<TranscriptTab>('trace');

  // Entry-level (per-turn) custom labels — backend annotations + optimistic
  // saves, keyed by entry index. Rendered as chips on each turn + driving the
  // host-owned label popover mounted via `renderTurnActions`.
  const { entryTypes, labelsByEntry, addLabel } = useEntryLabels(sessionId);

  // The list handed to the package: prefilter → active scope. When no scope
  // filter is active we pass nothing (whole-session, package owns prefilter).
  // The composite's FiltersRail owns thinking and tool-call visibility, so the
  // host does not apply a second focus filter.
  const filteringScope =
    scope.scope === TranscriptScope.Task ||
    scope.scope === TranscriptScope.File ||
    scope.scope === TranscriptScope.Change;

  const requestedTurn = routeQuery.turn;
  // The shipped session_detail frame carries metadata and an empty turn list.
  // A frame that still includes turns is an older server or a test fixture;
  // this page renders those turns and does not start a segment read.
  const frameHasTurns = turns.length > 0;
  const segmentRead = useTranscriptSegments({
    sessionId,
    enabled: detail != null && !frameHasTurns,
    frameRevision: detail?.revision ?? '',
    jumpAnchor: requestedTurn,
  });
  const history = useEarlierHistory(sessionId, detail?.revision ?? '');
  const segmentMode = !frameHasTurns && segmentRead.directory != null;
  const cookedSegments = useMemo(
    () => (detail && segmentMode
      ? segmentRead.segments.map((segment) => cookSegment(detail, segment, {
        relationshipNavigation,
      }))
      : []),
    [detail, relationshipNavigation, segmentMode, segmentRead.segments],
  );
  const loadedWireTurns = useMemo(
    () => segmentRead.segments.flatMap((segment) => segment.turns),
    [segmentRead.segments],
  );
  const transcriptTurns = segmentMode ? loadedWireTurns : turns;
  const displayTurns = useMemo(() => {
    if (!detail || !filteringScope) return undefined;
    return scopeTurns(prefilterTurns(transcriptTurns), scope.scope, scope.scopeVal);
  }, [detail, filteringScope, scope.scope, scope.scopeVal, transcriptTurns]);
  const [sourcePosition, setSourcePosition] = useState<(UnverifiedPullRequestSource & { requestKey: string }) | null>(null);
  const sourceSequence = useRef(0);
  useEffect(() => setSourcePosition(null), [requestedTurn]);
  const selectSource = useCallback((source: UnverifiedPullRequestSource) => {
    setActiveTab('trace');
    if (filteringScope) router.replace(`${pathname}${clearScopeQuery(searchParams)}`);
    sourceSequence.current += 1;
    setSourcePosition({ ...source, requestKey: `source:${sourceSequence.current}` });
  }, [filteringScope, router, pathname, searchParams]);
  const directoryKnowsTurn = segmentRead.directory != null && requestedTurn != null
    && heldRefCoversTurn(segmentRead.directory.segments, requestedTurn);
  const requestedTurnExists = requestedTurn == null
    || transcriptTurns.some((turn) => turn.index === requestedTurn)
    || (segmentMode && (segmentRead.directory == null || directoryKnowsTurn));
  const requestedTurnVisible = requestedTurn == null
    || (displayTurns ?? transcriptTurns).some((turn) => turn.index === requestedTurn)
    || (segmentMode && requestedTurn != null && !transcriptTurns.some((turn) => turn.index === requestedTurn) && directoryKnowsTurn);
  // A turn target this view cannot render right now gets NO one-time position
  // (explicitly `null`, not an absent contract): the reader stays put and the
  // stream prelude offers the reveal. An absent contract would let the composite
  // fall back to its own legacy mount position and move the reader somewhere the
  // host never asked for.
  const initialPosition = useMemo<TranscriptInitialPosition | null>(() => {
    if (sourcePosition) {
      if (filteringScope) return null;
      return { kind: 'tool-call', ...sourcePosition };
    }
    if (requestedTurn == null) return { kind: 'top' };
    if (!requestedTurnExists) return { kind: 'top', requestKey: `missing-turn:${requestedTurn}` };
    // The route owns its failed request. Do not have the viewer independently
    // request the same target and display a second failure.
    if (segmentMode && (segmentRead.window?.requestedAnchor !== requestedTurn
      || !segmentRead.window.segments.every((index) => segmentRead.segments.some((segment) => segment.index === index)))) return null;
    if (!requestedTurnVisible) return null;
    const landed = segmentRead.window && segmentRead.window.requestedAnchor !== segmentRead.window.anchorTurn
      ? segmentRead.window.anchorTurn
      : requestedTurn;
    return { kind: 'turn', turnIndex: landed };
  }, [sourcePosition, filteringScope, requestedTurn, requestedTurnExists, requestedTurnVisible, segmentRead.window, segmentRead.segments, segmentMode]);

  const revealRequestedTurn = useCallback(() => {
    if (filteringScope) router.replace(`${pathname}${clearScopeQuery(searchParams)}`);
  }, [filteringScope, pathname, router, searchParams]);

  const clearMissingTurn = useCallback(() => {
    const next = new URLSearchParams(searchParams);
    next.delete(TurnParam);
    const query = next.toString();
    router.replace(`${pathname}${query ? `?${query}` : ''}`);
  }, [pathname, router, searchParams]);

  // Copy-as-Markdown (roadmap 4.7): copies exactly what's shown (focus/scope
  // respected), so it pastes cleanly into an issue/PR/doc. Announce only after
  // the browser confirms that the clipboard write succeeded.
  const copyMarkdown = useCallback(() => {
    const md = turnsToMarkdown(displayTurns ?? transcriptTurns);
    if (!navigator.clipboard) return;
    void navigator.clipboard.writeText(md).then(() => toast.ok('copied as markdown')).catch(() => undefined);
  }, [toast, displayTurns, transcriptTurns]);
  const copyLink = useCallback(() => {
    if (!navigator.clipboard) return;
    void navigator.clipboard.writeText(`${window.location.origin}${transcriptHref(projectHash, sessionId)}`)
      .then(() => toast.ok('copied the link')).catch(() => undefined);
  }, [toast, projectHash, sessionId]);

  // The viewer's built-in share and more menus are off (`showTail={false}`),
  // so the host supplies its own secondary actions in the utility slot. The session's figures (duration,
  // turns, tools, tokens) always show under the title, so nothing here hides
  // or reveals them.
  const moreItems = useMemo<MenuItem[]>(() => [
    { label: 'copy link', icon: LinkIcon, onSelect: copyLink },
  ], [copyLink]);

  // The filters rail opens on request: the page leads with the conversation
  // and its outline, and the rail's collapsed strip keeps the filters a click away.
  const [filtersOpen, setFiltersOpen] = useState(false);

  // The publish bar and its popup. `/share?sessionId=` arrives here with
  // `?publish=open`; closing the popup drops that request from the route so a
  // reload does not reopen it.
  const dropPublishRequest = useCallback(() => {
    const next = new URLSearchParams(searchParams);
    next.delete(PublishParam);
    const query = next.toString();
    router.replace(`${pathname}${query ? `?${query}` : ''}`);
  }, [pathname, router, searchParams]);
  const publishCoverage = frameHasTurns
    ? { loadedSegments: 1, totalSegments: 1 }
    : {
      loadedSegments: segmentRead.segments.length,
      totalSegments: segmentRead.directory?.totalSegments ?? 0,
    };
  const publish = useTranscriptPublish({
    sessionId,
    title: sessionTitle ?? UNTITLED_SESSION_TITLE,
    turns: transcriptTurns,
    revision: detail?.revision ?? '',
    turnCount: detail?.turnCount,
    coverage: publishCoverage,
    loaded: detail != null,
    moreItems,
    openOnArrival: routeQuery.publish,
    onArrivalHandled: dropPublishRequest,
    // A re-index from the popup changes the session, so the page reads it
    // again instead of keeping the old transcript.
    onReindexed: readSessionAgain,
  });

  // Host-derived inputs the package takes as props (it never derives them).
  // Both are POSITIONAL over the rendered list, so they must be computed from
  // the exact list handed to the package — the filtered list while any filter is
  // active — or phase dividers and error/retry markers land on wrong turns.
  const phases = useMemo(
    () => (detail ? detectPhases(displayTurns ?? transcriptTurns) : []),
    [detail, displayTurns, transcriptTurns],
  );
  const annotations = useMemo(
    () => (detail ? annotateTranscript(displayTurns ?? transcriptTurns) : []),
    [detail, displayTurns, transcriptTurns],
  );
  // The ONE wire→view projection (fairtrade's adapter): scope/focus filtering
  // happens on the WIRE turns before cooking, so the composite renders exactly
  // the filtered conversation. Analytics carry the scorecard + personal
  // medians into the cooked scorecard bands.
  const vm = useMemo(() => {
    if (!detail) return null;
    const visibleTurns = displayTurns ?? transcriptTurns;
    const analytics = computeAnalytics(visibleTurns, {
      scorecard: detail.scorecard ?? undefined,
      medians,
    });
    // The flat local read carries the stored title, medians, revision,
    // authorized navigation, and the recorded teammate identity ALONGSIDE the
    // durable detail. The durable payload boundary rejects every read-only
    // field, so the host separates them: only the durable detail reaches
    // `adaptTranscript` as payload, and the navigation travels through the
    // published adapter-options boundary, which cooks it into usable
    // source/parent links. The title, medians, and revision are host-owned: the
    // hero heading and the scorecard consume them, and the durable payload never
    // carries them. The teammate is host-owned too: the stream prelude renders
    // it.
    const {
      relationshipNavigation,
      teammate: _teammate,
      title: _title,
      medians: _medians,
      revision: _revision,
      ...durableDetail
    } = detail;
    const adapterOptions: AdaptTranscriptOptions = { relationshipNavigation };
    // Commits ride in as the legacy-compatible `gitContext.commits` shape, which
    // the adapter cooks into `session.git.commits` — the session-level rows the
    // viewer renders as its header commit count and its checkpoint markers.
    // Everything else on the payload is unchanged.
    const adapted = adaptTranscript(
      { ...durableDetail, turns: visibleTurns, earlierHistory: history.sections ?? durableDetail.earlierHistory, gitContext: toTranscriptGitContext(sessionCommits) },
      undefined,
      analytics,
      adapterOptions,
    );
    // `SessionVM.title` is documented as "render-when-present; else the consumer
    // derives one from the first prompt". Deriving is never right here: the
    // first prompt of a recorded session often opens with harness markup, so
    // the hero rendered that markup as the heading (the
    // "<local-command-caveat>Caveat: ..." heading). The stored title is on the
    // read payload, so the host supplies one ALWAYS: the stored title when there
    // is one, and a plain placeholder when there is not, which keeps the derived
    // fallback from ever running.
    return {
      ...adapted,
      session: { ...adapted.session, title: sessionTitle ?? UNTITLED_SESSION_TITLE },
    };
  }, [detail, displayTurns, medians, transcriptTurns, sessionTitle, relationshipNavigation, sessionCommits, history.sections]);

  // Cooked tool calls by turn index, fed into the graph engine's tool nodes.
  const toolVMsByTurn = useMemo(
    () => new Map((vm?.turns ?? []).map((turn) => [turn.index, turn.toolCalls])),
    [vm],
  );

  // Host-owned reading state for Back: the viewer is controlled from here so a
  // reader who follows a stored context/parent link and returns finds the same
  // selection and query, and the inner scroll offset is replayed. The
  // retained-history disclosure is route-owned, not part of this record: the URL
  // has to carry it for refresh and copied links, so it is restored above.
  // A `?turn=` target owns the one-time scroll through the composite, so the
  // replay stands down rather than moving the reader off the route's target.
  // `transcriptHostRef` is a callback ref for the viewer's host element: that
  // element only exists once the transcript has loaded past its skeleton, and
  // the hook attaches its scroll capture when it mounts.
  const {
    hostRef: transcriptHostRef,
    activeTurn,
    setActiveTurn,
    search,
    setSearch,
  } = useTranscriptReadingState(sessionId, requestedTurn == null);

  const { theme } = useTheme();

  // Project + breadcrumb for the origin-aware trail (Map/Review origin crumb).
  const project = detail?.project ?? projectName;
  const crumb = originCrumb(scope, projectHash);
  // The trail is sessions / {project} / {session} — the path you walked to get
  // here, each crumb being the page it names. `sessions` is Home. The project crumb leads to that
  // project's SESSION LIST, not to the map: the map is capability-gated, so a
  // map crumb is a dead end on a default server and there is no reason to route
  // a reader there from a transcript.
  //
  // The project crumb keeps the project NAME rather than a literal "sessions",
  // because it is the only part of the trail that says which project you are in.
  //
  // Non-viewer fallback states end with the short session ID. The viewer gets
  // only ancestors and appends its own title to the trail.
  //
  // An origin crumb (map · node, changes · branch) is inserted after the root
  // when you arrived from one of those surfaces, so the way back to where you
  // actually were survives alongside the way back to the top.
  const sessionCrumb = (detail?.id ?? sessionId).slice(0, 8);
  const breadcrumb: CrumbItem[] = [
    { label: 'sessions', href: '/' },
    ...(crumb ? [crumb] : []),
    { label: displayProject(project), href: sessionsHref(projectHash) },
    { label: sessionCrumb },
  ];

  if (!detail) {
    // This channel's OWN topic error with nothing loaded must be VISIBLE — an
    // endless skeleton with the error swallowed is how a dead backend hides.
    // A provider-wide socket or frame failure is not this channel's failure: the
    // app-level banner carries it, so the transcript keeps its skeleton.
    if (detailFault) {
      return (
        <div className="asb-page">
          <FeedbackPanel variant="error" title="transcript unavailable">
            {detailFault.message}
          </FeedbackPanel>
          <div className="mt-3">
            <Button variant="secondary" size="sm" onClick={refreshDetail}>try again</Button>
          </div>
        </div>
      );
    }
    // A frame or non-topic refusal on a live socket is not a dead socket: the
    // reader can ask this channel to read again while the banner explains the
    // provider failure. A closed socket is left to the automatic reconnect.
    return (
      <SessionDetailSkeleton
        footer={isRetryableConnectionFault(connectionFault)
          ? <Button variant="secondary" size="sm" onClick={refreshDetail}>try again</Button>
          : undefined}
      />
    );
  }

  // An empty frame used to mean "recorded but not indexed". That is only true
  // when the directory itself has no segments. A session with turns and an
  // empty frame is the normal segmented read, so it must mount the viewer.
  const hostWindowFailures = segmentRead.hostWindowFaults.map((fault) => fault.evidence instanceof TranscriptWindowEvidence && (
    <div role="alert" key={`${fault.evidence.anchor}:${fault.evidence.span}`}>
      <FeedbackPanel variant="empty" title="transcript window unavailable">
        {fault.message}{' '}
        <button type="button" onClick={() => {
          const evidence = fault.evidence;
          if (evidence instanceof TranscriptWindowEvidence) void segmentRead.retryHostWindow(evidence.anchor, evidence.span).catch(() => {});
        }}>{fault.remedy.label}</button>
      </FeedbackPanel>
    </div>
  ));
  const coveringRouteWindow = requestedTurn != null && segmentRead.window?.requestedAnchor === requestedTurn
    && (segmentRead.loading || segmentRead.hostWindowFaults.some((fault) => fault.evidence instanceof TranscriptWindowEvidence && fault.evidence.anchor === requestedTurn));
  const directoryEmpty = segmentRead.directory != null && segmentRead.directory.totalSegments === 0;
  if (!frameHasTurns && detail.turnCount > 0 && directoryEmpty && !segmentRead.loading) {
    return (
      <SessionNotIndexed
        sessionId={sessionId}
        turnCount={detail.turnCount}
        crumbs={breadcrumb}
        onReindexed={() => {
          readSessionAgain();
          segmentRead.reload();
        }}
      />
    );
  }
  if (!frameHasTurns && detail.turnCount > 0 && segmentRead.initialFault && cookedSegments.length === 0) {
    return (
      <div className="asb-page">
        <FeedbackPanel variant="error" title="transcript unavailable">
          {segmentRead.initialFault.message}
        </FeedbackPanel>
        <div className="mt-3">
          <Button variant="secondary" size="sm" onClick={segmentRead.reload}>try again</Button>
        </div>
      </div>
    );
  }
  if (!frameHasTurns && detail.turnCount > 0 && cookedSegments.length === 0) {
    if (segmentRead.hostWindowFaults.length > 0) return <div className="asb-page">{hostWindowFailures}</div>;
    return <SessionDetailSkeleton />;
  }

  // The callbacks the host wires into the composite. `onNavigateRelationship`
  // is invoked by the viewer's source/parent link with the authorized navigation
  // above; the host owns the route it opens and the Back restoration that
  // follows.
  const viewerCallbacks = {
    onCopyLink: copyLink,
    onNavigateRelationship: navigateToRelationship,
  };

  // Host-owned status context contains state the reader needs: the active-scope
  // chip and stale-link status. View controls remain in
  // the shared composite, while copy-as-markdown is a header action below.
  //
  // The recorded teammate identity and the parent transcript link lead the
  // prelude: both describe where this transcript came from, and both are local
  // read evidence the durable payload never carries. A session with neither
  // renders nothing here.
  const teammate = detail.teammate;
  const parentSessionId = detail.parentSessionId;
  const streamPrelude = (
    <div className="flex flex-col gap-3">
      {teammate && (
        <p className="m-0 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[14px] text-ink-2">
          <span data-transcript-teammate="true">
            teammate {teammate.name} on {teammate.team}
          </span>
          {parentSessionId && (
            <Link href={transcriptHref(projectHash, parentSessionId)} className="underline hover:no-underline focus-mono">
              parent transcript
            </Link>
          )}
        </p>
      )}
      {filteringScope && scope.scope && (
        <ScopeChipRow
          label={scopeChipLabel(scope.scope, scope.scopeVal)}
          onClear={clearScope}
        />
      )}
      {segmentRead.window && segmentRead.window.requestedAnchor !== segmentRead.window.anchorTurn && (
        <div role="status">
          <FeedbackPanel variant="empty" title="opened the nearest user turn">
            Turn {segmentRead.window.requestedAnchor} is not a user turn, so the viewer opened turn {segmentRead.window.anchorTurn}.
          </FeedbackPanel>
        </div>
      )}
      {hostWindowFailures}
      {requestedTurn != null && !requestedTurnExists && (
        <div role="alert">
          <FeedbackPanel variant="empty" title="linked turn is no longer available">
            Turn {requestedTurn} is absent from this transcript, so the viewer opened at the top. Remove the stale turn target and copy a fresh link.
            {' '}
            <button type="button" onClick={clearMissingTurn}>remove stale turn target</button>
          </FeedbackPanel>
        </div>
      )}
      {requestedTurn != null && requestedTurnExists && !requestedTurnVisible && (
        <div role="status">
          <FeedbackPanel variant="empty" title="linked turn is hidden by the current view">
            Turn {requestedTurn} exists, but the current scope hides it. Reveal the full transcript to open the linked turn.
            {' '}
            <button type="button" onClick={revealRequestedTurn}>reveal linked turn</button>
          </FeedbackPanel>
        </div>
      )}
      {!history.sections && (
        <div>
          <Button variant="secondary" size="sm" disabled={history.loading} onClick={() => void history.load()}>
            {history.loading ? 'loading earlier history…' : history.error ? 'try loading earlier history again' : 'show earlier history'}
          </Button>
          {history.loading && <p role="status">loading the session to read earlier history; this may take time.</p>}
          {history.error && <p role="alert">{history.error}</p>}
        </div>
      )}
      {history.sections && history.sections.length === 0 && (
        <p role="status">the session read did not return any earlier history sections.</p>
      )}
      {history.sections && routeQuery.earlierHistoryOpen.filter((id) => !vm?.earlierHistory?.some((section) => section.id === id)).map((id) => (
        <p role="status" key={id}>earlier history section {id} was not returned by this session read.</p>
      ))}
    </div>
  );

  // The primary publish action and its status remain in the header.
  const headerActions = publish.bar;
  const utilityActions = (
    <>
      <button type="button" className="btn btn-ghost btn-sm" onClick={copyMarkdown} aria-label="copy transcript">
        <Copy size={14} aria-hidden="true" />
      </button>
      {publish.utilities}
    </>
  );

  return (
    <>
      {/* The shared viewport shell budgets the sidebar and offline notice. */}
      <div
        ref={transcriptHostRef}
        data-tour="transcript-view"
        className={[
          'flex h-full min-h-0 flex-col',
          activeTab === 'highlights' ? '' : 'txn-hints-hidden',
        ]
          .filter(Boolean)
          .join(' ')}
      >
        {detailFault && (
          <div>
            <FeedbackPanel variant="error" title="transcript update unavailable">
              {detailFault.message}
              {' '}
              <Button variant="secondary" size="sm" onClick={refreshDetail}>try again</Button>
            </FeedbackPanel>
          </div>
        )}
        <div className="flex-1 min-h-0" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
          <TranscriptViewer
            headingLevel={1}
            viewModel={vm!}
            filters={filters}
            onFiltersChange={changeFilters}
            attachmentUrl={attachmentUrl}
            theme={theme}
            activeTab={activeTab}
            onTabChange={setActiveTab}
            rightRailOpen={filtersOpen}
            onRightRailOpenChange={setFiltersOpen}
            // Local capabilities: labelling is supported (via renderTurnActions);
            // contribute / visibility / edit / export are village-only or absent.
            capabilities={{
              canEdit: false,
              canLabel: entryTypes.length > 0,
              canContribute: false,
              canChangeVisibility: false,
              canExport: false,
            }}
            callbacks={viewerCallbacks}
            directory={segmentMode ? segmentRead.directory ?? undefined : undefined}
            segments={segmentMode ? cookedSegments : undefined}
            // A route-owned window is covered by the host. Exposing its
            // incomplete descriptor makes the viewer start a second read.
            window={segmentMode && !coveringRouteWindow ? segmentRead.window ?? undefined : undefined}
            onLoadSegment={segmentMode ? segmentRead.loadSegment : undefined}
            onLoadWindow={segmentMode ? segmentRead.loadWindow : undefined}
            // Fairtrade owns the single per-turn truncation notice.
            // Host-owned reading state. The earlier-history disclosure is
            // controlled by the route, so Back, a reload, and a copied link all
            // restore exactly the sections the reader had open. The selected turn
            // and the search query come from the per-session record, so a reader
            // who follows a stored link and returns finds what they left.
            earlierHistoryOpen={earlierHistoryOpen}
            onEarlierHistoryOpenChange={setEarlierHistoryOpen}
            activeTurn={requestedTurn == null ? activeTurn : undefined}
            onActiveTurnChange={setActiveTurn}
            search={search}
            onSearchChange={setSearch}
            // Origin-aware host trail through the app router.
            breadcrumbContext={breadcrumb.slice(0, -1)}
            LinkComponent={Link}
            initialPosition={initialPosition}
            // Per-turn copied anchors are full permalinks that keep the live
            // scope/origin params (replacing only `turn`), so a copied link
            // stays inside the scoped "room" — the pre-composite link shape.
            anchorHref={(turnIndex) => {
              const params = new URLSearchParams(searchParams);
              params.set(TurnParam, String(turnIndex));
              const base = transcriptHref(projectHash, detail.id);
              return `${base}${params.toString() ? `?${params.toString()}` : ''}`;
            }}
            streamPrelude={streamPrelude}
            headerActions={headerActions}
            utilityActions={utilityActions}
            // Older servers expose only display-only legacy rows; they cannot
            // supply a source action without a real locator.
            pullRequests={
              unverifiedPullRequests !== undefined ? (
                <UnverifiedPullRequests pullRequests={unverifiedPullRequests} onSourceSelect={selectSource} />
              ) : pullRequests.length > 0 ? (
                <DetectedPullRequests pullRequests={pullRequests} />
              ) : undefined
            }
            // The page owns the header's actions: the viewer's own share and
            // more menus and its outcome chip are off, and the tab strip carries
            // the search trigger.
            showTail={false}
            showOutcome={false}
            showSearchTrigger
            // The footer's shortcut hint and position counter stay available,
            // as they were on the classic surface; the wrapper still hides the
            // hint outside the highlights tab.
            footer={{ hints: true, progress: true }}
            // The graph toggle mounts fairtrade's @xyflow engine (`/graph`), which
            // owns graph topology, pan, and zoom while Fairtrade owns visuals.
            graphSlot={() => (
              <TrajectoryGraph
                turns={displayTurns ?? transcriptTurns}
                toolVMsByTurn={toolVMsByTurn}
                filteredTurns={displayTurns ?? transcriptTurns}
                phases={phases}
                annotations={annotations}
                searchMatches={[]}
                provider={detail.harness}
              />
            )}
            // Peasant's TYPED label model (annotation-type registry): the
            // restored outcome+flag modal is backed by the real
            // quality.turn_outcome/quality.turn_flag types, plus a
            // secondary "more labels" picker for the rest of the registry
            // (custom free text, system classifiers) — saved chips + both
            // popovers are host-owned, not the composite's built-in label.
            renderTurnActions={(turn) => (
              <span className="inline-flex items-center gap-1.5">
                {(labelsByEntry.get(turn.index) ?? []).map((label) => (
                  <span key={label.id || `${label.typeId}:${label.value}`} className="chip" title={label.typeName}>
                    {label.value}
                  </span>
                ))}
                {entryTypes.length > 0 && (
                  <TurnLabelPopover
                    sessionId={sessionId}
                    entryIndex={turn.index}
                    types={entryTypes}
                    savedLabels={labelsByEntry.get(turn.index)}
                    onSaved={addLabel}
                  />
                )}
              </span>
            )}
          />
        </div>
      </div>
      {/* The publish popup sits beside the viewer, outside its header. */}
      {publish.dialog}
    </>
  );
}

/**
 * Minimal breadcrumb for adapter-owned states (the change-scope empty state).
 * The package renders its own breadcrumb in the hero; this exists only where
 * the package is skipped, so the origin crumb's way back is never lost.
 */
function CrumbTrail({ items }: { items: CrumbItem[] }) {
  return (
    <nav
      aria-label="Breadcrumb"
      className="flex flex-wrap items-center gap-1.5 text-[12px] text-ink-3"
    >
      {items.map((item, i) => (
        <Fragment key={`${item.label}-${i}`}>
          {i > 0 && (
            <span aria-hidden className="text-ink-4">
              /
            </span>
          )}
          {item.href ? (
            <Link
              href={item.href}
              className="hover:text-ink hover:underline focus-mono cursor-pointer transition-colors"
            >
              {item.label}
            </Link>
          ) : (
            <span className="text-ink">{item.label}</span>
          )}
        </Fragment>
      ))}
    </nav>
  );
}

/** Square, font-mono chip naming the active scope, with an "x" to clear it. */
function ScopeChipRow({ label, onClear }: { label: string; onClear: () => void }) {
  return (
    <div className="flex min-w-0 items-center gap-2">
      {/* "Filtered" (plain word) over "Scope" (jargon): the chip text already
          spells out the filter in a sentence; the eyebrow just groups it. */}
      <span
        className="v2-eyebrow shrink-0"
        title="This page is showing a slice of the conversation, not the whole thing"
      >
        filtered
      </span>
      <span className="inline-flex min-w-0 items-center gap-1.5 border border-rule px-2 py-1 font-mono text-[11px] leading-none text-ink">
        {/* Truncate long file-scope paths so the chip never blows out the row. */}
        <span className="min-w-0 truncate" title={label} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
          {label}
        </span>
        <button
          type="button"
          aria-label="Clear scope"
          onClick={onClear}
          className="shrink-0 text-ink-4 hover:text-ink focus-mono cursor-pointer transition-colors"
        >
          <X size={11} strokeWidth={1.75} />
        </button>
      </span>
    </div>
  );
}

function SessionDetailSkeleton({ footer }: { footer?: React.ReactNode }) {
  return (
    <div className="asb-page">
      {/* Header block: breadcrumb + title + subtitle stand-ins. */}
      <Skeleton avatar={false} lines={3} label="Loading session header" />
      {/* Transcript body stand-in: an avatar row plus a run of content lines. */}
      <Skeleton lines={10} label="Loading transcript" />
      {footer && <div className="mt-3">{footer}</div>}
    </div>
  );
}
