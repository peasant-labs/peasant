import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, waitFor } from '@testing-library/react';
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
  createPositionedReader,
  PositionedLanding,
  PositionedReadFailureKind,
  TurnContentState,
} from '@peasant-labs/fairtrade/ui';
import { parseTranscriptRouteQuery, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { PublishProvider } from '@/contexts/PublishContext';
import { SessionDetailV2 } from './SessionDetailV2';
import { peasantPositionedTarget, peasantPositionedTransport } from './lib/positionedTransport';

const PROJECT_HASH = 'c'.repeat(64) as ProjectHash;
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
  targetSegment?: number;
  pinnedSegment?: number;
  pageThroughSegment?: number;
  maxResidentSegments?: number;
  retryAfterSeconds?: number;
  expectedDisplayNumbers?: string[];
}

interface PositionedReaderFixture {
  requiredNames: string[];
  cases: PositionedReaderCase[];
}

function loadFixture(): PositionedReaderFixture {
  const fixture = parse(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8')) as PositionedReaderFixture;
  const names = fixture.cases.map((entry) => entry.name);
  if (
    fixture.requiredNames.length !== names.length
    || new Set(names).size !== names.length
    || fixture.requiredNames.some((name) => !names.includes(name))
  ) {
    throw new Error('positioned_reader.yaml cases and requiredNames manifest must match exactly');
  }
  return fixture;
}

let channelData: unknown;
let currentSearch = '';

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));
vi.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(currentSearch),
  usePathname: () => `/projects/${PROJECT_HASH}/session`,
  useRouter: () => ({ replace: vi.fn(), push: vi.fn() }),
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
    const role = isCompaction ? Role.System : (pos % 2 === 0 ? Role.User : Role.Assistant);
    const origin = isCompaction
      ? ContentOrigin.GeneratedSummary
      : (role === Role.User ? ContentOrigin.SubmittedInput : ContentOrigin.AgentOutput);
    const label = isHistory ? (pos === 0 ? '1' : '1a') : (tc.expectedDisplayNumbers?.[pos] ?? displayNumberFor(pos, tc.compactionAt));
    return {
      position: pos,
      recordedIndexState: TranscriptRecordedIndexState.Present,
      recordedIndex: pos,
      displayNumber: label,
      ...(isResume ? { resumeBoundary: EarlierHistoryState.UncertainMigrated } : {}),
      turn: {
        index: pos,
        role,
        entryType: isCompaction ? EntryType.System : EntryType.Text,
        depth: 0,
        content: isHistory
          ? `parent history turn ${pos}`
          : isCompaction
            ? `compacted summary at turn ${pos}`
            : `segment ${segIdx} turn ${pos} content`,
        timestamp: '2026-07-15T08:00:00Z',
        toolCalls: isSubagent
          ? [{ id: `sub-${pos}`, name: 'Task', arguments: '{"description":"inspect child"}', result: 'child done', isError: false }]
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
      const role = isCompaction ? Role.System : (pos % 2 === 0 ? Role.User : Role.Assistant);
      const label = tc.expectedDisplayNumbers?.[pos] ?? displayNumberFor(pos, tc.compactionAt);
      return {
        position: pos,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        recordedIndex: pos,
        displayNumber: label,
        role,
        entryType: EntryType.Text,
        depth: 0,
        timestampMs: 1764000000000 + pos * 1000,
        hasProse: true,
        hasToolUse: isSubagent,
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
  if (anchorParam !== null) {
    const requested = Number(anchorParam);
    const segIdx = Math.min(segCount - 1, Math.floor(requested / turnsPer));
    const firstPos = segIdx * turnsPer;
    const lastPos = firstPos + turnsPer - 1;
    return {
      context: makeContext(tc, totalTurns, segCount, representation),
      partition,
      requestedAnchor: requested,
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
    anchorPosition: 0,
    anchorTurn: 0,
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
  };
}

function mountSession(tc: PositionedReaderCase, search = '') {
  currentSearch = search;
  channelData = metadataFrame(tc);
  const routeQuery = parseTranscriptRouteQuery(new URLSearchParams(search));
  if (!routeQuery) throw new Error('route query must parse');
  return render(
    <PublishProvider>
      <SessionDetailV2
        sessionId={tc.sessionId}
        projectHash={PROJECT_HASH}
        projectName="peasant"
        routeQuery={routeQuery}
      />
    </PublishProvider>,
  );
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
  currentSearch = '';
});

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

    // Before segment 0 resolves, 2A outline paints loading turn shells and compaction boundary.
    await waitFor(() => {
      expect(view.container.querySelectorAll(`[data-content-state="${TurnContentState.Loading}"]`).length).toBeGreaterThan(0);
    });
    expect(view.container.querySelector('[data-compaction]')).not.toBeNull();
    // Both outline and segment 0 were requested in parallel at mount.
    expect(recordedUrls.some((u) => u.includes(LocalRoute.GetSessionTranscriptOutline.path({ id: tc.sessionId })))).toBe(true);
    expect(recordedUrls.some((u) => u.includes(LocalRoute.GetSessionTranscriptSegment.path({ id: tc.sessionId, index: 0 })))).toBe(true);

    // Release 2B segment 0 and confirm loading shells upgrade in place with ready content.
    await act(async () => { seg0Gate.resolve(); });
    await waitFor(() => {
      expect(view.container.querySelectorAll(`[data-content-state="${TurnContentState.Loading}"]`).length).toBe(0);
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });
    expect(view.container.querySelector('[data-compaction]')).not.toBeNull();
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
  });

  it('fast_2b_segment_0_renders_directly_without_skeleton_flash', async () => {
    const tc = byName.get('fast_2b_segment_0_renders_directly_without_skeleton_flash')!;
    const outlineGate = deferred();
    const recordedUrls: string[] = [];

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

    const view = mountSession(tc);
    await waitFor(() => {
      expect(view.container.textContent).toContain('segment 0 turn 0 content');
    });
    expect(view.container.querySelectorAll(`[data-content-state="${TurnContentState.Loading}"]`).length).toBe(0);
    await act(async () => { outlineGate.resolve(); });
    assertNeverFetchedWholeSession(recordedUrls, tc.sessionId);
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

    const view = mountSession(tc, `?turn=${tc.requestedTurn}`);
    await waitFor(() => {
      expect(view.container.textContent).toContain(`segment ${tc.targetSegment} turn ${tc.requestedTurn} content`);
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
  });

  it('residency_evicts_oldest_segments_and_keeps_pinned', async () => {
    const tc = byName.get('residency_evicts_oldest_segments_and_keeps_pinned')!;
    const recordedUrls: string[] = [];

    const mockFetch: typeof fetch = async (input) => {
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
    };

    const transport = peasantPositionedTransport(tc.sessionId, { fetchImpl: mockFetch, apiBaseUrl: '' });
    const reader = createPositionedReader({
      transport,
      target: peasantPositionedTarget(tc.sessionId, undefined),
      landing: PositionedLanding.Snapped,
    });
    await reader.start();
    reader.setPins({ focus: [tc.pinnedSegment!] });

    for (let seg = 1; seg <= tc.pageThroughSegment!; seg++) {
      await reader.loadSegment(seg);
      const snap = reader.getSnapshot();
      expect(snap.segments.size).toBeLessThanOrEqual(tc.maxResidentSegments!);
      expect(snap.segments.has(tc.pinnedSegment!)).toBe(true);
    }

    const finalSnap = reader.getSnapshot();
    expect(finalSnap.segments.size).toBeLessThanOrEqual(tc.maxResidentSegments!);
    expect(finalSnap.segments.has(tc.pinnedSegment!)).toBe(true);
    expect(finalSnap.segments.has(tc.pageThroughSegment!)).toBe(true);
    // Oldest unpinned segment (e.g. segment 2) was evicted to stay within residency budget.
    expect(finalSnap.segments.has(2)).toBe(false);
    reader.dispose();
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
