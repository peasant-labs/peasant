import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { parse } from 'yaml';
import {
  ActorOrigin,
  ContentOrigin,
  ContentOwnership,
  DeliveryOrigin,
  EarlierHistoryState,
  EntryType,
  EvidenceKind,
  Harness,
  InputModality,
  Role,
  SegmentedReadAPIVersion,
  TranscriptNativePresence,
  TranscriptReadTransportKind,
  TranscriptReadValidation,
  TranscriptRecordedIndexState,
  TranscriptSegmentPartitionKind,
  TranscriptUsagePresence,
} from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import {
  PositionedReadFailureKind,
  TurnContentState,
} from '@peasant-labs/fairtrade/ui';
import { parseTranscriptRouteQuery, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { PublishProvider } from '@/contexts/PublishContext';
import { SessionDetailV2, SessionDetailTestId } from './SessionDetailV2';
import { artifactIdentityCases } from '@/test/fixtures/localOwner';
import { loadContextNavigationFixture } from '@/test/contextNavigationFixture';
import { openFilters, pullRequestEvidence, showWhereRecorded } from '@/test/transcriptPlaces';

const PROJECT_HASH = 'c'.repeat(64) as ProjectHash;
const CONTEXT_NAVIGATION_PATH = 'src/components/session-detail/v2/testdata/context_navigation.yaml';
const CONTEXT_NAVIGATION_MANIFEST_PATH = 'src/components/session-detail/v2/testdata/context_navigation.manifest.yaml';
const contextNavigation = loadContextNavigationFixture(
  readFileSync(resolve(process.cwd(), CONTEXT_NAVIGATION_PATH), 'utf8'),
  readFileSync(resolve(process.cwd(), CONTEXT_NAVIGATION_MANIFEST_PATH), 'utf8'),
);
const FIXTURE_PATH = 'src/components/session-detail/v2/testdata/positioned_reader.yaml';
const REVISION = '7';
const REPRESENTATION_V1 = 'generation:gen-positioned-v1';
const REPRESENTATION_V2 = 'generation:gen-positioned-v2';

interface PositionedReaderCase {
  name: string;
  sessionId: string;
  harness: Harness;
  totalSegments: number;
  turnsPerSegment: number;
  deferSegment0?: boolean;
  deferOutline?: boolean;
  compactionAt?: number;
  subagentAt?: number;
  resumeBoundaryAt?: number;
  historySectionTurns?: number;
  historyState?: EarlierHistoryState;
  requestedTurn?: number;
  defaultAnchor?: number;
  targetSegment?: number;
  pinnedSegment?: number;
  pageThroughSegment?: number;
  maxResidentSegments?: number;
  retryAfterSeconds?: number;
  expectedDisplayNumbers?: string[];
  systemAt?: number;
  /** a turn with one tool call and no text */
  toolOnlyAt?: number;
  /** how many recorded turns before the first row have no row of their own */
  foldedBefore?: number;
  /** the reader asks where the command at toolOnlyAt was recorded */
  source?: {
    /** the part that is read for it */
    readsPart?: number;
    /** that part fails first, and comes when the reader asks for it again */
    partFails?: boolean;
    /** the reader scrolls on instead */
    readsOn?: boolean;
    /** the place the server names, when it isn't the command's own */
    place?: number;
    /** a part the reader reads afterwards */
    laterPart?: number;
    /** the list of parts arrives after the reader asked */
    listLate?: boolean;
    /** the page can't go there and says this */
    notice?: string;
  };
  link?: {
    requestedPosition?: number;
    anchorPosition: number;
    /** the part of the session with the linked turn arrives after the rest */
    slowPart?: boolean;
    /** a part before the linked turn that is read with it and arrives last */
    latePart?: number;
    /** that part fails first, and comes when the reader asks for it again */
    latePartFails?: boolean;
    /** the reader does something of their own, after the page has opened the linked turn or before; a wheel scroll when nothing else is said */
    readerMoves?: {
      /** the turn at the top once everything has arrived */
      to: number;
      beforeLanding?: boolean;
      dragsScrollbar?: boolean;
      pressesTurn?: boolean;
      /** goes to the turn before with the keyboard */
      stepsBack?: boolean;
    };
    /** the content is answered with "busy, ask again" until the page has said so */
    busyFirst?: boolean;
    /** a category the reader turned off before following the link */
    hiddenCategory?: string;
    /** the row the page opens at; the top when absent */
    opensAt?: number;
    /** the first call of the linked turn opens */
    opensCall?: boolean;
    notice?: string;
    /** the button in the notice, which takes the turn out of the address */
    action?: string;
  };
}

interface PositionedReaderFixture {
  requiredNames: string[];
  recordedCommand: { command: string; output: string };
  cases: PositionedReaderCase[];
}

function loadFixture(): PositionedReaderFixture {
  const fixture = parse(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8')) as PositionedReaderFixture;
  const names = fixture.cases.map((entry) => entry.name);
  if (
    new Set(fixture.requiredNames).size !== fixture.requiredNames.length
    || fixture.requiredNames.length !== names.length
    || new Set(names).size !== names.length
    || fixture.requiredNames.some((name) => !names.includes(name))
  ) {
    throw new Error('positioned_reader.yaml cases and requiredNames manifest must match exactly and have unique names');
  }
  return fixture;
}

const { recordedCommand } = loadFixture();

let channelData: unknown;
let metadataIdentity: Record<string, unknown> = {};
let currentSearch = '';
const routerReplace = vi.hoisted(() => vi.fn());

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));
vi.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(currentSearch),
  usePathname: () => `/projects/${PROJECT_HASH}/session`,
  useRouter: () => ({ replace: routerReplace, push: vi.fn() }),
}));
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({
    data: channelData,
    channelFault: null,
    connectionFault: null,
    connected: true,
    error: null,
    refresh: vi.fn(),
  }),
}));
vi.mock('./lib/useEntryLabels', () => ({
  useEntryLabels: () => ({ entryTypes: [], labelsByEntry: new Map(), addLabel: vi.fn() }),
}));
vi.mock('@/hooks/useTheme', () => ({
  useTheme: () => ({ theme: 'dark', setTheme: vi.fn(), toggle: vi.fn() }),
}));
vi.mock('@peasant-labs/fairtrade/graph', () => ({ TrajectoryGraph: () => null }));

function deferred(): { promise: Promise<void>; resolve: () => void } {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => { resolve = r; });
  return { promise, resolve };
}

function displayNumberFor(pos: number, compactionAt?: number): string {
  // Deterministic 1, 1a, 1b, 2... labels matching task/sub-turn numbering.
  let task = 0;
  let sub = 0;
  for (let i = 0; i <= pos; i++) {
    const isCompaction = compactionAt !== undefined && i === compactionAt;
    const isUser = !isCompaction && i % 2 === 0;
    if (i === 0 || isUser) {
      task += 1;
      sub = 0;
    } else {
      sub += 1;
    }
  }
  return sub === 0 ? String(task) : `${task}${String.fromCharCode(96 + sub)}`;
}

function makeContext(
  tc: PositionedReaderCase,
  totalTurns: number,
  totalSegments: number,
  representation = REPRESENTATION_V1,
) {
  return {
    transport: { kind: TranscriptReadTransportKind.LocalSession, sessionId: tc.sessionId },
    contentSessionId: tc.sessionId,
    protocolVersion: SegmentedReadAPIVersion,
    revision: REVISION,
    representation,
    harness: tc.harness,
    totalTurns,
    totalSegments,
    totalConversationTurns: totalTurns,
    validation: TranscriptReadValidation.ServedLegacy,
    nativePresence: TranscriptNativePresence.Absent,
  };
}

function makeSegmentRows(tc: PositionedReaderCase, segIdx: number, isHistory = false) {
  const count = isHistory ? (tc.historySectionTurns ?? 2) : tc.turnsPerSegment;
  const basePos = isHistory ? 0 : segIdx * tc.turnsPerSegment;
  return Array.from({ length: count }, (_, offset) => {
    const pos = basePos + offset;
    const isCompaction = !isHistory && tc.compactionAt !== undefined && pos === tc.compactionAt;
    const isResume = !isHistory && tc.resumeBoundaryAt !== undefined && pos === tc.resumeBoundaryAt;
    const isSubagent = !isHistory && tc.subagentAt !== undefined && pos === tc.subagentAt;
    const isSystem = isCompaction || (!isHistory && pos === tc.systemAt);
    const isToolOnly = !isHistory && pos === tc.toolOnlyAt;
    const role = isSystem ? Role.System : (pos % 2 === 0 && !isToolOnly ? Role.User : Role.Assistant);
    const origin = isCompaction
      ? ContentOrigin.GeneratedSummary
      : (role === Role.User ? ContentOrigin.SubmittedInput : ContentOrigin.AgentOutput);
    const label = isHistory ? (pos === 0 ? '1' : '1a') : (tc.expectedDisplayNumbers?.[pos] ?? displayNumberFor(pos, tc.compactionAt));
    return {
      position: pos,
      recordedIndexState: TranscriptRecordedIndexState.Present,
      recordedIndex: pos + (tc.foldedBefore ?? 0),
      displayNumber: label,
      ...(isResume ? { resumeBoundary: EarlierHistoryState.UncertainMigrated } : {}),
      ...(isSubagent ? { subagentStubs: [{ subagentSessionId: 'agent-a1b2c3' }] } : {}),
      turn: {
        index: pos + (tc.foldedBefore ?? 0),
        role,
        entryType: isCompaction ? EntryType.System : EntryType.Text,
        depth: 0,
        content: isToolOnly
          ? ''
          : isHistory
          ? `parent history turn ${pos}`
          : isCompaction
            ? `compacted summary at turn ${pos}`
            : `segment ${segIdx} turn ${pos} content`,
        timestamp: '2026-07-15T08:00:00Z',
        toolCalls: isSubagent
          ? [{ id: `sub-${pos}`, name: 'Task', arguments: '{"description":"inspect child"}', result: 'child done', isError: false }]
          : isToolOnly
            ? [{ id: `call-${pos}`, name: 'Bash', arguments: JSON.stringify({ command: recordedCommand.command }), result: recordedCommand.output, isError: false }]
            : [],
        provenance: {
          origin,
          actor: ActorOrigin.Unknown,
          delivery: DeliveryOrigin.Unknown,
          ownership: ContentOwnership.Local,
          evidence: EvidenceKind.NativeTyped,
          inputModality: InputModality.None,
        },
        truncated: false,
        byteLength: 64,
      },
    };
  });
}

function makeOutline(tc: PositionedReaderCase, representation = REPRESENTATION_V1) {
  const count = tc.turnsPerSegment;
  return {
    sessionId: tc.sessionId,
    revision: REVISION,
    representation,
    hasMore: tc.totalSegments > 1,
    rows: Array.from({ length: count }, (_, pos) => {
      const isCompaction = tc.compactionAt !== undefined && pos === tc.compactionAt;
      const isResume = tc.resumeBoundaryAt !== undefined && pos === tc.resumeBoundaryAt;
      const isSubagent = tc.subagentAt !== undefined && pos === tc.subagentAt;
      const isToolOnly = pos === tc.toolOnlyAt;
      const role = isCompaction ? Role.System : (pos % 2 === 0 && !isToolOnly ? Role.User : Role.Assistant);
      const label = tc.expectedDisplayNumbers?.[pos] ?? displayNumberFor(pos, tc.compactionAt);
      return {
        position: pos,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        recordedIndex: pos + (tc.foldedBefore ?? 0),
        displayNumber: label,
        role,
        entryType: EntryType.Text,
        depth: 0,
        timestampMs: 1764000000000 + pos * 1000,
        hasProse: !isToolOnly,
        hasToolUse: isSubagent || isToolOnly,
        hasThinking: false,
        isError: false,
        compaction: isCompaction,
        resumeBoundary: isResume,
        ...(isSubagent ? { subagentStubs: [{ subagentSessionId: 'agent-a1b2c3' }] } : {}),
      };
    }),
  };
}

function makeDirectory(
  tc: PositionedReaderCase,
  partitionKind: TranscriptSegmentPartitionKind,
  representation = REPRESENTATION_V1,
) {
  const isHistory = partitionKind === TranscriptSegmentPartitionKind.History;
  const segCount = isHistory ? 1 : tc.totalSegments;
  const turnsPer = isHistory ? (tc.historySectionTurns ?? 2) : tc.turnsPerSegment;
  const totalTurns = segCount * turnsPer;
  const segments = Array.from({ length: segCount }, (_, i) => ({
    index: i,
    sourceFirstPosition: i * turnsPer,
    sourceLastPosition: (i + 1) * turnsPer - 1,
    firstTurn: i * turnsPer,
    lastTurn: (i + 1) * turnsPer - 1,
    byteLength: turnsPer * 64,
    conversationTurns: { before: i * turnsPer, count: turnsPer },
  }));
  return {
    context: makeContext(tc, totalTurns, segCount, representation),
    partition: isHistory
      ? { kind: TranscriptSegmentPartitionKind.History, sectionIndex: 0 }
      : { kind: TranscriptSegmentPartitionKind.Main },
    usagePresent: TranscriptUsagePresence.Empty,
    segments,
    ...(!isHistory && tc.historySectionTurns && tc.historyState
      ? {
          history: [{
            index: 0,
            state: tc.historyState,
            totalTurns: tc.historySectionTurns,
            totalConversationTurns: tc.historySectionTurns,
            usagePresent: TranscriptUsagePresence.Empty,
          }],
        }
      : {}),
  };
}

function makeWindow(
  tc: PositionedReaderCase,
  anchorParam: string | null,
  partitionKind: TranscriptSegmentPartitionKind = TranscriptSegmentPartitionKind.Main,
  representation = REPRESENTATION_V1,
) {
  const isHistory = partitionKind === TranscriptSegmentPartitionKind.History;
  const segCount = isHistory ? 1 : tc.totalSegments;
  const turnsPer = isHistory ? (tc.historySectionTurns ?? 2) : tc.turnsPerSegment;
  const totalTurns = segCount * turnsPer;
  const partition = isHistory
    ? { kind: TranscriptSegmentPartitionKind.History, sectionIndex: 0 }
    : { kind: TranscriptSegmentPartitionKind.Main };
  if (anchorParam !== null && tc.link) {
    const anchorSegment = Math.floor(tc.link.anchorPosition / turnsPer);
    return {
      context: makeContext(tc, totalTurns, segCount, representation),
      partition,
      requestedAnchor: Number(anchorParam),
      ...(tc.link.requestedPosition === undefined ? {} : { requestedPosition: tc.link.requestedPosition }),
      anchorPosition: tc.link.anchorPosition,
      anchorTurn: tc.link.anchorPosition,
      anchorSegment,
      span: 10,
      firstPosition: anchorSegment * turnsPer,
      lastPosition: (anchorSegment + 1) * turnsPer - 1,
      segments: tc.link.latePart === undefined ? [anchorSegment] : [tc.link.latePart, anchorSegment],
      hasOlder: anchorSegment > 0,
      hasNewer: anchorSegment < segCount - 1,
    };
  }
  if (anchorParam !== null) {
    const requested = tc.source?.place ?? Number(anchorParam) - (tc.foldedBefore ?? 0);
    const segIdx = Math.min(segCount - 1, Math.floor(requested / turnsPer));
    const firstPos = segIdx * turnsPer;
    const lastPos = firstPos + turnsPer - 1;
    return {
      context: makeContext(tc, totalTurns, segCount, representation),
      partition,
      requestedAnchor: Number(anchorParam),
      requestedPosition: requested,
      anchorPosition: requested,
      anchorTurn: requested,
      anchorSegment: segIdx,
      span: 10,
      firstPosition: firstPos,
      lastPosition: lastPos,
      segments: [segIdx],
      hasOlder: segIdx > 0,
      hasNewer: segIdx < segCount - 1,
    };
  }
  return {
    context: makeContext(tc, totalTurns, segCount, representation),
    partition,
    anchorPosition: tc.defaultAnchor ?? 0,
    anchorTurn: tc.defaultAnchor ?? 0,
    anchorSegment: 0,
    span: 10,
    firstPosition: 0,
    lastPosition: turnsPer - 1,
    segments: [0],
    hasOlder: false,
    hasNewer: segCount > 1,
  };
}

function metadataFrame(tc: PositionedReaderCase) {
  return {
    id: tc.sessionId,
    project: 'peasant',
    harness: tc.harness,
    startTime: '2026-07-15T08:00:00Z',
    endTime: '2026-07-15T08:05:00Z',
    durationMins: 5,
    totalTokens: 100,
    tokensIn: 60,
    tokensOut: 40,
    turnCount: tc.totalSegments * tc.turnsPerSegment,
    toolCallCount: tc.subagentAt !== undefined ? 1 : 0,
    revision: REVISION,
    turns: [],
    title: `session ${tc.name}`,
    ...metadataIdentity,
  };
}

function sessionPage(tc: PositionedReaderCase, search = '') {
  currentSearch = search;
  channelData = metadataFrame(tc);
  const routeQuery = parseTranscriptRouteQuery(new URLSearchParams(search));
  if (!routeQuery) throw new Error('route query must parse');
  return (
    <PublishProvider>
      <SessionDetailV2
        sessionId={tc.sessionId}
        projectHash={PROJECT_HASH}
        projectName="peasant"
        routeQuery={routeQuery}
      />
    </PublishProvider>
  );
}

function mountSession(tc: PositionedReaderCase, search = '') {
  return render(sessionPage(tc, search));
}

function renderedTurnSequence(container: HTMLElement): {
  nodes: HTMLElement[];
  turns: number[];
  displayNumbers: string[];
} {
  const nodes = [...container.querySelectorAll<HTMLElement>('article[data-turn]')];
  const turns = nodes.map((node) => Number(node.dataset.turn));
  const displayNumbers = nodes.map((node) => {
    const heading = node.querySelector('.txn-turn-heading')?.textContent ?? '';
    return heading.match(/\bturn\s+([1-9][0-9]*[a-z]*)\b/i)?.[1] ?? '';
  });
  return { nodes, turns, displayNumbers };
}

function assertNeverFetchedWholeSession(recordedUrls: string[], sessionId: string) {
  const wholeSessionPath = LocalRoute.GetSession.path({ id: sessionId });
  const wholeSessionHits = recordedUrls.filter((raw) => {
    const u = new URL(raw, 'http://localhost');
    return u.pathname === wholeSessionPath;
  });
  expect(wholeSessionHits).toEqual([]);
}

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  channelData = undefined;
  metadataIdentity = {};
  currentSearch = '';
  routerReplace.mockClear();
});

/** The pull request that the command at toolOnlyAt printed. */
const recordedPullRequest = (tc: PositionedReaderCase) => ({
  owner: 'storytold',
  repo: 'photocraft',
  number: 42,
  url: 'https://github.com/storytold/photocraft/pull/42',
  source: { turnIndex: tc.toolOnlyAt! + (tc.foldedBefore ?? 0), toolCallIndex: 0, toolCallId: `call-${tc.toolOnlyAt}` },
});

/** Answers the reads of a session opened at a link. A part waits for what `held` returns for it, which can be its answer. */
function stubLinkedReads(tc: PositionedReaderCase, held: (part: number) => Promise<void> | Response | undefined, listHeld?: Promise<void>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const { pathname, searchParams } = new URL(String(input), 'http://localhost');
    if (pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) return Response.json(makeOutline(tc));
    if (tc.source && pathname === LocalRoute.GetSessionPullRequests.path({ id: tc.sessionId })) {
      return Response.json({ pullRequests: [], unverified_pull_requests: [recordedPullRequest(tc)] });
    }
    if (pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
      if (tc.source?.notice && tc.source.place === undefined && searchParams.has('anchor')) return Response.json({ error: 'could not read' }, { status: 500 });
      return Response.json(makeWindow(tc, searchParams.get('anchor')));
    }
    if (pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
      await listHeld;
      return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
    }
    const part = pathname.match(/\/transcript\/segments\/(\d+)$/);
    if (part) {
      const index = Number(part[1]);
      const answer = await held(index);
      if (answer) return answer;
      return Response.json({
        context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments),
        partition: { kind: TranscriptSegmentPartitionKind.Main },
        index,
        rows: makeSegmentRows(tc, index),
        byteLength: tc.turnsPerSegment * 64,
        hasOlder: index > 0,
        hasNewer: index < tc.totalSegments - 1,
      });
    }
    return Response.json({ error: 'unexpected' }, { status: 404 });
  }));
}

const turnsOnPage = (root: ParentNode) => [...root.querySelectorAll('article[data-turn]')];

/**
 * jsdom has no layout and its scrollTo does nothing, so the viewer's own landing would never show.
 * Here every turn on the page stands `height` below the one before it, so turns that arrive above
 * move the rest down. What is inside a turn stands where the turn does, and a scroll moves the stream.
 * The line that says how much is loaded has a place too: when it appears the viewer corrects the scroll.
 */
function mockLayout(height: number) {
  const placeOf = (element: Element) => {
    const turn = element.closest('article[data-turn]');
    return turn === null ? null : turnsOnPage(turn.closest('.txn-stream') ?? document).indexOf(turn);
  };
  const spies = [
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
      const box = (top: number, tall: number) => (
        { top, bottom: top + tall, left: 0, right: 800, width: 800, height: tall, x: 0, y: top, toJSON: () => ({}) } as DOMRect
      );
      if (this.classList.contains('txn-stream')) return box(0, 600);
      const place = placeOf(this);
      return place === null ? box(0, 0) : box(place * height - (this.closest('.txn-stream')?.scrollTop ?? 0), height);
    }),
    vi.spyOn(HTMLElement.prototype, 'offsetTop', 'get').mockImplementation(function (this: HTMLElement) {
      if (this.classList.contains('txn-overview-card')) return 12;
      return this.matches('article[data-turn]') ? (placeOf(this) ?? 0) * height : 0;
    }),
    vi.spyOn(Element.prototype, 'scrollTo').mockImplementation(function (this: Element, options?: ScrollToOptions | number) {
      if (typeof options !== 'object') return;
      this.scrollTop = Math.max(0, options.top ?? this.scrollTop);
      this.dispatchEvent(new Event('scroll'));
    } as typeof Element.prototype.scrollTo),
  ];
  return () => { for (const spy of spies) spy.mockRestore(); };
}

/** One turn to a screen. */
const TURN_HEIGHT = 1000;
/** The turn at the top of the stream; the viewer leaves a small space above it. */
function turnAtTop(container: HTMLElement): number {
  const place = Math.round(container.querySelector<HTMLElement>('.txn-stream')!.scrollTop / TURN_HEIGHT);
  return Number(turnsOnPage(container)[place]?.getAttribute('data-turn'));
}

describe('SessionDetailV2 progressive positioned reader (positioned_reader.yaml)', () => {
  const fixture = loadFixture();
  const byName = new Map(fixture.cases.map((c) => [c.name, c]));

  it('first_paint_2a_outline_then_2b_segment_0_preserves_order_and_styling', async () => {
    const tc = byName.get('first_paint_2a_outline_then_2b_segment_0_preserves_order_and_styling')!;
    window.localStorage.setItem('peasant.transcript.filter-intent', JSON.stringify({ version: 1, system: true }));
    const seg0Gate = deferred();
    const recordedUrls: string[] = [];

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        await seg0Gate.promise;
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: true,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);

    // Before segment 0 resolves, 2A outline paints loading turn shells in exact
    // order with display numbers, compaction boundary, and subagent shell.
    await waitFor(() => {
      expect(view.container.querySelectorAll(`article[data-turn][data-content-state="${TurnContentState.Loading}"]`).length).toBe(tc.turnsPerSegment);
    });
    const before = renderedTurnSequence(view.container);
    expect(before.turns).toEqual([0, 1, 2, 3]);
    expect(before.displayNumbers).toEqual(tc.expectedDisplayNumbers);
    expect(view.container.querySelector(`article[data-turn="${tc.compactionAt}"] [data-compaction]`)).not.toBeNull();
    expect(view.container.querySelector(`article[data-turn="${tc.subagentAt}"] [data-subagent-shell="agent-a1b2c3"]`)).not.toBeNull();
    // Both outline and segment 0 were requested in parallel at mount.
    expect(recordedUrls.some((u) => u.includes(LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })))).toBe(true);
    expect(recordedUrls.some((u) => u.includes(LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })))).toBe(true);

    // Release 2B segment 0 and confirm loading shells upgrade in place with
    // identical DOM nodes, turn order, display numbers, and subagent card.
    await act(async () => { seg0Gate.resolve(); });
    await waitFor(() => {
      expect(view.container.querySelectorAll(`[data-content-state="${TurnContentState.Loading}"]`).length).toBe(0);
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });
    const after = renderedTurnSequence(view.container);
    expect(after.turns).toEqual([0, 1, 2, 3]);
    expect(after.displayNumbers).toEqual(tc.expectedDisplayNumbers);
    expect(after.nodes.length).toBe(before.nodes.length);
    for (let i = 0; i < before.nodes.length; i++) {
      expect(after.nodes[i]).toBe(before.nodes[i]);
    }
    expect(view.container.querySelector(`article[data-turn="${tc.compactionAt}"] [data-compaction]`)).not.toBeNull();
    expect(view.container.querySelector(`article[data-turn="${tc.subagentAt}"]`)?.textContent).toContain('Task');
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
  });

  it('positioned_prelude_renders_projected_owner_and_producer_adapter', async () => {
    const tc = byName.get('first_paint_2a_outline_then_2b_segment_0_preserves_order_and_styling')!;
    const village = artifactIdentityCases.find((entry) => entry.name === 'village-with-username')!;
    metadataIdentity = { owner: village.identity, adapterVersion: 3 };
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const parsed = new URL(String(input), 'http://localhost');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: true,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);
    await waitFor(() => {
      expect(within(view.container).getByTestId(SessionDetailTestId.Owner.wire)).toHaveTextContent(village.ownerText);
    });
    expect(within(view.container).getByTestId(SessionDetailTestId.Owner.wire)).toHaveAttribute('data-owner', village.ownerText);
    expect(within(view.container).getByTestId(SessionDetailTestId.AdapterVersion.wire)).toHaveTextContent('producer adapter v3');
  });

  // The same relationship sets as the inline transcript's mounted route test.
  // A positioned read serves only turns, so these rows come from the header.
  it.each(contextNavigation.cases)('says where the session came from: $name', async (relation) => {
    const tc = byName.get('codex_resume_renders_inline_provenance_marker_with_no_earlier_button')!;
    metadataIdentity = {
      relationships: relation.relationships,
      relationshipNavigation: relation.navigation,
      earlierHistory: [EarlierHistoryState.UncertainMigrated],
    };
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const { pathname } = new URL(String(input), 'http://localhost');
      if (pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) return Response.json(makeOutline(tc));
      if (pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) return Response.json(makeWindow(tc, null));
      if (pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      if (pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: false,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);
    await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
    const rows = [...view.container.querySelectorAll('.txn-context-source')].map((row) => ({
      label: row.querySelector('.txn-context-row span')?.textContent ?? null,
      action: row.querySelector('.txn-context-link')?.textContent ?? null,
      status: row.querySelector('.txn-context-status')?.textContent ?? null,
      note: row.querySelector('.txn-context-note')?.textContent ?? null,
    }));
    expect(rows).toEqual(relation.expectedRows.map(({ link: _target, ...row }) => row));
  });

  it('fast_2b_segment_0_renders_directly_without_skeleton_flash', async () => {
    const tc = byName.get('fast_2b_segment_0_renders_directly_without_skeleton_flash')!;
    const outlineGate = deferred();
    const recordedUrls: string[] = [];
    const observedLoadingNodes: Element[] = [];

    const observer = new MutationObserver((records) => {
      for (const record of records) {
        if (record.type === 'attributes' && record.target instanceof Element) {
          if (record.target.getAttribute('data-content-state') === TurnContentState.Loading) {
            observedLoadingNodes.push(record.target);
          }
        }
        if (record.type === 'childList') {
          for (const added of record.addedNodes) {
            if (!(added instanceof Element)) continue;
            if (added.getAttribute('data-content-state') === TurnContentState.Loading) {
              observedLoadingNodes.push(added);
            }
            for (const nested of added.querySelectorAll(`[data-content-state="${TurnContentState.Loading}"]`)) {
              observedLoadingNodes.push(nested);
            }
          }
        }
      }
    });
    observer.observe(document.body, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ['data-content-state'],
    });

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        await outlineGate.promise;
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: true,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    try {
      const view = mountSession(tc);
      await waitFor(() => {
        expect(view.container.textContent).toContain('segment 0 turn 0 content');
      });
      await act(async () => { outlineGate.resolve(); });
      expect(observedLoadingNodes).toHaveLength(0);
      assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
    } finally {
      observer.disconnect();
    }
  });

  it('codex_resume_renders_inline_provenance_marker_with_no_earlier_button', async () => {
    const tc = byName.get('codex_resume_renders_inline_provenance_marker_with_no_earlier_button')!;
    const recordedUrls: string[] = [];

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        return Response.json({
          context: makeContext(tc, tc.turnsPerSegment, 1),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: false,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);
    await waitFor(() => {
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });
    expect(view.container.querySelector('[data-resume-boundary]')).not.toBeNull();
    // No unconditional earlier-history button on Codex resumed sessions.
    const buttons = [...view.container.querySelectorAll('button')].map((b) => (b.textContent ?? '').toLowerCase());
    expect(buttons.some((label) => label.includes('earlier history'))).toBe(false);
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
  });

  it('opencode_fork_opens_at_fork_turn_and_loads_parent_history_on_click', async () => {
    const tc = byName.get('opencode_fork_opens_at_fork_turn_and_loads_parent_history_on_click')!;
    const recordedUrls: string[] = [];

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      const partition = parsed.searchParams.get('partition');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        const kind = partition === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeDirectory(tc, kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        const isHist = partition === TranscriptSegmentPartitionKind.History;
        return Response.json({
          context: makeContext(tc, isHist ? (tc.historySectionTurns ?? 2) : tc.turnsPerSegment, 1),
          partition: isHist
            ? { kind: TranscriptSegmentPartitionKind.History, sectionIndex: 0 }
            : { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0, isHist),
          byteLength: (isHist ? (tc.historySectionTurns ?? 2) : tc.turnsPerSegment) * 64,
          hasOlder: false,
          hasNewer: false,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);
    await waitFor(() => {
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });

    // Find Fairtrade's earlier-history disclosure control and open it.
    const historyToggle = await waitFor(() => {
      const btn = view.container.querySelector<HTMLButtonElement>('button.txn-earlier-toggle');
      if (!btn) throw new Error('expected fork earlier-history disclosure button');
      return btn;
    });
    fireEvent.click(historyToggle);

    await waitFor(() => {
      expect(view.container.textContent).toContain('parent history turn 0');
    });
    expect(recordedUrls.some((u) => u.includes(`partition=${TranscriptSegmentPartitionKind.History}`) && u.includes('section=0'))).toBe(true);
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
  });

  it('never_fetches_whole_session_on_mount_scroll_jump_or_fork_load', async () => {
    const tc = byName.get('never_fetches_whole_session_on_mount_scroll_jump_or_fork_load')!;
    const recordedUrls: string[] = [];

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      const partition = parsed.searchParams.get('partition');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        const kind = partition === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeDirectory(tc, kind));
      }
      const segMatch = parsed.pathname.match(/\/transcript\/segments\/(\d+)$/);
      if (segMatch) {
        const segIdx = Number(segMatch[1]);
        const isHist = partition === TranscriptSegmentPartitionKind.History;
        return Response.json({
          context: makeContext(tc, isHist ? (tc.historySectionTurns ?? 2) : tc.totalSegments * tc.turnsPerSegment, isHist ? 1 : tc.totalSegments),
          partition: isHist
            ? { kind: TranscriptSegmentPartitionKind.History, sectionIndex: 0 }
            : { kind: TranscriptSegmentPartitionKind.Main },
          index: segIdx,
          rows: makeSegmentRows(tc, segIdx, isHist),
          byteLength: (isHist ? (tc.historySectionTurns ?? 2) : tc.turnsPerSegment) * 64,
          hasOlder: segIdx > 0,
          hasNewer: !isHist && segIdx < tc.totalSegments - 1,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const restoreLayout = mockLayout(10);

    try {
      const view = mountSession(tc, `?turn=${tc.requestedTurn}`);
      await waitFor(() => {
        expect(view.container.textContent).toContain(`segment ${tc.targetSegment} turn ${tc.requestedTurn} content`);
      });

      // Verify the mounted viewer actually landed on turn 420 and scrolled it into view.
      await waitFor(() => {
        const stream = view.container.querySelector<HTMLElement>('.txn-stream');
        const targetRow = view.container.querySelector<HTMLElement>(`article[data-turn="${tc.requestedTurn}"]`);
        expect(stream).not.toBeNull();
        expect(targetRow).not.toBeNull();
        const top = targetRow!.getBoundingClientRect().top;
        expect(top).toBeGreaterThanOrEqual(0);
        expect(top).toBeLessThan(stream!.getBoundingClientRect().height);
      });

      // Only W_d (segment 0) and W_t (segment 21) were fetched for the deep link.
      const mainSegmentOrdinals = new Set<number>();
      for (const raw of recordedUrls) {
        const u = new URL(raw, 'http://localhost');
        if (u.searchParams.get('partition') === TranscriptSegmentPartitionKind.History) continue;
        const m = u.pathname.match(/\/transcript\/segments\/(\d+)$/);
        if (m) mainSegmentOrdinals.add(Number(m[1]));
      }
      expect([...mainSegmentOrdinals].sort((a, b) => a - b)).toEqual([0, tc.targetSegment!]);

      // Also open fork history and confirm still zero whole-session GETs.
      const historyToggle = view.container.querySelector<HTMLButtonElement>('button.txn-earlier-toggle');
      if (historyToggle) {
        fireEvent.click(historyToggle);
        await waitFor(() => {
          expect(view.container.textContent).toContain('parent history turn 0');
        });
      }
      assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
    } finally {
      restoreLayout();
    }
  });

  it('opens_at_the_top_when_no_turn_is_asked_for', async () => {
    const tc = byName.get('opens_at_the_top_when_no_turn_is_asked_for')!;
    metadataIdentity = { diagnostics: { partial: true } };
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const { pathname } = new URL(String(input), 'http://localhost');
      if (pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) return Response.json(makeOutline(tc));
      if (pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) return Response.json(makeWindow(tc, null));
      if (pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      if (pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        return Response.json({
          context: makeContext(tc, tc.turnsPerSegment, 1),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: false,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));
    // every turn stands under the notes, so a jump to one of them scrolls the notes away
    const offsetSpy = vi.spyOn(HTMLElement.prototype, 'offsetTop', 'get').mockImplementation(function (this: HTMLElement) {
      return this.matches('[data-turn]') ? 200 + Number(this.dataset.turn) * 10 : 0;
    });
    const tops: number[] = [];
    const scrollSpy = vi.spyOn(Element.prototype, 'scrollTo').mockImplementation(((options?: ScrollToOptions) => {
      tops.push(options?.top ?? 0);
    }) as typeof Element.prototype.scrollTo);

    try {
      const view = mountSession(tc);
      await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
      await waitFor(() => expect(tops.length).toBeGreaterThan(0));
      await act(async () => { await new Promise((settle) => setTimeout(settle, 50)); });
      expect(view.container.querySelector('[data-partial-evidence-notice]')).not.toBeNull();
      expect(new Set(tops)).toEqual(new Set([0]));
    } finally {
      offsetSpy.mockRestore();
      scrollSpy.mockRestore();
    }
  });

  it.each(fixture.cases.filter((c) => c.link && c.toolOnlyAt === undefined && c.link.readerMoves === undefined))('$name', async (tc) => {
    const link = tc.link!;
    const slowPart = deferred();
    let fails = link.latePartFails === true;
    stubLinkedReads(tc, (part) => {
      if (part === link.latePart && fails) return Response.json({ error: 'could not read' }, { status: 500 });
      return (link.slowPart && part > 0) || part === link.latePart ? slowPart.promise : undefined;
    });
    const restoreLayout = mockLayout(TURN_HEIGHT);

    try {
      const search = `?turn=${tc.requestedTurn}`;
      const view = mountSession(tc, link.hiddenCategory ? '' : search);
      if (link.hiddenCategory) {
        await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
        await openFilters();
        fireEvent.click(screen.getByRole('checkbox', { name: new RegExp(`^${link.hiddenCategory}`) }));
        view.rerender(sessionPage(tc, search));
      }
      await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
      const opensAt = link.opensAt ?? 0;
      if (link.slowPart) {
        // until that part arrives the page neither opens another turn nor says anything is missing
        await act(async () => { await new Promise((settle) => setTimeout(settle, 100)); });
        expect(turnAtTop(view.container)).toBe(0);
        expect(view.container.querySelector('[role="alert"]')).toBeNull();
        await act(async () => { slowPart.resolve(); });
      }
      if (link.latePart !== undefined) {
        // the linked turn opens without waiting for the turns that go above it
        await waitFor(() => expect(turnAtTop(view.container)).toBe(link.opensAt));
        await act(async () => { slowPart.resolve(); });
        if (fails) {
          const retry = await waitFor(() => {
            const button = view.container.querySelector<HTMLButtonElement>('[data-read-failure] button.txn-read-action');
            if (!button) throw new Error('expected the button that reads the part again');
            return button;
          });
          fails = false;
          // asking for the part again is not reading on
          fireEvent.pointerDown(retry);
          fireEvent.touchStart(retry);
          fireEvent.keyDown(retry, { key: 'Enter' });
          fireEvent.click(retry);
        }
        await waitFor(() => expect(view.container.querySelector(`article[data-turn="${link.latePart! * tc.turnsPerSegment}"]`)).not.toBeNull());
      }
      await waitFor(() => expect(turnAtTop(view.container)).toBe(opensAt));
      if (link.opensAt === undefined) expect(view.container.querySelector('article[data-turn]')?.getAttribute('data-turn')).toBe('0');
      await act(async () => { await new Promise((settle) => setTimeout(settle, 50)); });
      expect(turnAtTop(view.container)).toBe(opensAt);
      const current = [...view.container.querySelectorAll('article[data-turn]:has(.txn-active)')];
      // a system turn is one compact row with no card to mark; at the top the first turn is current
      expect(current.map((row) => Number(row.getAttribute('data-turn')))).toEqual(opensAt === tc.systemAt ? [] : [opensAt]);

      expect(view.container.textContent).not.toContain('opened the nearest user turn');
      if (link.hiddenCategory) {
        // with the filter off again, the same link opens at the turn it names
        fireEvent.click(screen.getByRole('checkbox', { name: new RegExp(`^${link.hiddenCategory}`) }));
        view.rerender(sessionPage(tc));
        await act(async () => { await new Promise((settle) => setTimeout(settle, 50)); });
        view.rerender(sessionPage(tc, search));
        await waitFor(() => expect(turnAtTop(view.container)).toBe(link.requestedPosition));
      }
      if (link.notice) {
        expect(view.container.textContent).toContain(link.notice);
        expect(view.container.textContent).toContain(`this session has no turn ${tc.requestedTurn}, so it opened at the top.`);
        fireEvent.click(within(view.container).getByRole('button', { name: link.action }));
        expect(routerReplace).toHaveBeenCalledWith(`/projects/${PROJECT_HASH}/session`);
      } else {
        expect(view.container.textContent).not.toContain("that turn isn't here");
      }
    } finally {
      restoreLayout();
    }
  });

  it.each(fixture.cases.filter((c) => c.link?.readerMoves !== undefined))('$name', async (tc) => {
    const link = tc.link!;
    const moves = link.readerMoves!;
    const heldPart = deferred();
    let stale = false;
    stubLinkedReads(tc, (part) => {
      if (stale) return Response.json({ error: 'stale representation' }, { status: 409 });
      return part === link.latePart || (link.slowPart && part > 0) ? heldPart.promise : undefined;
    });
    const restoreLayout = mockLayout(TURN_HEIGHT);

    try {
      const search = `?turn=${tc.requestedTurn}`;
      const view = mountSession(tc, search);
      const settle = () => act(async () => { await new Promise((done) => setTimeout(done, 100)); });
      const stream = () => view.container.querySelector<HTMLElement>('.txn-stream')!;
      await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
      if (!moves.beforeLanding) await waitFor(() => expect(turnAtTop(view.container)).toBe(link.opensAt));
      await settle();

      act(() => {
        if (moves.stepsBack) fireEvent.keyDown(window, { key: 'k' });
        else if (moves.pressesTurn) fireEvent.pointerDown(view.container.querySelector('article[data-turn] .txn-turn')!);
        else {
          if (moves.dragsScrollbar) fireEvent.pointerDown(stream());
          else fireEvent.wheel(stream());
          stream().scrollTop = moves.to * TURN_HEIGHT;
          fireEvent.scroll(stream());
        }
      });
      await settle();
      await act(async () => { heldPart.resolve(); });
      await waitFor(() => expect(view.container.textContent).toContain(`turn ${link.opensAt} content`));
      if (link.latePart !== undefined) await waitFor(() => expect(view.container.querySelector(`article[data-turn="${link.latePart! * tc.turnsPerSegment}"]`)).not.toBeNull());
      await settle();
      expect(turnAtTop(view.container)).toBe(moves.to);

      if (!moves.beforeLanding) {
        // the session changed: everything is read again, and the reader still isn't taken back
        stale = true;
        fireEvent.click(view.container.querySelector<HTMLButtonElement>('[data-segment-boundary] button')!);
        const reload = await waitFor(() => {
          const button = view.container.querySelector<HTMLButtonElement>(`[data-read-failure="${PositionedReadFailureKind.Stale}"] button`);
          if (!button) throw new Error('expected the button that reads the session again');
          return button;
        });
        stale = false;
        // with every turn gone the reader is at the top
        stream().scrollTop = 0;
        fireEvent.click(reload);
        await waitFor(() => expect(view.container.textContent).toContain(`turn ${link.opensAt} content`));
        await settle();
        expect(turnAtTop(view.container)).toBe(0);
      }

      // the same link, opened again, opens its turn
      view.rerender(sessionPage(tc));
      await settle();
      view.rerender(sessionPage(tc, search));
      await waitFor(() => expect(turnAtTop(view.container)).toBe(link.opensAt));
    } finally {
      restoreLayout();
    }
  });

  it.each(fixture.cases.filter((c) => c.link && c.toolOnlyAt !== undefined))('$name', async (tc) => {
    const link = tc.link!;
    const content = deferred();
    let linked = !link.hiddenCategory;
    let busy = link.busyFirst === true;
    stubLinkedReads(tc, () => {
      if (busy) return Response.json({ error: 'busy' }, { status: 503, headers: { 'Retry-After': '1' } });
      return linked ? content.promise : undefined;
    });
    const restoreLayout = mockLayout(TURN_HEIGHT);

    try {
      const search = `?turn=${tc.requestedTurn}`;
      const view = mountSession(tc, linked ? search : '');
      const marked = () => [...view.container.querySelectorAll('article[data-turn]:has(.txn-active)')].map((row) => Number(row.getAttribute('data-turn')));
      if (link.hiddenCategory) {
        await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
        await openFilters();
        fireEvent.click(screen.getByRole('checkbox', { name: new RegExp(`^${link.hiddenCategory}`) }));
        linked = true;
        view.rerender(sessionPage(tc, search));
      }

      // the rows are here without their content, so nothing can say yet where the turn will be drawn
      await waitFor(() => expect(view.container.querySelectorAll(`[data-content-state="${TurnContentState.Loading}"]`)).toHaveLength(tc.turnsPerSegment));
      if (busy) await waitFor(() => expect(view.container.querySelector(`[data-read-failure="${PositionedReadFailureKind.Busy}"]`)).not.toBeNull());
      busy = false;
      await act(async () => { await new Promise((settle) => setTimeout(settle, 50)); });
      expect(turnAtTop(view.container)).toBe(0);
      expect(marked()).not.toContain(tc.toolOnlyAt);

      await act(async () => { content.resolve(); });
      if (link.opensCall) await waitFor(() => expect(view.container.textContent).toContain(recordedCommand.output), { timeout: 4000 });
      await waitFor(() => expect(turnAtTop(view.container)).toBe(link.opensAt));
      await act(async () => { await new Promise((settle) => setTimeout(settle, 50)); });
      expect(turnAtTop(view.container)).toBe(link.opensAt);
      if (!link.opensCall) expect(marked()).toEqual([link.opensAt]);
    } finally {
      restoreLayout();
    }
  });

  it.each(fixture.cases.filter((c) => c.source !== undefined))('$name', async (tc) => {
    const { readsPart, partFails, readsOn, laterPart, listLate, notice } = tc.source!;
    const list = deferred();
    const part = deferred();
    const partsRead: number[] = [];
    let fails = partFails === true;
    stubLinkedReads(tc, (index) => {
      partsRead.push(index);
      if (index !== readsPart) return undefined;
      return fails ? Response.json({ error: 'could not read' }, { status: 500 }) : part.promise;
    }, listLate ? list.promise : undefined);
    const placesAsked = () => vi.mocked(fetch).mock.calls.filter(([url]) => new URL(String(url), 'http://localhost').searchParams.has('anchor')).length;
    const restoreLayout = mockLayout(TURN_HEIGHT);

    try {
      const view = mountSession(tc);
      const settle = () => act(async () => { await new Promise((done) => setTimeout(done, 50)); });
      await waitFor(() => expect(view.container.textContent).toContain('segment 0 turn 0 content'));
      await waitFor(pullRequestEvidence);
      await settle();
      showWhereRecorded();

      if (listLate) {
        await waitFor(() => expect(placesAsked()).toBe(1));
        await settle();
        expect(partsRead).not.toContain(readsPart);
        await act(async () => { list.resolve(); });
      }
      if (notice) {
        await act(async () => { part.resolve(); });
        await waitFor(() => expect(screen.getByText(notice)).toBeInTheDocument());
        expect(turnAtTop(view.container)).toBe(0);
        if (laterPart !== undefined) {
          fireEvent.click([...view.container.querySelectorAll<HTMLButtonElement>('[data-segment-boundary] button')].at(-1)!);
          await waitFor(() => expect(partsRead).toContain(laterPart));
          await waitFor(() => expect(view.container.textContent).toContain(recordedCommand.command));
          await settle();
          expect(view.container.textContent).not.toContain(recordedCommand.output);
          expect(turnAtTop(view.container)).toBe(0);
        }
        return;
      }
      if (readsOn) {
        const retry = await waitFor(() => {
          const button = view.container.querySelector<HTMLButtonElement>('[data-read-failure] button.txn-read-action');
          if (!button) throw new Error('expected the button that reads the part again');
          return button;
        });
        const stream = view.container.querySelector<HTMLElement>('.txn-stream')!;
        act(() => {
          fireEvent.wheel(stream);
          stream.scrollTop = 2 * TURN_HEIGHT;
          fireEvent.scroll(stream);
        });
        await settle();
        fails = false;
        fireEvent.click(retry);
        await act(async () => { part.resolve(); });
        await waitFor(() => expect(view.container.textContent).toContain(recordedCommand.command));
        await settle();
        expect(view.container.textContent).not.toContain(recordedCommand.output);
        expect(turnAtTop(view.container)).toBe(2);
        return;
      }
      if (readsPart !== undefined) {
        await waitFor(() => expect(partsRead).toContain(readsPart));
        await settle();
        // the reader stays where they are until the command is here
        expect(turnAtTop(view.container)).toBe(0);
        if (fails) {
          const retry = view.container.querySelector<HTMLButtonElement>('[data-read-failure] button.txn-read-action');
          fails = false;
          fireEvent.click(retry!);
        }
        await act(async () => { part.resolve(); });
      }
      await waitFor(() => expect(view.container.textContent).toContain(recordedCommand.output), { timeout: 4000 });
      const command = screen.getByRole('button', { name: (name) => name.includes(recordedCommand.command) });
      expect(command).toHaveAttribute('aria-expanded', 'true');
      await waitFor(() => expect(command).toHaveFocus());
      // only the part with the command is read for it
      expect(new Set(partsRead)).toEqual(new Set(readsPart === undefined ? [0] : [0, readsPart]));
      // and the server is asked for the place once
      expect(placesAsked()).toBe(readsPart === undefined ? 0 : 1);
    } finally {
      restoreLayout();
    }
  });

  it('residency_evicts_oldest_segments_and_keeps_pinned', async () => {
    const tc = byName.get('residency_evicts_oldest_segments_and_keeps_pinned')!;
    const recordedUrls: string[] = [];

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        const kind = parsed.searchParams.get('partition') === TranscriptSegmentPartitionKind.History
          ? TranscriptSegmentPartitionKind.History
          : TranscriptSegmentPartitionKind.Main;
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), kind));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main));
      }
      const segMatch = parsed.pathname.match(/\/transcript\/segments\/(\d+)$/);
      if (segMatch) {
        const segIdx = Number(segMatch[1]);
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: segIdx,
          rows: makeSegmentRows(tc, segIdx),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: segIdx > 0,
          hasNewer: segIdx < tc.totalSegments - 1,
        });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);
    await waitFor(() => {
      expect(view.container.querySelector('article[data-turn="0"]')).not.toBeNull();
    });

    // Focus/select turn 0 in segment 0 so the mounted reader pins segment 0 via onActiveTurnChange.
    const turn0Card = view.container.querySelector<HTMLElement>('article[data-turn="0"] .txn-turn')
      ?? view.container.querySelector<HTMLElement>('article[data-turn="0"]')!;
    fireEvent.click(turn0Card);

    const residentSegments = () => new Set(
      [...view.container.querySelectorAll<HTMLElement>('article[data-turn]')].map((el) =>
        Math.floor(Number(el.dataset.turn) / tc.turnsPerSegment),
      ),
    );

    // Page sequentially through segments 1..26 via the mounted viewer's trailing segment boundary button.
    for (let seg = 1; seg <= tc.pageThroughSegment!; seg++) {
      const boundaryButtons = view.container.querySelectorAll<HTMLButtonElement>('[data-segment-boundary] button');
      const loadNext = boundaryButtons[boundaryButtons.length - 1];
      if (!loadNext) throw new Error(`expected trailing segment boundary button before loading segment ${seg}`);
      fireEvent.click(loadNext);
      const expectedFirstTurn = seg * tc.turnsPerSegment;
      await waitFor(() => {
        expect(view.container.querySelector(`article[data-turn="${expectedFirstTurn}"]`)).not.toBeNull();
      });
      const resident = residentSegments();
      expect(resident.size).toBeLessThanOrEqual(tc.maxResidentSegments!);
      expect(resident.has(tc.pinnedSegment!)).toBe(true);
    }

    const finalResident = residentSegments();
    expect(finalResident.size).toBeLessThanOrEqual(tc.maxResidentSegments!);
    expect(finalResident.has(tc.pinnedSegment!)).toBe(true);
    expect(finalResident.has(tc.pageThroughSegment!)).toBe(true);
    // Oldest unpinned segment (segment 2) was evicted to stay within the 24-segment residency budget.
    expect(finalResident.has(2)).toBe(false);
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
  });

  it('stale_representation_409_and_retryable_503_states', async () => {
    const tc = byName.get('stale_representation_409_and_retryable_503_states')!;
    const recordedUrls: string[] = [];
    let currentRep = REPRESENTATION_V1;
    let seg1Calls = 0;

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      recordedUrls.push(url);
      const parsed = new URL(url, 'http://localhost');
      if (parsed.pathname === LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })) {
        return Response.json(makeOutline(tc, currentRep));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptWindow.path({ id: tc.sessionId })) {
        return Response.json(makeWindow(tc, parsed.searchParams.get('anchor'), TranscriptSegmentPartitionKind.Main, currentRep));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegments.path({ id: tc.sessionId })) {
        return Response.json(makeDirectory(tc, TranscriptSegmentPartitionKind.Main, currentRep));
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })) {
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments, currentRep),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 0,
          rows: makeSegmentRows(tc, 0),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: false,
          hasNewer: true,
        });
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 1 })) {
        seg1Calls += 1;
        if (seg1Calls === 1) {
          return Response.json(
            { error: 'busy' },
            {
              status: 503,
              headers: { 'Retry-After': String(tc.retryAfterSeconds ?? 2) },
            },
          );
        }
        return Response.json({
          context: makeContext(tc, tc.totalSegments * tc.turnsPerSegment, tc.totalSegments, currentRep),
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          index: 1,
          rows: makeSegmentRows(tc, 1),
          byteLength: tc.turnsPerSegment * 64,
          hasOlder: true,
          hasNewer: true,
        });
      }
      if (parsed.pathname === LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 2 })) {
        return Response.json({ error: 'stale representation' }, { status: 409 });
      }
      return Response.json({ error: 'unexpected' }, { status: 404 });
    }));

    const view = mountSession(tc);
    await waitFor(() => {
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });

    // Trigger loading segment 1 -> 503 with Retry-After: 2 preserves segment 0 rows and retries.
    const loadMoreBtn = await waitFor(() => {
      const btn = view.container.querySelector<HTMLButtonElement>('[data-segment-boundary] button');
      if (!btn) throw new Error('expected load more segment button');
      return btn;
    });
    fireEvent.click(loadMoreBtn);

    await waitFor(() => {
      expect(seg1Calls).toBe(1);
      // Loaded rows from segment 0 remain visible during 503 busy state.
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });

    // Wait for automatic retry (Retry-After: 2s) and verify segment 1 loads.
    await waitFor(() => {
      expect(view.container.textContent).toContain('segment 1 turn 2 content');
    }, { timeout: 4000 });

    // Now trigger segment 2 -> 409 Conflict discards stale segments and shows reload action.
    currentRep = REPRESENTATION_V2;
    const loadSeg2Btn = await waitFor(() => {
      const btn = view.container.querySelector<HTMLButtonElement>('[data-segment-boundary] button');
      if (!btn) throw new Error('expected load segment 2 button');
      return btn;
    });
    fireEvent.click(loadSeg2Btn);

    await waitFor(() => {
      const staleNotice = view.container.querySelector(`[data-read-failure="${PositionedReadFailureKind.Stale}"]`);
      expect(staleNotice).not.toBeNull();
      expect(staleNotice?.querySelector('button.txn-read-action')).not.toBeNull();
    });
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
  });
});
