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
  PageSize,
  Role,
  SegmentedReadAPIVersion,
  TranscriptNativePresence,
  TranscriptReadTransportKind,
  TranscriptReadValidation,
  TranscriptRecordedIndexState,
  TranscriptSegmentPartitionKind,
  TranscriptUsagePresence,
  parseServerMessageRaw,
  zSessionDetailReadPayload,
} from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { parseTranscriptRouteQuery, transcriptHref, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { PublishProvider } from '@/contexts/PublishContext';
import { SESSION_DETAIL_ACTIONS, SessionDetailV2 } from './SessionDetailV2';
import {
  downloadSessionJson,
  SessionDownloadErrorCode,
  type SessionDownloadError,
  type SessionJsonFile,
} from './lib/downloadSessionJson';
import { writeTranscriptReadingState } from './lib/transcriptReadingState';

const PROJECT_HASH = 'd'.repeat(64) as ProjectHash;
const FIXTURE_PATH = 'src/components/session-detail/v2/testdata/progressive_subagents_and_export.yaml';
const MANIFEST_PATH = 'src/components/session-detail/v2/testdata/progressive_subagents_and_export.manifest.yaml';
const REPRESENTATION = 'generation:gen-progressive-subagents';

interface ProgressiveCase {
  name: string;
  sessionId: string;
  harness: Harness;
  revision: string;
  serverRevision?: string;
  diagnosticsPartial: boolean;
  childSessionCount: number;
  totalTurns: number;
  expectedFirstTurnText?: string;
  page1ChildCount?: number;
  page2ChildCount?: number;
  spawningChildIds?: string[];
  retainedUnknownCount?: number;
  earlierHistoryCount?: number;
  savedActiveTurn?: number;
}

interface ProgressiveManifest {
  requiredNames: string[];
}

interface ProgressiveFixture {
  cases: ProgressiveCase[];
}

function loadFixtures(): ProgressiveCase[] {
  const manifest = parse(readFileSync(resolve(process.cwd(), MANIFEST_PATH), 'utf8')) as ProgressiveManifest;
  const fixture = parse(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8')) as ProgressiveFixture;
  const names = fixture.cases.map((entry) => entry.name);
  if (
    new Set(manifest.requiredNames).size !== manifest.requiredNames.length
    || manifest.requiredNames.length !== names.length
    || new Set(names).size !== names.length
    || manifest.requiredNames.some((name) => !names.includes(name))
  ) {
    throw new Error('progressive_subagents_and_export.yaml cases and manifest requiredNames must match exactly');
  }
  return fixture.cases;
}

let channelData: unknown;
const pushSpy = vi.fn();
const replaceSpy = vi.fn();

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));
vi.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(''),
  usePathname: () => `/projects/${PROJECT_HASH}/session`,
  useRouter: () => ({ replace: replaceSpy, push: pushSpy }),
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

function deferred<T = void>(): { promise: Promise<T>; resolve: (value: T) => void } {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
}

function makeOpeningDetailFrame(tc: ProgressiveCase) {
  const frame = {
    type: 'session_detail',
    data: {
      id: tc.sessionId,
      harness: tc.harness,
      startTime: '2026-11-29T10:00:00Z',
      endTime: '2026-11-29T10:15:00Z',
      durationMins: 15,
      totalTokens: 2000,
      tokensIn: 1200,
      tokensOut: 800,
      turnCount: tc.totalTurns,
      conversationTurnCount: tc.totalTurns,
      toolCallCount: tc.spawningChildIds?.length ?? 0,
      turns: [],
      project: 'peasant',
      model: 'claude-sonnet-4-5',
      title: `Session ${tc.name}`,
      revision: tc.revision,
      childSessionCount: tc.childSessionCount,
      ...(tc.diagnosticsPartial ? { diagnostics: { partial: true } } : {}),
    },
  };
  // Verify the opening metadata-only frame passes the real schema WS parser.
  const raw = JSON.stringify(frame);
  expect(() => parseServerMessageRaw(raw)).not.toThrow();
  return frame.data;
}

function makeReadContext(tc: ProgressiveCase) {
  return {
    transport: { kind: TranscriptReadTransportKind.LocalSession, sessionId: tc.sessionId },
    contentSessionId: tc.sessionId,
    protocolVersion: SegmentedReadAPIVersion,
    revision: tc.revision,
    representation: REPRESENTATION,
    harness: tc.harness,
    totalTurns: tc.totalTurns,
    totalConversationTurns: tc.totalTurns,
    totalSegments: 1,
    validation: TranscriptReadValidation.ServedLegacy,
    nativePresence: TranscriptNativePresence.Absent,
  };
}

function makeOutline(tc: ProgressiveCase) {
  const spawning = tc.spawningChildIds ?? [];
  return {
    sessionId: tc.sessionId,
    revision: tc.revision,
    representation: REPRESENTATION,
    hasMore: false,
    rows: Array.from({ length: tc.totalTurns }, (_, pos) => {
      const isUser = pos % 2 === 0;
      const childIdx = !isUser ? Math.floor(pos / 2) : -1;
      const childId = childIdx >= 0 && childIdx < spawning.length ? spawning[childIdx] : undefined;
      return {
        position: pos,
        recordedIndex: pos,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        displayNumber: isUser ? String(Math.floor(pos / 2) + 1) : `${Math.floor(pos / 2) + 1}a`,
        role: isUser ? Role.User : Role.Assistant,
        entryType: EntryType.Text,
        depth: 0,
        timestampMs: 1764000000000 + pos * 1000,
        hasProse: true,
        hasThinking: false,
        hasToolUse: Boolean(childId),
        isError: false,
        compaction: false,
        resumeBoundary: false,
        ...(childId ? { toolNames: ['Task'], subagentStubs: [{ subagentSessionId: childId }] } : {}),
      };
    }),
  };
}

function makeSegment0(tc: ProgressiveCase) {
  const spawning = tc.spawningChildIds ?? [];
  return {
    context: makeReadContext(tc),
    partition: { kind: TranscriptSegmentPartitionKind.Main },
    index: 0,
    byteLength: 512,
    hasOlder: false,
    hasNewer: false,
    rows: Array.from({ length: tc.totalTurns }, (_, pos) => {
      const isUser = pos % 2 === 0;
      const childIdx = !isUser ? Math.floor(pos / 2) : -1;
      const childId = childIdx >= 0 && childIdx < spawning.length ? spawning[childIdx] : undefined;
      const content = pos === 0 && tc.expectedFirstTurnText
        ? tc.expectedFirstTurnText
        : isUser
          ? `user prompt turn ${pos}`
          : childId
            ? `delegated work to subagent ${childId}`
            : `assistant response turn ${pos}`;
      return {
        position: pos,
        recordedIndex: pos,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        displayNumber: isUser ? String(Math.floor(pos / 2) + 1) : `${Math.floor(pos / 2) + 1}a`,
        ...(childId ? { subagentStubs: [{ subagentSessionId: childId }] } : {}),
        turn: {
          index: pos,
          role: isUser ? Role.User : Role.Assistant,
          entryType: EntryType.Text,
          depth: 0,
          content,
          timestamp: `2026-11-29T10:${String(pos).padStart(2, '0')}:00Z`,
          toolCalls: childId
            ? [{ id: `sub-${pos}`, name: 'Task', arguments: '{"description":"inspect child"}', result: 'child done', isError: false }]
            : [],
          provenance: {
            origin: isUser ? ContentOrigin.SubmittedInput : ContentOrigin.AgentOutput,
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
    }),
  };
}

function makeDirectory(tc: ProgressiveCase) {
  return {
    context: makeReadContext(tc),
    partition: { kind: TranscriptSegmentPartitionKind.Main },
    usagePresent: TranscriptUsagePresence.Empty,
    segments: [{
      index: 0,
      sourceFirstPosition: 0,
      sourceLastPosition: tc.totalTurns - 1,
      firstTurn: 0,
      lastTurn: tc.totalTurns - 1,
      byteLength: 512,
      conversationTurns: { before: 0, count: tc.totalTurns },
    }],
  };
}

function makeWindow(tc: ProgressiveCase) {
  return {
    context: makeReadContext(tc),
    partition: { kind: TranscriptSegmentPartitionKind.Main },
    anchorPosition: 0,
    anchorTurn: 0,
    anchorSegment: 0,
    span: 10,
    firstPosition: 0,
    lastPosition: tc.totalTurns - 1,
    segments: [0],
    hasOlder: false,
    hasNewer: false,
  };
}

function makeChildrenPage(tc: ProgressiveCase, page: number, count: number, total: number, hasMore: boolean) {
  const startIndex = (page - 1) * PageSize.P25;
  const spawning = tc.spawningChildIds ?? [];
  return {
    parentSessionId: tc.sessionId,
    page,
    perPage: PageSize.P25,
    total,
    hasMore,
    items: Array.from({ length: count }, (_, idx) => {
      const globalIdx = startIndex + idx;
      const id = globalIdx < spawning.length
        ? spawning[globalIdx]
        : `b2222222-2222-4222-8222-${String(globalIdx + 1).padStart(12, '0')}`;
      return {
        id,
        title: `Subagent child ${globalIdx + 1}`,
        harness: tc.harness,
        model: 'claude-sonnet-4-5',
        turnCount: 6 + globalIdx,
        status: 'resolved',
        startTime: '2026-11-29T10:01:00Z',
        endTime: '2026-11-29T10:03:00Z',
      };
    }),
  };
}

function makeLosslessDetail(tc: ProgressiveCase) {
  return {
    ...makeOpeningDetailFrame(tc),
    revision: tc.serverRevision ?? tc.revision,
    turns: Array.from({ length: tc.totalTurns }, (_, idx) => ({
      index: idx,
      role: idx % 2 === 0 ? Role.User : Role.Assistant,
      content: `lossless turn ${idx}`,
      timestamp: `2026-11-29T10:${String(idx).padStart(2, '0')}:00Z`,
      depth: 0,
    })),
    earlierHistory: Array.from({ length: tc.earlierHistoryCount ?? 0 }, () => ({
      state: EarlierHistoryState.UncertainMigrated,
      turns: [{
        index: 0,
        role: Role.User,
        content: 'earlier lossless turn',
        timestamp: '2026-11-29T09:00:00Z',
        depth: 0,
      }],
    })),
    retainedUnknown: Array.from({ length: tc.retainedUnknownCount ?? 0 }, (_, idx) => ({
      sourceRef: 'source-0',
      recordIndex: idx,
      position: idx,
      pointer: `/${idx}`,
      namespace: 'record',
      kind: 'custom_unknown',
      payload: JSON.stringify({ idx }),
    })),
    childSessions: Array.from({ length: tc.childSessionCount }, (_, idx) => ({
      id: `b2222222-2222-4222-8222-${String(idx + 1).padStart(12, '0')}`,
      startTime: '2026-11-29T10:01:00Z',
      project: 'peasant',
    })),
  };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function mountViewer(sessionId: string) {
  const routeQuery = parseTranscriptRouteQuery(new URLSearchParams(''));
  if (!routeQuery) throw new Error('route query must parse');
  return render(
    <PublishProvider>
      <SessionDetailV2
        sessionId={sessionId}
        projectHash={PROJECT_HASH}
        projectName="peasant"
        routeQuery={routeQuery}
      />
    </PublishProvider>,
  );
}

describe('SessionDetailV2 progressive subagents and Download JSON (progressive_subagents_and_export.yaml)', () => {
  const cases = loadFixtures();
  const byName = new Map(cases.map((tc) => [tc.name, tc]));

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    pushSpy.mockReset();
    replaceSpy.mockReset();
    window.sessionStorage.clear();
  });

  it('retained_unknown_27_7_mib_stress_session_opens_without_8mib_refusal', async () => {
    const tc = byName.get('retained_unknown_27_7_mib_stress_session_opens_without_8mib_refusal')!;
    channelData = makeOpeningDetailFrame(tc);

    const requestedUrls: string[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      requestedUrls.push(url);
      if (url.includes('/transcript/outline')) return jsonResponse(makeOutline(tc));
      if (url.includes('/transcript/window')) return jsonResponse(makeWindow(tc));
      if (url.includes('/transcript/segments/0')) return jsonResponse(makeSegment0(tc));
      if (url.includes('/transcript/segments')) return jsonResponse(makeDirectory(tc));
      if (url.includes('/commits')) return jsonResponse({ commits: [] });
      if (url.includes('/pull-requests')) return jsonResponse({ pullRequests: [] });
      return jsonResponse({}, 404);
    });

    const view = mountViewer(tc.sessionId);

    await waitFor(() => {
      expect(view.getAllByText(tc.expectedFirstTurnText!).length).toBeGreaterThanOrEqual(1);
    });

    // Partial-evidence notice points to Download JSON; no retained-evidence drawer exists.
    const notice = view.container.querySelector('[data-partial-evidence-notice="true"]');
    expect(notice).toBeTruthy();
    expect(notice).toHaveTextContent('some records of this session are not shown here.');
    expect(notice?.textContent).toContain('download json');
    expect(view.container.querySelector('[data-retained-evidence-drawer]')).toBeNull();

    // Lossless GET /api/v1/sessions/{id} was never called on mount.
    const detailPath = LocalRoute.GetSession.path({ id: tc.sessionId });
    expect(requestedUrls.some((u) => u.endsWith(detailPath))).toBe(false);
  });

  it('many_subagents_session_hydrates_fairtrade_subagent_cards_after_first_paint', async () => {
    const tc = byName.get('many_subagents_session_hydrates_fairtrade_subagent_cards_after_first_paint')!;
    channelData = makeOpeningDetailFrame(tc);

    const segment0Gate = deferred<Response>();
    let segment0Requested = false;
    const childrenPage1Gate = deferred<Response>();
    const childrenRequests: string[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes('/transcript/outline')) return jsonResponse(makeOutline(tc));
      if (url.includes('/transcript/window')) return jsonResponse(makeWindow(tc));
      if (url.includes('/transcript/segments/0')) {
        segment0Requested = true;
        return segment0Gate.promise;
      }
      if (url.includes('/transcript/segments')) return jsonResponse(makeDirectory(tc));
      if (url.includes('/children')) {
        childrenRequests.push(url);
        if (url.includes('page=1')) return childrenPage1Gate.promise;
        if (url.includes('page=2')) {
          return jsonResponse(makeChildrenPage(tc, 2, tc.page2ChildCount!, tc.childSessionCount, false));
        }
      }
      if (url.includes('/commits')) return jsonResponse({ commits: [] });
      if (url.includes('/pull-requests')) return jsonResponse({ pullRequests: [] });
      return jsonResponse({}, 404);
    });

    const view = mountViewer(tc.sessionId);

    const seg0 = makeSegment0(tc);
    const page1 = makeChildrenPage(tc, 1, tc.page1ChildCount!, tc.childSessionCount, true);
    const firstTurnText = seg0.rows[0].turn.content;
    const child1Title = page1.items[0].title;
    const child2Title = page1.items[1].title;

    // While /transcript/segments/0 is pending, zero /children requests may fire.
    await waitFor(() => {
      expect(segment0Requested).toBe(true);
    });
    expect(childrenRequests).toHaveLength(0);

    // Resolve segment 0 so first paint renders page-1 turns and Fairtrade subagent shells.
    await act(async () => {
      segment0Gate.resolve(jsonResponse(seg0));
    });

    await waitFor(() => {
      expect(view.getAllByText(firstTurnText).length).toBeGreaterThanOrEqual(1);
      expect(view.container.querySelectorAll('[data-subagent-shell]').length).toBe(2);
    });
    expect(view.container.querySelectorAll('[data-child-detail="true"]').length).toBe(0);

    // After first paint, exactly one /children?page=1&perPage=25 request fires.
    await waitFor(() => {
      expect(childrenRequests.filter((u) => u.includes('page=1') && u.includes('perPage=25')).length).toBe(1);
    });
    expect(childrenRequests).toHaveLength(1);

    // Once /children?page=1&perPage=25 resolves, Fairtrade subagent cards hydrate in place.
    await act(async () => {
      childrenPage1Gate.resolve(jsonResponse(page1));
    });

    await waitFor(() => {
      expect(view.container.querySelectorAll('[data-child-detail="true"]').length).toBeGreaterThanOrEqual(2);
    });
    expect(childrenRequests.filter((u) => u.includes('page=1') && u.includes('perPage=25')).length).toBe(1);
    expect(view.getAllByText(child1Title).length).toBeGreaterThanOrEqual(1);
    expect(view.getAllByText(child2Title).length).toBeGreaterThanOrEqual(1);
    const firstLink = view.container.querySelector('a.txn-child-link') as HTMLAnchorElement | null;
    expect(firstLink?.getAttribute('href')).toBe(transcriptHref(PROJECT_HASH, tc.spawningChildIds![0]));

    // On-demand paging fetches page 2 for the remaining 25 children.
    const loadMoreBtn = view.getByRole('button', { name: SESSION_DETAIL_ACTIONS.LoadMoreSubagents });
    fireEvent.click(loadMoreBtn);

    await waitFor(() => {
      expect(childrenRequests.some((u) => u.includes('page=2') && u.includes('perPage=25'))).toBe(true);
      expect(view.container.querySelector('[data-subagents-paging="true"]')).toBeNull();
    });
  });

  it('dashboard_download_json_delivers_lossless_session_with_no_drawer', async () => {
    const tc = byName.get('dashboard_download_json_delivers_lossless_session_with_no_drawer')!;
    channelData = makeOpeningDetailFrame(tc);
    const losslessPayload = makeLosslessDetail(tc);

    const detailPath = LocalRoute.GetSession.path({ id: tc.sessionId });
    let detailFetchCount = 0;
    const savedBlobs: Blob[] = [];
    const downloadedNames: string[] = [];

    const createObjectUrlSpy = vi.fn((blob: Blob) => {
      savedBlobs.push(blob);
      return 'blob:session-json-test';
    });
    const revokeObjectUrlSpy = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createObjectUrlSpy, configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeObjectUrlSpy, configurable: true });
    const origClick = HTMLAnchorElement.prototype.click;
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      downloadedNames.push(this.download);
      return origClick.call(this);
    });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes('/transcript/outline')) return jsonResponse(makeOutline(tc));
      if (url.includes('/transcript/window')) return jsonResponse(makeWindow(tc));
      if (url.includes('/transcript/segments/0')) return jsonResponse(makeSegment0(tc));
      if (url.includes('/transcript/segments')) return jsonResponse(makeDirectory(tc));
      if (url.includes('/children')) return jsonResponse(makeChildrenPage(tc, 1, tc.childSessionCount, tc.childSessionCount, false));
      if (url.includes('/commits')) return jsonResponse({ commits: [] });
      if (url.includes('/pull-requests')) return jsonResponse({ pullRequests: [] });
      if (url.endsWith(detailPath)) {
        detailFetchCount += 1;
        return jsonResponse(losslessPayload);
      }
      return jsonResponse({}, 404);
    });

    const view = mountViewer(tc.sessionId);

    await waitFor(() => {
      expect(view.container.querySelector('[data-partial-evidence-notice="true"]')).toBeTruthy();
    });
    expect(view.container.querySelector('[data-retained-evidence-drawer]')).toBeNull();
    expect(detailFetchCount).toBe(0);

    // Click Download JSON on the partial-evidence notice.
    const downloadBtn = view.getByRole('button', { name: SESSION_DETAIL_ACTIONS.DownloadJson });
    fireEvent.click(downloadBtn);

    await waitFor(() => {
      expect(detailFetchCount).toBe(1);
      expect(downloadedNames).toEqual([`${tc.sessionId}.json`]);
    });
    expect(savedBlobs.length).toBe(1);
    const savedText = await new Promise<string>((res, rej) => {
      const reader = new FileReader();
      reader.onload = () => res(String(reader.result ?? ''));
      reader.onerror = () => rej(reader.error ?? new Error('FileReader failed'));
      reader.readAsText(savedBlobs[0]);
    });
    const parsedRaw = JSON.parse(savedText);
    expect(parsedRaw).toEqual(losslessPayload);
    const parsedSaved = zSessionDetailReadPayload.parse(parsedRaw);
    expect(parsedSaved.turns?.length).toBe(tc.totalTurns);
    expect(parsedSaved.earlierHistory?.length).toBe(tc.earlierHistoryCount);
    expect(parsedSaved.retainedUnknown?.length).toBe(tc.retainedUnknownCount);
    expect(parsedSaved.childSessions?.length).toBe(tc.childSessionCount);
  });

  it('download_json_revision_mismatch_and_network_error_show_clear_toast', async () => {
    const tc = byName.get('download_json_revision_mismatch_and_network_error_show_clear_toast')!;
    const savedFiles: SessionJsonFile[] = [];

    // 1. Revision mismatch refuses to save stale data.
    const mismatchController = new AbortController();
    await expect(
      downloadSessionJson(
        {
          sessionId: tc.sessionId,
          expectedRevision: tc.revision,
          fetchImpl: async () => jsonResponse(makeLosslessDetail(tc)),
          saveFile: (f) => savedFiles.push(f),
        },
        { signal: mismatchController.signal, isCurrent: () => true },
      ),
    ).rejects.toMatchObject({
      name: 'SessionDownloadError',
      code: SessionDownloadErrorCode.RevisionChanged,
    } satisfies Partial<SessionDownloadError>);
    expect(savedFiles.length).toBe(0);

    // 2. Network/HTTP error surfaces a clear toast on the mounted viewer.
    channelData = makeOpeningDetailFrame(tc);
    const detailPath = LocalRoute.GetSession.path({ id: tc.sessionId });
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes('/transcript/outline')) return jsonResponse(makeOutline(tc));
      if (url.includes('/transcript/window')) return jsonResponse(makeWindow(tc));
      if (url.includes('/transcript/segments/0')) return jsonResponse(makeSegment0(tc));
      if (url.includes('/transcript/segments')) return jsonResponse(makeDirectory(tc));
      if (url.includes('/commits')) return jsonResponse({ commits: [] });
      if (url.includes('/pull-requests')) return jsonResponse({ pullRequests: [] });
      if (url.endsWith(detailPath)) return jsonResponse({ error: 'boom' }, 500);
      return jsonResponse({}, 404);
    });

    const view = mountViewer(tc.sessionId);
    await waitFor(() => {
      expect(view.getByRole('button', { name: SESSION_DETAIL_ACTIONS.DownloadJson })).toBeTruthy();
    });
    fireEvent.click(view.getByRole('button', { name: SESSION_DETAIL_ACTIONS.DownloadJson }));

    const expectedErrorFragment = 'status 500';
    await waitFor(() => {
      expect(view.container.textContent).toContain(expectedErrorFragment);
    });
  });

  it('subagent_card_link_navigates_and_back_restores_parent_reading_state', async () => {
    const tc = byName.get('subagent_card_link_navigates_and_back_restores_parent_reading_state')!;
    channelData = makeOpeningDetailFrame(tc);
    writeTranscriptReadingState(tc.sessionId, { scrollTop: 320, activeTurn: tc.savedActiveTurn, search: '' });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes('/transcript/outline')) return jsonResponse(makeOutline(tc));
      if (url.includes('/transcript/window')) return jsonResponse(makeWindow(tc));
      if (url.includes('/transcript/segments/0')) return jsonResponse(makeSegment0(tc));
      if (url.includes('/transcript/segments')) return jsonResponse(makeDirectory(tc));
      if (url.includes('/children')) return jsonResponse(makeChildrenPage(tc, 1, tc.page1ChildCount!, tc.childSessionCount, false));
      if (url.includes('/commits')) return jsonResponse({ commits: [] });
      if (url.includes('/pull-requests')) return jsonResponse({ pullRequests: [] });
      return jsonResponse({}, 404);
    });

    const firstMount = mountViewer(tc.sessionId);

    await waitFor(() => {
      expect(firstMount.container.querySelector('a.txn-child-link')).toBeTruthy();
    });

    const link = firstMount.container.querySelector('a.txn-child-link') as HTMLAnchorElement;
    const expectedHref = transcriptHref(PROJECT_HASH, tc.spawningChildIds![0]);
    expect(link.getAttribute('href')).toBe(expectedHref);

    fireEvent.click(link);
    expect(pushSpy).toHaveBeenCalledWith(expectedHref);

    // Simulate navigating away and pressing browser Back by unmounting and remounting the parent.
    firstMount.unmount();
    const backFirstTurnText = makeSegment0(tc).rows[0].turn.content;
    const backMount = mountViewer(tc.sessionId);
    await waitFor(() => {
      expect(backMount.getAllByText(backFirstTurnText).length).toBeGreaterThanOrEqual(1);
    });
    // Reading state in sessionStorage survived navigation so Back restores parent reading position.
    expect(window.sessionStorage.getItem(`peasant:transcript-reading:${tc.sessionId}`)).toContain('"scrollTop":320');
  });

  it('later_segment_row_subagent_stubs_hydrate_without_outline_or_regex', async () => {
    const tc = byName.get('later_segment_row_subagent_stubs_hydrate_without_outline_or_regex')!;
    channelData = makeOpeningDetailFrame(tc);

    const seg0ChildId = tc.spawningChildIds![0]!;
    const seg1ChildId = tc.spawningChildIds![1]!;
    const turnsPerSeg = 4;
    const totalSegments = 2;
    const multiContext = {
      ...makeReadContext(tc),
      totalSegments,
    };

    const makeMultiSegment = (segIdx: number) => ({
      context: multiContext,
      partition: { kind: TranscriptSegmentPartitionKind.Main },
      index: segIdx,
      byteLength: 512,
      hasOlder: segIdx > 0,
      hasNewer: segIdx < totalSegments - 1,
      rows: Array.from({ length: turnsPerSeg }, (_, offset) => {
        const pos = segIdx * turnsPerSeg + offset;
        const isUser = pos % 2 === 0;
        const stubChildId = pos === 1 ? seg0ChildId : pos === 5 ? seg1ChildId : undefined;
        return {
          position: pos,
          recordedIndex: pos,
          recordedIndexState: TranscriptRecordedIndexState.Present,
          displayNumber: isUser ? String(Math.floor(pos / 2) + 1) : `${Math.floor(pos / 2) + 1}a`,
          ...(stubChildId ? { subagentStubs: [{ subagentSessionId: stubChildId }] } : {}),
          turn: {
            index: pos,
            role: isUser ? Role.User : Role.Assistant,
            entryType: EntryType.Text,
            depth: 0,
            content: isUser ? `user prompt turn ${pos}` : `assistant response turn ${pos}`,
            timestamp: `2026-11-29T10:${String(pos).padStart(2, '0')}:00Z`,
            // Deliberately omit any agentId regex or tool-name hint from toolCalls
            // so the card can only come from row.subagentStubs.
            toolCalls: stubChildId
              ? [{ id: `call-${pos}`, name: 'CustomOpaqueTool', arguments: '{}', result: 'completed without id text', isError: false }]
              : [],
            provenance: {
              origin: isUser ? ContentOrigin.SubmittedInput : ContentOrigin.AgentOutput,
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
      }),
    });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes('/transcript/outline')) {
        // Outline only covers page 1 (positions 0..3); position 5 is NOT in outline.
        const page1Outline = makeOutline({ ...tc, totalTurns: turnsPerSeg, spawningChildIds: [seg0ChildId] });
        return jsonResponse({ ...page1Outline, hasMore: true });
      }
      if (url.includes('/transcript/window')) {
        return jsonResponse({
          context: multiContext,
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          requestedAnchor: 5,
          requestedPosition: 5,
          anchorPosition: 5,
          anchorTurn: 5,
          anchorSegment: 1,
          span: 10,
          firstPosition: 4,
          lastPosition: 7,
          segments: [1],
          hasOlder: true,
          hasNewer: false,
        });
      }
      if (url.includes('/transcript/segments/1')) return jsonResponse(makeMultiSegment(1));
      if (url.includes('/transcript/segments/0')) return jsonResponse(makeMultiSegment(0));
      if (url.includes('/transcript/segments')) {
        return jsonResponse({
          context: multiContext,
          partition: { kind: TranscriptSegmentPartitionKind.Main },
          usagePresent: TranscriptUsagePresence.Empty,
          segments: [
            { index: 0, sourceFirstPosition: 0, sourceLastPosition: 3, firstTurn: 0, lastTurn: 3, byteLength: 512, conversationTurns: { before: 0, count: 4 } },
            { index: 1, sourceFirstPosition: 4, sourceLastPosition: 7, firstTurn: 4, lastTurn: 7, byteLength: 512, conversationTurns: { before: 4, count: 4 } },
          ],
        });
      }
      if (url.includes('/children')) return jsonResponse(makeChildrenPage(tc, 1, tc.page1ChildCount!, tc.childSessionCount, false));
      if (url.includes('/commits')) return jsonResponse({ commits: [] });
      if (url.includes('/pull-requests')) return jsonResponse({ pullRequests: [] });
      return jsonResponse({}, 404);
    });

    const routeQuery = parseTranscriptRouteQuery(new URLSearchParams('turn=5'));
    if (!routeQuery) throw new Error('route query must parse');
    const view = render(
      <PublishProvider>
        <SessionDetailV2
          sessionId={tc.sessionId}
          projectHash={PROJECT_HASH}
          projectName="peasant"
          routeQuery={routeQuery}
        />
      </PublishProvider>,
    );

    const expectedHref = transcriptHref(PROJECT_HASH, seg1ChildId);
    await waitFor(() => {
      const links = [...view.container.querySelectorAll<HTMLAnchorElement>('a.txn-child-link')];
      expect(links.some((a) => a.getAttribute('href') === expectedHref)).toBe(true);
    });
  });
});
