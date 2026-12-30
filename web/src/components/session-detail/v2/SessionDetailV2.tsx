'use client';

import { Children, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { Copy, Download, Link as LinkIcon, X } from 'lucide-react';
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
  usePositionedTranscript,
  PositionedLanding,
  PositionedReadFailureKind,
  PositionedReadStatus,
  TranscriptTab,
  TurnContentState,
  type AdaptTranscriptOptions,
  type CommitVM,
  type SegmentVM,
  type SubagentChildDetailVM,
  type ToolCallVM,
  type TranscriptInitialPosition,
  type TranscriptNotes,
  type TranscriptScrollHandle,
  type TranscriptViewModel,
  type WholeDocument,
} from '@peasant-labs/fairtrade/ui';
import { Role, type TurnOutlineSubagentStub, type UnverifiedPullRequestSource } from '@peasant-labs/schema';
import { useTheme } from '@/hooks/useTheme';
import { useSessionExtras } from '@/hooks/useSessionExtras';
import { useUsualComparison } from '@/hooks/useUsualComparison';
import { Button, FeedbackPanel, Skeleton, type MenuItem } from '@/lib/ft-ui';
import { useChannel } from '@/contexts/WebSocketContext';
import { isRetryableConnectionFault } from '@/lib/faults';
import { subscribe } from '@/types/messages';
import type {
  SessionDetailPayload,
  SessionDetailReadPayload,
  SessionRelationshipNavigation,
  TurnDetail,
} from '@/types/messages';
import { detectPhases } from '@/lib/insights';
import { displayProject } from '@/lib/quality/utils';
import { sessionsHref, transcriptHref, EarlierHistoryParam, PublishParam, TranscriptScope, type ProjectHash, type TranscriptRouteQuery } from '@/lib/navigation/projectRoutes';
import { useEntryLabels } from './lib/useEntryLabels';
import { useSessionNotes } from './lib/useSessionNotes';
import { useWholeSession } from './lib/useWholeSession';
import { COPY_REFUSED, copyTextOnceRead } from './lib/copyTextOnceRead';
import FlowGraph from './FlowGraph';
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
import { peasantPositionedTarget, peasantPositionedTransport, type PositionedInitialRead } from './lib/positionedTransport';
import { useRecordedSource } from './lib/useRecordedSource';
import { useSessionChildren } from './lib/useSessionChildren';
import { downloadSessionJson } from './lib/downloadSessionJson';
import { TurnLabelPopover } from './canvas/TurnLabelPopover';
import { useTranscriptPublish } from './publish/useTranscriptPublish';
import { SessionNotFound } from './SessionNotFound';
import { SessionNotIndexed } from './SessionNotIndexed';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { closed } from '@peasant-labs/fairtrade/closed-value';
import { ArtifactIdentityRole, formatAdapterVersion, formatArtifactIdentity, listedOwner } from '@/lib/identity/artifactIdentity';
import { FaultText, ServerText } from '@/components/ServerText';

/**
 * The heading shown for a session that has no generated title yet. The hero
 * always receives a title, because the alternative — letting the viewer derive
 * one from the first prompt — puts recorded harness markup in the heading.
 */
export const UNTITLED_SESSION_TITLE = 'Untitled session';

/** The test ids the transcript prelude identity lines render. */
export const SessionDetailTestId = Object.freeze({
  Owner: closed('session-owner', 'session-owner'),
  AdapterVersion: closed('session-adapter-version', 'session-adapter-version'),
} as const);

/** What the page says when "copy as markdown" copied nothing. */
const COPY_UNREAD = 'could not read the whole session, so nothing was copied. try again.';

/** What the page says when the call that recorded a pull request can't be opened. */
const SOURCE_NOT_FOUND = "couldn't open the place it was recorded. try again.";

/** Shared button/menu labels for the copy, progressive subagent paging and JSON download. */
export const SESSION_DETAIL_ACTIONS = Object.freeze({
  CopyMarkdown: 'copy as markdown',
  DownloadJson: 'download json',
  LoadMoreSubagents: 'load more subagents',
} as const);

interface SessionDetailV2Props {
  sessionId: string;
  projectHash: ProjectHash;
  projectName: string;
  routeQuery: TranscriptRouteQuery;
  initialRead?: PositionedInitialRead | null;
  onPositionedMount?: (sessionId: string) => void;
}

/**
 * The mounted `session_detail` payload: the durable validated detail with the
 * local read's additive metadata at the JSON root: the stored title, the
 * personal medians at the store revision, that revision, the authorized
 * relationship navigation, and the recorded teammate identity.
 */
type SessionDetailWire = SessionDetailPayload &
  Pick<
    SessionDetailReadPayload,
    'title' | 'medians' | 'revision' | 'relationshipNavigation' | 'teammate' | 'owner' | 'adapterVersion'
  > & {
    childSessionCount?: number;
  };

type ScorecardMedians = {
  retryShare?: number;
  specQualityScore?: number;
  withinSessionReverts?: number;
};

type EarlierHistoryOpen = Record<string, boolean>;

const FILTER_INTENT_KEY = 'peasant.transcript.filter-intent';
type TranscriptFilters = NonNullable<React.ComponentProps<typeof TranscriptViewer>['filters']>;
type PositionedViewerSpread = Omit<
  ReturnType<typeof usePositionedTranscript>['viewerProps'],
  'viewModel' | 'initialPosition' | 'earlierHistoryOpen' | 'onEarlierHistoryOpenChange' | 'onActiveTurnChange'
>;

function readTranscriptFilters(): TranscriptFilters {
  try {
    const stored = window.localStorage.getItem(FILTER_INTENT_KEY);
    return applyFilterIntent(DEFAULT_TRANSCRIPT_FILTERS, stored ? JSON.parse(stored) : undefined);
  } catch {
    return applyFilterIntent(DEFAULT_TRANSCRIPT_FILTERS, undefined);
  }
}

function segmentList(
  segments: SegmentVM[] | Map<number, SegmentVM> | Record<number, SegmentVM> | undefined,
): SegmentVM[] {
  if (!segments) return [];
  if (Array.isArray(segments)) return segments;
  if (segments instanceof Map) return [...segments.values()];
  return Object.values(segments);
}

interface SessionCookInput {
  detail: SessionDetailWire;
  turns: TurnDetail[];
  medians: ScorecardMedians | undefined;
  commits: SharedSessionState['sessionCommits'];
  title: string | undefined;
}

/** Cooks a stored session with its turns into the model the viewer reads. */
function cookSession({ detail, turns, medians, commits, title }: SessionCookInput): TranscriptViewModel {
  const analytics = computeAnalytics(turns, {
    scorecard: detail.scorecard ?? undefined,
    medians,
  });
  const {
    relationshipNavigation,
    teammate: _teammate,
    owner: _owner,
    adapterVersion: _adapterVersion,
    title: _title,
    medians: _medians,
    revision: _revision,
    ...durableDetail
  } = detail;
  const adapterOptions: AdaptTranscriptOptions = { relationshipNavigation };
  const adapted = adaptTranscript(
    { ...durableDetail, turns, gitContext: toTranscriptGitContext(commits) },
    undefined,
    analytics,
    adapterOptions,
  );
  return {
    ...adapted,
    session: { ...adapted.session, title: title ?? UNTITLED_SESSION_TITLE },
  };
}

/**
 * Cooks the rows that say where a session came from. The positioned read knows
 * only turns, so these come from the session's header. The header states its
 * earlier history without turns, which the adapter refuses, so only the fields
 * the rows need are passed on.
 */
function cookRelationshipRows(detail: SessionDetailWire): TranscriptViewModel['relationships'] {
  if (!detail.relationships?.length) return [];
  return adaptTranscript(
    {
      id: detail.id,
      harness: detail.harness,
      project: detail.project,
      startTime: detail.startTime,
      endTime: detail.endTime,
      durationMins: detail.durationMins,
      totalTokens: detail.totalTokens,
      tokensIn: detail.tokensIn,
      tokensOut: detail.tokensOut,
      turnCount: detail.turnCount,
      toolCallCount: detail.toolCallCount,
      relationships: detail.relationships,
      turns: [],
    },
    undefined,
    undefined,
    { relationshipNavigation: detail.relationshipNavigation },
  ).relationships;
}

const attachmentUrl = (ref: string) => `/api/v1/attachments/${encodeURIComponent(ref)}`;

/**
 * Renders Fairtrade's drop-in `TranscriptViewer` composite. Production sessions
 * use Fairtrade's `usePositionedTranscript` over Peasant's v=2 positioned
 * transport (parallel outline + segment 0 first paint, 24-segment bounded
 * residency, `TranscriptScrollHandle` for `?turn=N`, and fork-only
 * `partition=history` loading). Legacy inline frames with embedded turns render
 * directly through `adaptTranscript`.
 */
export function SessionDetailV2(props: SessionDetailV2Props) {
  return (
    <Suspense fallback={<SessionDetailSkeleton />}>
      <ToastProvider placement="top-right" max={1} duration={1800}>
        <SessionDetailV2Inner {...props} />
      </ToastProvider>
    </Suspense>
  );
}

interface SharedSessionState {
  sessionId: string;
  projectHash: ProjectHash;
  projectName: string;
  routeQuery: TranscriptRouteQuery;
  initialRead?: PositionedInitialRead | null;
  onPositionedMount?: (sessionId: string) => void;
  detail: SessionDetailWire | null;
  turns: TurnDetail[];
  detailFault: ReturnType<typeof useChannel<SessionDetailWire>>['channelFault'];
  connectionFault: ReturnType<typeof useChannel<SessionDetailWire>>['connectionFault'];
  refreshDetail: () => void;
  sessionCommits: ReturnType<typeof useSessionExtras>['commits'];
  pullRequests: ReturnType<typeof useSessionExtras>['pullRequests'];
  filters: TranscriptFilters;
  changeFilters: (next: TranscriptFilters) => void;
  activeTab: TranscriptTab;
  setActiveTab: (tab: TranscriptTab) => void;
  filtersOpen: boolean;
  setFiltersOpen: (open: boolean) => void;
  entryTypes: ReturnType<typeof useEntryLabels>['entryTypes'];
  labelsByEntry: ReturnType<typeof useEntryLabels>['labelsByEntry'];
  addLabel: ReturnType<typeof useEntryLabels>['addLabel'];
  notes: TranscriptNotes;
  medians: ScorecardMedians | undefined;
  sessionTitle: string | undefined;
  breadcrumb: CrumbItem[];
  navigateToRelationship: (entry: SessionRelationshipNavigation) => void;
  copyLink: () => void;
  downloadJson: () => void;
  downloadingJson: boolean;
  /** The header menu's items. Each reader copies the turns it holds. */
  moreItems: (copyMarkdown: () => void) => MenuItem[];
  dropPublishRequest: () => void;
  theme: ReturnType<typeof useTheme>['theme'];
  transcriptHostRef: (el: HTMLElement | null) => void;
  activeTurn: number | undefined;
  setActiveTurn: (turn: number | undefined) => void;
  search: string;
  setSearch: (query: string) => void;
}

function SessionDetailV2Inner({ sessionId, projectHash, projectName, routeQuery, initialRead, onPositionedMount }: SessionDetailV2Props) {
  const toast = useToast();
  const [filters, setFilters] = useState<TranscriptFilters>(readTranscriptFilters);
  const changeFilters = useCallback((next: TranscriptFilters) => {
    try {
      if (next === DEFAULT_TRANSCRIPT_FILTERS) {
        window.localStorage.removeItem(FILTER_INTENT_KEY);
      } else if (next.categories?.system !== filters.categories?.system) {
        const intent = encodeFilterIntent(next);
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
  const { commits: sessionCommits, pullRequests } = useSessionExtras(sessionId);

  const searchParams = useSearchParams();
  const pathname = usePathname();
  const router = useRouter();
  const { theme } = useTheme();
  const [activeTab, setActiveTab] = useState<TranscriptTab>(TranscriptTab.Trace);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const { entryTypes, labelsByEntry, addLabel, annotations, reloadAnnotations } = useEntryLabels(sessionId);
  const notes = useSessionNotes({ sessionId, projectHash, annotations, reload: reloadAnnotations });
  const requestedTurn = routeQuery.turn;

  const {
    hostRef: transcriptHostRef,
    activeTurn,
    setActiveTurn,
    search,
    setSearch,
  } = useTranscriptReadingState(sessionId, requestedTurn == null);

  const navigateToRelationship = useCallback(
    (entry: SessionRelationshipNavigation) => {
      const href = relationshipLinkHref(projectHash, entry);
      if (!href) return;
      router.push(href);
    },
    [router, projectHash],
  );

  const medians = useMemo<ScorecardMedians | undefined>(() => {
    const read = detail?.medians;
    if (!read) return undefined;
    const normalized: ScorecardMedians = {};
    if (typeof read.retryShare === 'number') normalized.retryShare = read.retryShare;
    if (typeof read.specQualityScore === 'number') normalized.specQualityScore = read.specQualityScore;
    if (typeof read.withinSessionReverts === 'number') normalized.withinSessionReverts = read.withinSessionReverts;
    return Object.keys(normalized).length > 0 ? normalized : undefined;
  }, [detail?.revision, detail?.medians]);

  const sessionTitle = useMemo(() => {
    const clean = detail?.title ? cleanSessionTitle(detail.title) : '';
    return clean ? clean : undefined;
  }, [detail?.title]);

  const copyLink = useCallback(() => {
    if (!navigator.clipboard) return;
    void navigator.clipboard.writeText(`${window.location.origin}${transcriptHref(projectHash, sessionId)}`)
      .then(() => toast.ok('copied the link')).catch(() => undefined);
  }, [toast, projectHash, sessionId]);

  const [downloadingJson, setDownloadingJson] = useState(false);
  const downloadControllerRef = useRef<AbortController | null>(null);
  const downloadEpochRef = useRef(0);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      downloadEpochRef.current += 1;
      downloadControllerRef.current?.abort();
      downloadControllerRef.current = null;
    };
  }, []);
  useEffect(() => {
    downloadEpochRef.current += 1;
    downloadControllerRef.current?.abort();
    downloadControllerRef.current = null;
    setDownloadingJson(false);
  }, [sessionId]);

  const expectedRevision = detail?.revision ?? '';
  const downloadJson = useCallback(() => {
    downloadControllerRef.current?.abort();
    const controller = new AbortController();
    downloadControllerRef.current = controller;
    downloadEpochRef.current += 1;
    const epochToken = downloadEpochRef.current;
    setDownloadingJson(true);

    void downloadSessionJson(
      { sessionId, expectedRevision },
      {
        signal: controller.signal,
        isCurrent: () => mountedRef.current && downloadEpochRef.current === epochToken,
      },
    )
      .then((result) => {
        if (!mountedRef.current || downloadEpochRef.current !== epochToken) return;
        if (result.status === 'saved') {
          toast.ok(`downloaded ${result.fileName}`);
        }
      })
      .catch((error: unknown) => {
        if (!mountedRef.current || downloadEpochRef.current !== epochToken) return;
        toast.err(error instanceof Error ? <ServerText>{error.message}</ServerText> : 'could not download session json');
      })
      .finally(() => {
        if (downloadControllerRef.current === controller) {
          downloadControllerRef.current = null;
        }
        if (mountedRef.current && downloadEpochRef.current === epochToken) {
          setDownloadingJson(false);
        }
      });
  }, [sessionId, expectedRevision, toast]);

  const moreItems = useCallback((copyMarkdown: () => void): MenuItem[] => [
    { label: 'copy link', icon: LinkIcon, onSelect: copyLink },
    { label: SESSION_DETAIL_ACTIONS.CopyMarkdown, icon: Copy, onSelect: copyMarkdown },
    { label: SESSION_DETAIL_ACTIONS.DownloadJson, icon: Download, onSelect: downloadJson, disabled: downloadingJson },
  ], [copyLink, downloadJson, downloadingJson]);

  const dropPublishRequest = useCallback(() => {
    const next = new URLSearchParams(searchParams);
    next.delete(PublishParam);
    const query = next.toString();
    router.replace(`${pathname}${query ? `?${query}` : ''}`);
  }, [pathname, router, searchParams]);

  const project = detail?.project ?? projectName;
  const crumb = originCrumb(routeQuery, projectHash);
  const sessionCrumb = (detail?.id ?? sessionId).slice(0, 8);
  const breadcrumb: CrumbItem[] = [
    { label: 'sessions', href: '/' },
    ...(crumb ? [crumb] : []),
    { label: displayProject(project), href: sessionsHref(projectHash) },
    { label: sessionCrumb },
  ];

  const shared: SharedSessionState = {
    sessionId,
    projectHash,
    projectName,
    routeQuery,
    initialRead,
    onPositionedMount,
    detail: detail ?? null,
    turns,
    detailFault,
    connectionFault,
    refreshDetail,
    sessionCommits,
    pullRequests,
    filters,
    changeFilters,
    activeTab,
    setActiveTab,
    filtersOpen,
    setFiltersOpen,
    entryTypes,
    labelsByEntry,
    addLabel,
    notes,
    medians,
    sessionTitle,
    breadcrumb,
    navigateToRelationship,
    copyLink,
    downloadJson,
    downloadingJson,
    moreItems,
    dropPublishRequest,
    theme,
    transcriptHostRef,
    activeTurn,
    setActiveTurn,
    search,
    setSearch,
  };

  const useInline = detail != null && (turns.length > 0 || detail.turnCount === 0);
  if (useInline) {
    return <SessionDetailV2Inline {...shared} detail={detail} />;
  }
  return <SessionDetailV2Positioned {...shared} />;
}

/**
 * The transcript prelude's projected identity lines: the session owner and
 * the producer adapter version, each only when the read projected it. There
 * is no session author line: the read carries no author field, and neither
 * the harness nor the session origin names one.
 */
function sessionIdentityLines(detail: SessionDetailWire | null | undefined): React.ReactNode {
  const ownerText = formatArtifactIdentity(ArtifactIdentityRole.Owner, listedOwner(detail?.owner));
  const adapterText = formatAdapterVersion(detail?.adapterVersion);
  if (ownerText === null && adapterText === null) return null;
  return (
    <p className="m-0 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[14px] text-ink-2">
      {ownerText && (
        <span data-testid={SessionDetailTestId.Owner.wire} data-owner={ownerText}>
          {ownerText}
        </span>
      )}
      {adapterText && (
        <span data-testid={SessionDetailTestId.AdapterVersion.wire} className="tabular-nums">
          {adapterText}
        </span>
      )}
    </p>
  );
}

/** Says that the page leaves out records peasant kept but cannot show, and hands over the file that has them. */
function PartialRecordsNote({ onDownload, downloading }: { onDownload: () => void; downloading: boolean }) {
  return (
    <div role="status" className="flex flex-wrap items-center gap-2 font-mono text-[14px] text-ink-2" data-partial-evidence-notice="true">
      <span>some records of this session are not shown here.</span>
      <Button variant="secondary" size="sm" onClick={onDownload} disabled={downloading}>
        {SESSION_DETAIL_ACTIONS.DownloadJson}
      </Button>
    </div>
  );
}

/** The transcript's scroller around what an event hit, if it hit something in there. */
function streamAt(target: EventTarget): Element | null {
  return target instanceof Element ? target.closest('.txn-stream') : null;
}

/** A turn, or the scroller itself with its scrollbar: not a button that stands above the turns, like the one that reads a part again. */
function isReadingAt(target: EventTarget): boolean {
  const stream = streamAt(target);
  return stream !== null && target instanceof Element && (target === stream || target.closest('article[data-turn]') !== null);
}

/** Says that a link names a turn this transcript doesn't have, and takes it out of the address. */
function MissingTurnNote({ turn }: { turn: number }) {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const removeTurn = () => {
    const next = new URLSearchParams(searchParams);
    next.delete(TurnParam);
    const query = next.toString();
    router.replace(`${pathname}${query ? `?${query}` : ''}`);
  };
  return (
    <div role="alert">
      <FeedbackPanel variant="empty" title="that turn isn't here">
        this session has no turn {turn}, so it opened at the top.
        <span className="mt-3 block">
          <Button variant="secondary" size="sm" onClick={removeTurn}>clear the link</Button>
        </span>
      </FeedbackPanel>
    </div>
  );
}

/**
 * What stands above the first turn. The viewer gives anything it is handed a
 * margin of its own, so a session with nothing to say there hands over nothing
 * and the conversation starts right under the header.
 */
function streamPreludeOf(...blocks: React.ReactNode[]): React.ReactNode {
  const shown = Children.toArray(blocks);
  return shown.length === 0 ? null : <div className="flex flex-col gap-3">{shown}</div>;
}

/**
 * Progressive v=2 positioned reader: mounts Fairtrade's `usePositionedTranscript`
 * immediately at t=0 with parallel outline + segment 0 reads, bounded 24-segment
 * residency, `TranscriptScrollHandle` for `?turn=N`, and fork-only
 * `partition=history` loading. Carries zero `?scope=` support and never fetches
 * `GET /api/v1/sessions/{id}`.
 */
function SessionDetailV2Positioned(props: SharedSessionState) {
  const {
    sessionId,
    projectHash,
    projectName,
    routeQuery,
    initialRead,
    onPositionedMount,
    detail,
    detailFault,
    connectionFault,
    refreshDetail,
    sessionCommits,
    activeTab,
    setActiveTab,
    sessionTitle,
    breadcrumb,
    downloadJson,
    downloadingJson,
    moreItems,
    dropPublishRequest,
    setActiveTurn,
  } = props;

  const toast = useToast();
  const router = useRouter();
  const requestedTurn = routeQuery.turn;

  const initialReadRef = useRef(initialRead);
  useEffect(() => {
    onPositionedMount?.(sessionId);
  }, [onPositionedMount, sessionId]);

  const [seenEmptyDirectoryFor, setSeenEmptyDirectoryFor] = useState<string | null>(null);
  const [rowSubagentStubsState, setRowSubagentStubsState] = useState<{
    sessionId: string;
    stubs: ReadonlyMap<number, TurnOutlineSubagentStub[]>;
  } | null>(null);
  const mergeRowSubagentStubs = useCallback(
    (incoming: ReadonlyMap<number, TurnOutlineSubagentStub[]>) => {
      if (incoming.size === 0) return;
      setRowSubagentStubsState((prev) => {
        const sameSession = prev?.sessionId === sessionId;
        const base = sameSession ? new Map(prev.stubs) : new Map<number, TurnOutlineSubagentStub[]>();
        let changed = !sameSession;
        for (const [pos, stubs] of incoming.entries()) {
          const existing = base.get(pos);
          if (
            !existing
            || existing.length !== stubs.length
            || existing.some((stub, i) => stub.subagentSessionId !== stubs[i]?.subagentSessionId)
          ) {
            base.set(pos, stubs);
            changed = true;
          }
        }
        return changed ? { sessionId, stubs: base } : prev;
      });
    },
    [sessionId],
  );
  const transport = useMemo(
    () => peasantPositionedTransport(sessionId, {
      initialRead: initialReadRef.current,
      onEmptyDirectory: () => setSeenEmptyDirectoryFor(sessionId),
      onRowSubagentStubs: mergeRowSubagentStubs,
    }),
    [mergeRowSubagentStubs, sessionId],
  );
  const target = useMemo(() => peasantPositionedTarget(sessionId, requestedTurn), [sessionId, requestedTurn]);

  const sessionMeta = useMemo(() => {
    const meta: Record<string, unknown> = {
      id: detail?.id ?? sessionId,
      title: sessionTitle ?? UNTITLED_SESSION_TITLE,
      project: detail?.project ?? projectName,
    };
    if (detail) {
      if (detail.harness) meta.harness = detail.harness;
      if (detail.model) meta.model = detail.model;
      if (detail.startTime) meta.startTime = detail.startTime;
      if (detail.endTime) meta.endTime = detail.endTime;
      if (detail.durationMins !== undefined) meta.durationMins = detail.durationMins;
      if (detail.totalTokens !== undefined) meta.totalTokens = detail.totalTokens;
      if (detail.tokensIn !== undefined) meta.tokensIn = detail.tokensIn;
      if (detail.tokensOut !== undefined) meta.tokensOut = detail.tokensOut;
      if (detail.turnCount !== undefined) meta.turnCount = detail.turnCount;
      if (detail.conversationTurnCount !== undefined) meta.conversationTurnCount = detail.conversationTurnCount;
      if (detail.toolCallCount !== undefined) meta.toolCallCount = detail.toolCallCount;
      if (detail.gitBranch) meta.gitBranch = detail.gitBranch;
      if (detail.gitRemote) meta.gitRemote = detail.gitRemote;
      if (detail.workingDirectory) meta.workingDirectory = detail.workingDirectory;
    }
    return meta;
  }, [detail, sessionId, sessionTitle, projectName]);

  const positioned = usePositionedTranscript({
    transport,
    target,
    landing: PositionedLanding.Exact,
    session: sessionMeta,
  });

  const scrollHandleRef = useRef<TranscriptScrollHandle | null>(null);
  const loadedSegments = useMemo(
    () => segmentList(positioned.viewerProps.segments),
    [positioned.viewerProps.segments],
  );
  const loadedSegmentCount = loadedSegments.length;
  const positionedStatus = positioned.viewerProps.positionedRead?.status;
  const positionedFailure = positioned.viewerProps.positionedRead?.failure ?? null;
  // Until the answer for a new link is here, the reader still holds the one for the link before it.
  const answered = positioned.controls.landing;
  const landing = requestedTurn != null && answered?.requestedAnchor === requestedTurn ? answered : undefined;
  // The server answered for this turn and found no row that shows it.
  const linkedTurnMissing = requestedTurn != null && landing !== undefined && landing.requestedPosition === undefined;
  const linkKey = `${sessionId}:${requestedTurn}`;
  // The link whose turn the reader's own filters hide: it opens at the user turn before it.
  const [hiddenLinkKey, setHiddenLinkKey] = useState<string | null>(null);
  // The link the reader has moved on from: nothing takes them back to it.
  const [movedLinkKey, setMovedLinkKey] = useState<string | null>(null);
  // Leaving the link forgets both, so that opening it again starts afresh.
  useEffect(() => () => {
    setHiddenLinkKey(null);
    setMovedLinkKey(null);
  }, [linkKey]);
  const landingPosition = hiddenLinkKey === linkKey ? landing?.anchorPosition : landing?.position;
  // A row without its content yet is drawn on its own whatever the turn holds and the filters hide,
  // so where the turn ends up is known only once the content is here.
  const landingTurn = useMemo(
    () => loadedSegments.flatMap((segment) => segment.turns)
      .find((turn) => turn.position === landingPosition && turn.contentState !== TurnContentState.Loading),
    [loadedSegments, landingPosition],
  );
  // A part that arrives above the linked turn pushes it down, and so does the line that says how much is
  // loaded, so the viewer lands on it again. It first corrects the scroll for that line: the new landing
  // is asked for after that, and before the browser paints.
  const partsAbove = landingTurn ? loadedSegments.findIndex((segment) => segment.turns.includes(landingTurn)) : 0;
  const above = `${partsAbove}:${positionedStatus}`;
  const [landedBelow, setLandedBelow] = useState(above);
  useLayoutEffect(() => setLandedBelow(above), [above]);

  // The viewer lands on the linked turn itself. The page only looks, once, whether that turn is there:
  // its content arrives in the same pass that draws it, so one that is missing then is one the reader's
  // filters hide. Not so for a hidden system turn, which the viewer shows by itself.
  const landingSeenRef = useRef<string | null>(null);
  const landingAnchor = landing?.anchorPosition;
  useEffect(() => {
    if (requestedTurn == null) landingSeenRef.current = null;
    const handle = scrollHandleRef.current;
    // a turn that isn't here opens the top, and there is nothing to look for
    if (linkedTurnMissing) landingSeenRef.current = linkKey;
    if (requestedTurn == null || !landingTurn || !handle || landingSeenRef.current === linkKey) return;
    if (handle.getRowOffset(landingTurn.index) !== undefined || landingTurn.role === Role.System) {
      landingSeenRef.current = linkKey;
    } else if (landingAnchor !== undefined && handle.getRowOffset(landingAnchor) !== undefined) {
      landingSeenRef.current = linkKey;
      setHiddenLinkKey(linkKey);
    }
  }, [linkKey, requestedTurn, linkedTurnMissing, landingTurn, landingAnchor, loadedSegmentCount, activeTab]);
  const leaveLink = useCallback(() => {
    if (requestedTurn != null) setMovedLinkKey(linkKey);
  }, [linkKey, requestedTurn]);

  const { position: sourcePosition, select: goToSource, drop: dropSource, clear: clearSource } = useRecordedSource({
    transport,
    segments: loadedSegments,
    directory: positioned.viewerProps.directory,
    onLoadPosition: positioned.viewerProps.onLoadWindow,
    onNotFound: useCallback(() => toast.err(SOURCE_NOT_FOUND), [toast]),
  });
  useEffect(() => clearSource(), [requestedTurn, clearSource]);
  const selectSource = useCallback((source: UnverifiedPullRequestSource) => {
    setActiveTab(TranscriptTab.Trace);
    leaveLink();
    goToSource(source);
  }, [setActiveTab, leaveLink, goToSource]);
  const readOn = useCallback(() => {
    leaveLink();
    dropSource();
  }, [leaveLink, dropSource]);

  // the loaded turns, without their tool calls: whoever needs those reads the whole session
  const loadedWireTurns = useMemo<TurnDetail[]>(() => {
    const out: TurnDetail[] = [];
    for (const seg of loadedSegments) {
      for (const t of seg.turns) {
        const index = typeof t.index === 'number' ? t.index : t.position;
        if (typeof index !== 'number') continue;
        out.push({
          index,
          role: t.role,
          content: typeof t.content === 'string' ? t.content : '',
          timestamp: t.timestamp ?? '',
          depth: t.depth ?? 0,
          toolCalls: [],
        } as unknown as TurnDetail);
      }
    }
    return out;
  }, [loadedSegments]);

  const { medians } = props;
  const cookWhole = useCallback(
    (whole: SessionDetailWire, wholeTurns: TurnDetail[]) => cookSession({ detail: whole, turns: wholeTurns, medians, commits: sessionCommits, title: sessionTitle }),
    [medians, sessionCommits, sessionTitle],
  );
  const { wholeDocument, whole, readWhole, heldWhole } = useWholeSession({
    sessionId,
    representation: positioned.viewerProps.directory?.revision ?? detail?.revision ?? '',
    totalTurns: positioned.viewerProps.directory?.totalTurns,
    cook: cookWhole,
  });

  const shownSession = useRef<string | null>(null);
  useEffect(() => {
    shownSession.current = sessionId;
    return () => { shownSession.current = null; };
  }, [sessionId]);
  const copyMarkdown = useCallback(() => {
    const say = (tell: () => void) => { if (shownSession.current === sessionId) tell(); };
    if (!navigator.clipboard) {
      toast.err(COPY_REFUSED);
      return;
    }
    const text = readWhole().then((session) => turnsToMarkdown(session.turns));
    copyTextOnceRead(text).then(
      () => say(() => toast.ok('copied as markdown')),
      // the clipboard's own error does not say which of the two failed
      () => text.then(() => say(() => toast.err(COPY_REFUSED)), () => say(() => toast.err(COPY_UNREAD))),
    );
  }, [toast, readWhole, sessionId]);

  const publishCoverage = useMemo(() => ({
    loadedSegments: loadedSegmentCount,
    totalSegments: positioned.viewerProps.directory?.totalSegments ?? 0,
  }), [loadedSegmentCount, positioned.viewerProps.directory?.totalSegments]);

  const directoryRevision = positioned.viewerProps.directory?.revision;
  const directoryTotalSegments = positioned.viewerProps.directory?.totalSegments;
  const directoryComplete = positioned.viewerProps.directory?.complete;
  useEffect(() => {
    if (directoryRevision && (directoryTotalSegments ?? 0) > 0) {
      setSeenEmptyDirectoryFor((prev) => (prev === sessionId ? null : prev));
    }
  }, [sessionId, directoryRevision, directoryTotalSegments]);

  const readSessionAgain = useCallback(() => {
    setSeenEmptyDirectoryFor(null);
    refreshDetail();
    void positioned.controls.retry();
  }, [refreshDetail, positioned.controls]);

  const revision = detail?.revision;
  // The popup counts on the page's own whole read only when it is of this version.
  const heldSession = useCallback(
    () => heldWhole()?.then(({ detail: held }) => (revision !== undefined && held.revision === revision ? held : null)) ?? null,
    [heldWhole, revision],
  );
  const publish = useTranscriptPublish({
    sessionId,
    heldSession,
    title: sessionTitle ?? UNTITLED_SESSION_TITLE,
    storedTitle: sessionTitle,
    project: detail?.project ?? projectName,
    turns: loadedWireTurns,
    revision: detail?.revision ?? '',
    turnCount: detail?.turnCount,
    coverage: publishCoverage,
    loaded: detail != null,
    moreItems: moreItems(copyMarkdown),
    openOnArrival: routeQuery.publish,
    onArrivalHandled: dropPublishRequest,
    onReindexed: readSessionAgain,
  });

  const positionedOnActiveTurn = positioned.viewerProps.onActiveTurnChange;
  const handleActiveTurnChange = useCallback((turnIndex: number) => {
    positionedOnActiveTurn?.(turnIndex);
    setActiveTurn(turnIndex);
    // the viewer keeps the turn it landed on until the reader scrolls or picks another
    if (landingSeenRef.current === linkKey && (linkedTurnMissing || turnIndex !== landingPosition)) leaveLink();
  }, [positionedOnActiveTurn, setActiveTurn, linkKey, linkedTurnMissing, landingPosition, leaveLink]);

  const relationships = useMemo(() => (detail ? cookRelationshipRows(detail) : []), [detail]);
  const vm = useMemo<TranscriptViewModel>(() => {
    const base = positioned.viewerProps.viewModel;
    const gitCommits: CommitVM[] | undefined = sessionCommits.length > 0
      ? sessionCommits.map((commit) => ({
          hash: commit.hash,
          shortHash: commit.hash.slice(0, 7),
          message: commit.message,
          author: commit.authorName,
          timestamp: new Date(Number(commit.commitTime) * 1000).toISOString(),
        }))
      : undefined;
    return {
      ...base,
      relationships,
      session: {
        ...base.session,
        title: sessionTitle ?? UNTITLED_SESSION_TITLE,
        ...(gitCommits ? { git: { ...(base.session?.git ?? {}), commits: gitCommits } } : {}),
      },
    };
  }, [positioned.viewerProps.viewModel, relationships, sessionTitle, sessionCommits]);

  const hasPositionedRows = loadedSegments.some((seg) => seg.turns.length > 0);
  const openChildSession = useCallback((href: string) => {
    router.push(href);
  }, [router]);
  const childrenRepresentation = directoryRevision ?? detail?.revision ?? '';
  const sessionChildren = useSessionChildren({
    sessionId,
    projectHash,
    representation: childrenRepresentation,
    enabled: hasPositionedRows && childrenRepresentation !== '',
    childSessionCount: detail?.childSessionCount,
    onOpenChild: openChildSession,
  });
  const rowSubagentStubs = rowSubagentStubsState?.sessionId === sessionId
    ? rowSubagentStubsState.stubs
    : undefined;

  const {
    viewModel: _positionedVM,
    initialPosition: _positionedInitPos,
    earlierHistoryOpen: positionedEarlierOpen,
    onEarlierHistoryOpenChange: positionedEarlierChange,
    onActiveTurnChange: _positionedActiveChange,
    ...positionedSpread
  } = positioned.viewerProps;

  const enrichedPositionedSpread = useMemo<PositionedViewerSpread>(() => {
    if (!positionedSpread.segments) {
      return positionedSpread;
    }
    const childrenMap = sessionChildren.childDetailsBySessionId;
    const hasRowStubs = Boolean(rowSubagentStubs && rowSubagentStubs.size > 0);
    if (!hasRowStubs) {
      return positionedSpread;
    }
    const childrenAwaitingFirstPage = !sessionChildren.settled || sessionChildren.loading;
    const attachStubs = (seg: SegmentVM): SegmentVM => {
      let changed = false;
      const turns = seg.turns.map((turn) => {
        const pos = turn.position ?? turn.index;
        if (typeof pos !== 'number' || (turn.subagentStubs && turn.subagentStubs.length > 0)) {
          return turn;
        }
        const rowStubs = rowSubagentStubs?.get(pos);
        if (rowStubs && rowStubs.length > 0) {
          const activeStubs = childrenAwaitingFirstPage || sessionChildren.hasMore
            ? rowStubs
            : rowStubs.filter((stub) => childrenMap.has(stub.subagentSessionId));
          if (activeStubs.length > 0) {
            changed = true;
            return { ...turn, subagentStubs: activeStubs };
          }
        }
        return turn;
      });
      return changed ? { ...seg, turns } : seg;
    };
    const rawSegs = positionedSpread.segments;
    if (Array.isArray(rawSegs)) {
      return { ...positionedSpread, segments: rawSegs.map(attachStubs) };
    }
    if (rawSegs instanceof Map) {
      const next = new Map<number, SegmentVM>();
      for (const [k, seg] of rawSegs.entries()) next.set(k, attachStubs(seg));
      return { ...positionedSpread, segments: next };
    }
    const next: Record<number, SegmentVM> = {};
    for (const [k, seg] of Object.entries(rawSegs)) next[Number(k)] = attachStubs(seg);
    return { ...positionedSpread, segments: next };
  }, [
    positionedSpread,
    rowSubagentStubs,
    sessionChildren.childDetailsBySessionId,
    sessionChildren.hasMore,
    sessionChildren.loading,
    sessionChildren.settled,
  ]);

  const directoryEmpty = seenEmptyDirectoryFor === sessionId || Boolean(
    directoryRevision
    && directoryComplete
    && directoryTotalSegments === 0,
  );

  if (!detail && !hasPositionedRows && positionedFailure?.kind === PositionedReadFailureKind.Denied) {
    return <SessionNotFound projectHash={projectHash} crumbs={breadcrumb} />;
  }

  // The transcript read tells a missing session from a failed one, so the
  // channel's error waits for that answer.
  if (!detail && detailFault && !hasPositionedRows && positionedStatus !== PositionedReadStatus.Loading) {
    return (
      <div className="asb-page">
        <FeedbackPanel variant="error" title="transcript unavailable">
          <FaultText fault={detailFault} />
        </FeedbackPanel>
        <div className="mt-3">
          <Button variant="secondary" size="sm" onClick={refreshDetail}>try again</Button>
        </div>
      </div>
    );
  }

  if (detail != null && detail.turnCount > 0 && directoryEmpty) {
    return (
      <SessionNotIndexed
        sessionId={sessionId}
        turnCount={detail.turnCount}
        crumbs={breadcrumb}
        onReindexed={readSessionAgain}
      />
    );
  }

  if (!hasPositionedRows && (!detail || (!positionedFailure && positionedStatus === PositionedReadStatus.Loading))) {
    return (
      <SessionDetailSkeleton
        footer={isRetryableConnectionFault(connectionFault)
          ? <Button variant="secondary" size="sm" onClick={refreshDetail}>try again</Button>
          : undefined}
      />
    );
  }

  const teammate = detail?.teammate;
  const parentSessionId = detail?.parentSessionId;
  const streamPrelude = streamPreludeOf(
    sessionIdentityLines(detail),
    teammate && (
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
    ),
    detail?.diagnostics?.partial && (
      <PartialRecordsNote onDownload={downloadJson} downloading={downloadingJson} />
    ),
    sessionChildren.hasMore && (
      <div className="flex items-center gap-2 font-mono text-[13px] text-ink-2" data-subagents-paging="true">
        <span>
          showing {sessionChildren.items.length} of {sessionChildren.total} subagents
        </span>
        <Button
          variant="secondary"
          size="sm"
          onClick={sessionChildren.loadMore}
          disabled={sessionChildren.loading}
        >
          {sessionChildren.loading ? 'loading subagents…' : SESSION_DETAIL_ACTIONS.LoadMoreSubagents}
        </Button>
      </div>
    ),
    linkedTurnMissing && <MissingTurnNote turn={requestedTurn} />,
  );

  const initialPosition: TranscriptInitialPosition | null = sourcePosition
    ? sourcePosition
    // With no turn asked for, the page opens at its top like the inline reader:
    // the first turn can have rows above it that say where the session came from.
    : requestedTurn == null
      ? { kind: 'top' }
      : movedLinkKey === linkKey
        ? null
        : linkedTurnMissing
          ? { kind: 'top', requestKey: `missing-turn:${requestedTurn}` }
          : landingTurn
            ? { kind: 'turn', turnIndex: landingTurn.index, requestKey: `linked-turn:${requestedTurn}:${landedBelow}` }
            : null;

  // the flow graph draws the stored session once it is read, and the loaded part until then
  const graphTurns = whole?.turns ?? loadedWireTurns;
  const graphRows = whole?.viewModel.turns ?? loadedSegments.flatMap((seg) => seg.turns);
  const computeGraphData = () => ({
    phases: detectPhases(graphTurns),
    annotations: annotateTranscript(graphTurns),
    toolVMsByTurn: new Map<number, ToolCallVM[]>(graphRows.map((t) => [t.index, t.toolCalls ?? []])),
  });

  return (
    <SessionDetailViewerBody
      {...props}
      scrollHandleRef={scrollHandleRef}
      positionedSpread={enrichedPositionedSpread}
      vm={vm}
      historyDisclosure={positionedEarlierOpen}
      onEarlierHistoryOpenChange={positionedEarlierChange}
      onActiveTurnChange={handleActiveTurnChange}
      onReaderMove={readOn}
      targetPosition={initialPosition}
      streamPrelude={streamPrelude}
      publish={publish}
      selectSource={selectSource}
      graphTurns={graphTurns}
      wholeDocument={wholeDocument}
      allTurnsLoaded={directoryComplete === true && loadedSegmentCount === directoryTotalSegments}
      computeGraphData={computeGraphData}
      provider={detail?.harness ?? vm.session?.harness}
      childDetailsBySessionId={sessionChildren.childDetailsBySessionId}
    />
  );
}

/**
 * Legacy inline-frame renderer for older servers or test fixtures that still
 * embed full `turns` inside the WebSocket `session_detail` payload.
 */
function SessionDetailV2Inline(props: SharedSessionState & { detail: SessionDetailWire }) {
  const {
    sessionId,
    projectHash,
    routeQuery,
    detail,
    turns,
    refreshDetail,
    sessionCommits,
    setActiveTab,
    medians,
    sessionTitle,
    downloadJson,
    downloadingJson,
    moreItems,
    dropPublishRequest,
    setActiveTurn,
  } = props;

  const toast = useToast();
  const searchParams = useSearchParams();
  const pathname = usePathname();
  const router = useRouter();
  const scope = routeQuery;

  const clearScope = useCallback(() => {
    router.replace(`${pathname}${clearScopeQuery(searchParams)}`);
  }, [router, pathname, searchParams]);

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

  const filteringScope =
    scope.scope === TranscriptScope.Task ||
    scope.scope === TranscriptScope.File ||
    scope.scope === TranscriptScope.Change;

  const requestedTurn = routeQuery.turn;
  const displayTurns = useMemo(() => {
    if (!filteringScope) return undefined;
    return scopeTurns(prefilterTurns(turns), scope.scope, scope.scopeVal);
  }, [filteringScope, scope.scope, scope.scopeVal, turns]);

  const [sourcePosition, setSourcePosition] = useState<(UnverifiedPullRequestSource & { requestKey: string }) | null>(null);
  const sourceSequence = useRef(0);
  useEffect(() => setSourcePosition(null), [requestedTurn]);
  const selectSource = useCallback((source: UnverifiedPullRequestSource) => {
    setActiveTab(TranscriptTab.Trace);
    if (filteringScope) router.replace(`${pathname}${clearScopeQuery(searchParams)}`);
    sourceSequence.current += 1;
    setSourcePosition({ ...source, requestKey: `source:${sourceSequence.current}` });
  }, [filteringScope, router, pathname, searchParams, setActiveTab]);

  const requestedTurnExists = requestedTurn == null || turns.some((turn) => turn.index === requestedTurn);
  const requestedTurnVisible = requestedTurn == null || (displayTurns ?? turns).some((turn) => turn.index === requestedTurn);

  const initialPosition = useMemo<TranscriptInitialPosition | null>(() => {
    if (sourcePosition) {
      if (filteringScope) return null;
      return { kind: 'tool-call', ...sourcePosition };
    }
    if (requestedTurn == null) return { kind: 'top' };
    if (!requestedTurnExists) return { kind: 'top', requestKey: `missing-turn:${requestedTurn}` };
    if (!requestedTurnVisible) return null;
    return { kind: 'turn', turnIndex: requestedTurn };
  }, [sourcePosition, filteringScope, requestedTurn, requestedTurnExists, requestedTurnVisible]);

  const revealRequestedTurn = useCallback(() => {
    if (filteringScope) router.replace(`${pathname}${clearScopeQuery(searchParams)}`);
  }, [filteringScope, pathname, router, searchParams]);

  const copyMarkdown = useCallback(() => {
    const md = turnsToMarkdown(displayTurns ?? turns);
    if (!navigator.clipboard) return;
    void navigator.clipboard.writeText(md).then(() => toast.ok('copied as markdown')).catch(() => undefined);
  }, [toast, displayTurns, turns]);

  const publish = useTranscriptPublish({
    sessionId,
    title: sessionTitle ?? UNTITLED_SESSION_TITLE,
    storedTitle: sessionTitle,
    project: detail.project,
    turns,
    revision: detail.revision ?? '',
    turnCount: detail.turnCount,
    coverage: { loadedSegments: 1, totalSegments: 1 },
    loaded: true,
    moreItems: moreItems(copyMarkdown),
    openOnArrival: routeQuery.publish,
    onArrivalHandled: dropPublishRequest,
    onReindexed: refreshDetail,
  });

  const phases = useMemo(() => detectPhases(displayTurns ?? turns), [displayTurns, turns]);
  const annotations = useMemo(() => annotateTranscript(displayTurns ?? turns), [displayTurns, turns]);

  const vm = useMemo(
    () => cookSession({ detail, turns: displayTurns ?? turns, medians, commits: sessionCommits, title: sessionTitle }),
    [detail, displayTurns, medians, turns, sessionTitle, sessionCommits],
  );

  const toolVMsByTurn = useMemo(
    () => new Map(vm.turns.map((turn) => [turn.index, turn.toolCalls])),
    [vm],
  );

  const teammate = detail.teammate;
  const parentSessionId = detail.parentSessionId;
  const streamPrelude = streamPreludeOf(
    sessionIdentityLines(detail),
    teammate && (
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
    ),
    detail.diagnostics?.partial && (
      <PartialRecordsNote onDownload={downloadJson} downloading={downloadingJson} />
    ),
    filteringScope && scope.scope && (
      <ScopeChipRow
        label={scopeChipLabel(scope.scope, scope.scopeVal)}
        onClear={clearScope}
      />
    ),
    requestedTurn != null && !requestedTurnExists && (
      <MissingTurnNote turn={requestedTurn} />
    ),
    requestedTurn != null && requestedTurnExists && !requestedTurnVisible && (
      <div role="status">
        <FeedbackPanel variant="empty" title="linked turn is hidden by the current view">
          Turn {requestedTurn} exists, but the current scope hides it. Reveal the full transcript to open the linked turn.
          {' '}
          <button type="button" onClick={revealRequestedTurn}>reveal linked turn</button>
        </FeedbackPanel>
      </div>
    ),
  );

  return (
    <SessionDetailViewerBody
      {...props}
      vm={vm}
      historyDisclosure={earlierHistoryOpen}
      onEarlierHistoryOpenChange={setEarlierHistoryOpen}
      onActiveTurnChange={setActiveTurn}
      targetPosition={initialPosition}
      streamPrelude={streamPrelude}
      publish={publish}
      selectSource={selectSource}
      graphTurns={displayTurns ?? turns}
      computeGraphData={() => ({ toolVMsByTurn, phases, annotations })}
      provider={detail.harness}
    />
  );
}

interface SessionDetailViewerBodyProps extends SharedSessionState {
  scrollHandleRef?: React.RefObject<TranscriptScrollHandle | null>;
  positionedSpread?: PositionedViewerSpread;
  vm: TranscriptViewModel | null;
  historyDisclosure?: EarlierHistoryOpen;
  onEarlierHistoryOpenChange?: (open: EarlierHistoryOpen) => void;
  onActiveTurnChange: (turnIndex: number) => void;
  /** The reader scrolled, or pressed or typed in a turn. */
  onReaderMove?: () => void;
  targetPosition: TranscriptInitialPosition | null | undefined;
  streamPrelude: React.ReactNode;
  publish: ReturnType<typeof useTranscriptPublish>;
  selectSource: (source: UnverifiedPullRequestSource) => void;
  graphTurns: TurnDetail[];
  /** The read of the whole session; absent when the page already holds all of it. */
  wholeDocument?: WholeDocument;
  allTurnsLoaded?: boolean;
  computeGraphData: () => {
    toolVMsByTurn: Map<number, ToolCallVM[]>;
    phases: ReturnType<typeof detectPhases>;
    annotations: ReturnType<typeof annotateTranscript>;
  };
  provider: TranscriptViewModel['session']['harness'];
  childDetailsBySessionId?: ReadonlyMap<string, SubagentChildDetailVM>;
}

/** Single shared TranscriptViewer mount for both positioned v=2 and legacy inline frames. */
function SessionDetailViewerBody({
  sessionId,
  projectHash,
  routeQuery,
  detail,
  detailFault,
  refreshDetail,
  pullRequests,
  filters,
  changeFilters,
  activeTab,
  setActiveTab,
  filtersOpen,
  setFiltersOpen,
  entryTypes,
  labelsByEntry,
  addLabel,
  notes,
  breadcrumb,
  navigateToRelationship,
  copyLink,
  theme,
  transcriptHostRef,
  activeTurn,
  search,
  setSearch,
  scrollHandleRef,
  positionedSpread,
  vm,
  historyDisclosure: earlierHistoryOpen,
  onEarlierHistoryOpenChange,
  onActiveTurnChange,
  onReaderMove,
  targetPosition: initialPosition,
  streamPrelude,
  publish,
  selectSource,
  graphTurns,
  wholeDocument,
  allTurnsLoaded = true,
  computeGraphData,
  provider,
  childDetailsBySessionId,
}: SessionDetailViewerBodyProps) {
  const searchParams = useSearchParams();
  const requestedTurn = routeQuery.turn;
  const usual = useUsualComparison(detail?.id ?? sessionId, vm !== null);

  const viewerCallbacks = {
    onCopyLink: copyLink,
    onNavigateRelationship: navigateToRelationship,
  };

  const headerActions = publish.bar;

  return (
    <>
      <div
        ref={transcriptHostRef}
        data-tour="transcript-view"
        className={[
          'flex h-full min-h-0 flex-col',
          activeTab === TranscriptTab.Highlights ? '' : 'txn-hints-hidden',
        ]
          .filter(Boolean)
          .join(' ')}
      >
        {detailFault && (
          <div>
            <FeedbackPanel variant="error" title="transcript update unavailable">
              <FaultText fault={detailFault} />
              {' '}
              <Button variant="secondary" size="sm" onClick={refreshDetail}>try again</Button>
            </FeedbackPanel>
          </div>
        )}
        <div
          className="flex-1 min-h-0"
          {...feedbackMaskProps(MaskCategory.TranscriptContent)}
          onWheelCapture={(event) => { if (streamAt(event.target)) onReaderMove?.(); }}
          onTouchMoveCapture={(event) => { if (streamAt(event.target)) onReaderMove?.(); }}
          onPointerDownCapture={(event) => { if (isReadingAt(event.target)) onReaderMove?.(); }}
          onKeyDownCapture={(event) => { if (isReadingAt(event.target)) onReaderMove?.(); }}
        >
          <TranscriptViewer
            ref={scrollHandleRef}
            {...positionedSpread}
            childDetailsBySessionId={childDetailsBySessionId}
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
            capabilities={{
              canEdit: false,
              canLabel: entryTypes.length > 0,
              canContribute: false,
              canChangeVisibility: false,
              canExport: false,
            }}
            callbacks={viewerCallbacks}
            earlierHistoryOpen={earlierHistoryOpen}
            onEarlierHistoryOpenChange={onEarlierHistoryOpenChange}
            activeTurn={requestedTurn == null ? activeTurn : undefined}
            onActiveTurnChange={onActiveTurnChange}
            search={search}
            onSearchChange={setSearch}
            breadcrumbContext={breadcrumb.slice(0, -1)}
            LinkComponent={Link}
            initialPosition={initialPosition}
            anchorHref={(turnIndex) => {
              const params = new URLSearchParams(searchParams);
              params.set(TurnParam, String(turnIndex));
              const base = transcriptHref(projectHash, detail?.id ?? sessionId);
              return `${base}${params.toString() ? `?${params.toString()}` : ''}`;
            }}
            streamPrelude={streamPrelude}
            headerActions={headerActions}
            utilityActions={publish.utilities}
            pullRequests={
              pullRequests.length > 0 ? (
                <UnverifiedPullRequests pullRequests={pullRequests} onSourceSelect={selectSource} />
              ) : undefined
            }
            showTail={false}
            showOutcome={false}
            showSearchTrigger
            showOverview
            usual={usual}
            showGraphs
            wholeDocument={wholeDocument}
            notes={notes}
            footer={{ hints: true, progress: true }}
            graphSlot={() => {
              const { toolVMsByTurn, phases, annotations } = computeGraphData();
              return (
                <FlowGraph
                  wholeDocument={wholeDocument}
                  allTurnsLoaded={allTurnsLoaded}
                  turns={graphTurns}
                  toolVMsByTurn={toolVMsByTurn}
                  filteredTurns={graphTurns}
                  phases={phases}
                  annotations={annotations}
                  searchMatches={[]}
                  provider={provider}
                />
              );
            }}
            renderTurnActions={(turn) => {
              // a label is stored on the turn's recorded index; a positioned row's own index is its place in this read
              const recorded = turn.position === undefined ? turn.index : turn.recordedIndex;
              const saved = recorded === undefined ? undefined : labelsByEntry.get(recorded);
              return (
              <span className="inline-flex items-center gap-1.5">
                {(saved ?? []).map((label) => {
                  const authorText = formatArtifactIdentity(ArtifactIdentityRole.Author, label.author);
                  const ownerText = formatArtifactIdentity(ArtifactIdentityRole.Owner, label.owner);
                  return (
                    <span
                      key={label.id || `${label.typeId}:${label.value}`}
                      className="chip"
                      title={[label.typeName, authorText, ownerText].filter(Boolean).join(' · ')}
                      data-author={authorText ?? undefined}
                      data-owner={ownerText ?? undefined}
                    >
                      {label.value}
                    </span>
                  );
                })}
                {entryTypes.length > 0 && recorded !== undefined && (
                  <TurnLabelPopover
                    sessionId={sessionId}
                    entryIndex={recorded}
                    turnLabel={turn.numberAbsent ? undefined : turn.label}
                    types={entryTypes}
                    savedLabels={saved}
                    onSaved={addLabel}
                  />
                )}
              </span>
              );
            }}
          />
        </div>
      </div>
      {publish.dialog}
    </>
  );
}

/** Square, font-mono chip naming the active scope, with an "x" to clear it. */
function ScopeChipRow({ label, onClear }: { label: string; onClear: () => void }) {
  return (
    <div className="flex min-w-0 items-center gap-2">
      <span
        className="v2-eyebrow shrink-0"
        title="This page is showing a slice of the conversation, not the whole thing"
      >
        filtered
      </span>
      <span className="inline-flex min-w-0 items-center gap-1.5 border border-rule px-2 py-1 font-mono text-[11px] leading-none text-ink">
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
      <Skeleton avatar={false} lines={3} label="Loading session header" />
      <Skeleton lines={10} label="Loading transcript" />
      {footer && <div className="mt-3">{footer}</div>}
    </div>
  );
}
