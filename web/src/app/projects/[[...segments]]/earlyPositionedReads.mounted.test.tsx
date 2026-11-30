import { Suspense } from 'react';
import { cleanup, render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ActorOrigin,
  ContentOrigin,
  ContentOwnership,
  DeliveryOrigin,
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
import { ProjectsRouter } from './ProjectsRouter';
import { PublishProvider } from '@/contexts/PublishContext';
import { adoptPositionedBootRead, primePositionedBootRead } from '@/components/session-detail/v2/lib/positionedTransport';
import type { ProjectHash } from '@/lib/navigation/projectRoutes';

/**
 * Mounts the REAL production transcript route
 * (`ProjectsRouter` -> `SessionDetailV2` -> `peasantPositionedTransport` ->
 * fairtrade's `usePositionedTranscript` / `TranscriptViewer`) with only
 * navigation, WebSocket, theme, and HTTP `fetch` stubbed.
 *
 * Verifies that `outline` and `segments/0?v=2` are issued in parallel as soon
 * as `sessionId` is known from the route — BEFORE `GET /api/v1/projects/resolve`
 * resolves — while paint remains gated on project resolution, with zero
 * duplicate requests after adoption and clean abort on session change.
 */

const PROJECT_HASH = 'a'.repeat(64) as ProjectHash;
const SESSION_ID = 'sess_earlyPaint';
const OTHER_SESSION_ID = 'sess_earlyOther';
const REVISION = '7';
const REPRESENTATION = 'generation:gen-early-v1';

let pathname = `/projects/${PROJECT_HASH}/${SESSION_ID}`;
let search = '';
let onUseRouter: (() => void) | null = null;

const CHANNEL_DATA = {
  id: SESSION_ID,
  harness: Harness.ClaudeCode,
  project: 'alpha-project',
  title: 'Early paint session',
  revision: REVISION,
  startTime: '2026-08-28T09:00:00.000Z',
  endTime: '2026-08-28T09:02:00.000Z',
  durationMins: 2,
  totalTokens: 20,
  tokensIn: 12,
  tokensOut: 8,
  turnCount: 2,
  turns: [],
};
const EMPTY_EXTRAS = { commits: [], pullRequests: [], unverifiedPullRequests: [] };
const EMPTY_LABELS = { entryTypes: [], labelsByEntry: new Map(), addLabel: vi.fn() };
const THEME_MOCK = { theme: 'dark', setTheme: vi.fn(), toggle: vi.fn() };
const ROUTER_MOCK = { push: vi.fn(), replace: vi.fn() };

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));
vi.mock('next/navigation', () => ({
  usePathname: () => pathname,
  useSearchParams: () => new URLSearchParams(search),
  useRouter: () => {
    onUseRouter?.();
    return ROUTER_MOCK;
  },
}));
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({
    data: CHANNEL_DATA,
    connected: true,
    error: null,
    channelFault: null,
    connectionFault: null,
    refresh: vi.fn(),
  }),
}));
vi.mock('@/hooks/useSessionExtras', () => ({
  useSessionExtras: () => EMPTY_EXTRAS,
}));
vi.mock('@/components/session-detail/v2/lib/useEntryLabels', () => ({
  useEntryLabels: () => EMPTY_LABELS,
}));
vi.mock('@/hooks/useTheme', () => ({
  useTheme: () => THEME_MOCK,
}));
vi.mock('@peasant-labs/fairtrade/graph', () => ({ TrajectoryGraph: () => null }));

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function buildContext(sessionId: string) {
  return {
    transport: { kind: TranscriptReadTransportKind.LocalSession, sessionId },
    contentSessionId: sessionId,
    protocolVersion: SegmentedReadAPIVersion,
    revision: REVISION,
    representation: REPRESENTATION,
    harness: Harness.ClaudeCode,
    totalTurns: 2,
    totalSegments: 1,
    totalConversationTurns: 2,
    validation: TranscriptReadValidation.ServedLegacy,
    nativePresence: TranscriptNativePresence.Absent,
  };
}

function buildOutline(sessionId: string) {
  return {
    sessionId,
    revision: REVISION,
    representation: REPRESENTATION,
    hasMore: false,
    rows: [
      {
        position: 0,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        recordedIndex: 0,
        displayNumber: '1',
        role: Role.User,
        entryType: EntryType.Text,
        depth: 0,
        timestampMs: 1764000000000,
        hasProse: true,
        hasToolUse: false,
        hasThinking: false,
        isError: false,
        compaction: false,
        resumeBoundary: false,
      },
      {
        position: 1,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        recordedIndex: 1,
        displayNumber: '1a',
        role: Role.Assistant,
        entryType: EntryType.Text,
        depth: 0,
        timestampMs: 1764000001000,
        hasProse: true,
        hasToolUse: false,
        hasThinking: false,
        isError: false,
        compaction: false,
        resumeBoundary: false,
      },
    ],
  };
}

function buildDirectory(sessionId: string) {
  return {
    context: buildContext(sessionId),
    partition: { kind: TranscriptSegmentPartitionKind.Main },
    usagePresent: TranscriptUsagePresence.Empty,
    segments: [
      {
        index: 0,
        sourceFirstPosition: 0,
        sourceLastPosition: 1,
        firstTurn: 0,
        lastTurn: 1,
        byteLength: 128,
        conversationTurns: { before: 0, count: 2 },
      },
    ],
  };
}

function buildSegment0(sessionId: string) {
  return {
    context: buildContext(sessionId),
    partition: { kind: TranscriptSegmentPartitionKind.Main },
    index: 0,
    byteLength: 128,
    hasOlder: false,
    hasNewer: false,
    rows: [
      {
        position: 0,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        recordedIndex: 0,
        displayNumber: '1',
        turn: {
          index: 0,
          role: Role.User,
          entryType: EntryType.Text,
          depth: 0,
          content: `first prompt (${sessionId})`,
          timestamp: '2026-08-28T09:00:00Z',
          toolCalls: [],
          provenance: {
            origin: ContentOrigin.SubmittedInput,
            actor: ActorOrigin.Unknown,
            delivery: DeliveryOrigin.Unknown,
            ownership: ContentOwnership.Local,
            evidence: EvidenceKind.NativeTyped,
            inputModality: InputModality.None,
          },
          truncated: false,
          byteLength: 64,
        },
      },
      {
        position: 1,
        recordedIndexState: TranscriptRecordedIndexState.Present,
        recordedIndex: 1,
        displayNumber: '1a',
        turn: {
          index: 1,
          role: Role.Assistant,
          entryType: EntryType.Text,
          depth: 0,
          content: `first reply (${sessionId})`,
          timestamp: '2026-08-28T09:00:10Z',
          toolCalls: [],
          provenance: {
            origin: ContentOrigin.AgentOutput,
            actor: ActorOrigin.Unknown,
            delivery: DeliveryOrigin.Unknown,
            ownership: ContentOwnership.Local,
            evidence: EvidenceKind.NativeTyped,
            inputModality: InputModality.None,
          },
          truncated: false,
          byteLength: 64,
        },
      },
    ],
  };
}

function buildWindow(sessionId: string) {
  return {
    context: buildContext(sessionId),
    partition: { kind: TranscriptSegmentPartitionKind.Main },
    anchorPosition: 0,
    anchorTurn: 0,
    anchorSegment: 0,
    span: 10,
    firstPosition: 0,
    lastPosition: 1,
    segments: [0],
    hasOlder: false,
    hasNewer: false,
  };
}

describe('ProjectsRouter early parallel positioned reads', () => {
  beforeEach(() => {
    pathname = `/projects/${PROJECT_HASH}/${SESSION_ID}`;
    search = '';
    onUseRouter = null;
    vi.restoreAllMocks();
  });

  afterEach(() => {
    onUseRouter = null;
    adoptPositionedBootRead('');
    cleanup();
    vi.restoreAllMocks();
  });

  it('issues outline and segment-0 requests before project-resolve resolves and adopts them without duplicate fetches', async () => {
    const resolveGate = deferred<Response>();
    const requestedUrls: string[] = [];
    const outlineBody = buildOutline(SESSION_ID);
    const segment0Body = buildSegment0(SESSION_ID);
    const directoryBody = buildDirectory(SESSION_ID);
    const windowBody = buildWindow(SESSION_ID);
    const resolvePath = LocalRoute.ResolveProject.path();
    const outlinePath = LocalRoute.GetSessionTranscriptOutline.path({ id: SESSION_ID });
    const segment0Path = LocalRoute.GetSessionTranscriptSegment.path({ id: SESSION_ID, index: 0 });
    const directoryPath = LocalRoute.GetSessionTranscriptSegments.path({ id: SESSION_ID });
    const windowPath = LocalRoute.GetSessionTranscriptWindow.path({ id: SESSION_ID });

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      requestedUrls.push(url);
      if (parsed.pathname === resolvePath) {
        return resolveGate.promise;
      }
      if (parsed.pathname === outlinePath) {
        return Promise.resolve(jsonResponse(outlineBody));
      }
      if (parsed.pathname === segment0Path) {
        return Promise.resolve(jsonResponse(segment0Body));
      }
      if (parsed.pathname === directoryPath) {
        return Promise.resolve(jsonResponse(directoryBody));
      }
      if (parsed.pathname === windowPath) {
        return Promise.resolve(jsonResponse(windowBody));
      }
      return Promise.resolve(jsonResponse({}, 404));
    });

    const { container } = render(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    // Both outline and segment 0 must be issued BEFORE project-resolve settles.
    await waitFor(() => {
      expect(requestedUrls.some((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toBe(true);
      expect(requestedUrls.some((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toBe(true);
    });

    // Paint remains held behind project resolution until resolveGate settles.
    expect(container.querySelector('article[data-turn]')).toBeNull();

    // Release project-resolve; SessionDetailV2 mounts and adopts the in-flight reads.
    resolveGate.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));

    await waitFor(() => {
      expect(container.querySelectorAll('article[data-turn]').length).toBe(2);
    });

    // Adopted without duplicating outline or segment-0 HTTP requests.
    const outlineRequests = requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath);
    const segment0Requests = requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path);
    expect(outlineRequests).toHaveLength(1);
    expect(segment0Requests).toHaveLength(1);
  });

  it('aborts in-flight early outline and segment-0 requests when sessionId changes', async () => {
    const resolveGate = deferred<Response>();
    const signalsBySession = new Map<string, AbortSignal[]>();
    const resolvePath = LocalRoute.ResolveProject.path();
    const sessionPaths = new Map<string, string>([
      [LocalRoute.GetSessionTranscriptOutline.path({ id: SESSION_ID }), SESSION_ID],
      [LocalRoute.GetSessionTranscriptSegment.path({ id: SESSION_ID, index: 0 }), SESSION_ID],
      [LocalRoute.GetSessionTranscriptOutline.path({ id: OTHER_SESSION_ID }), OTHER_SESSION_ID],
      [LocalRoute.GetSessionTranscriptSegment.path({ id: OTHER_SESSION_ID, index: 0 }), OTHER_SESSION_ID],
    ]);

    vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      if (parsed.pathname === resolvePath) {
        return resolveGate.promise;
      }
      const sid = sessionPaths.get(parsed.pathname);
      if (sid) {
        const list = signalsBySession.get(sid) ?? [];
        if (init?.signal) list.push(init.signal);
        signalsBySession.set(sid, list);
        return new Promise<Response>(() => {});
      }
      return Promise.resolve(jsonResponse({}, 404));
    });

    const { rerender } = render(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    await waitFor(() => {
      expect(signalsBySession.get(SESSION_ID)?.length).toBe(2);
    });
    expect(signalsBySession.get(SESSION_ID)!.every((s) => !s.aborted)).toBe(true);

    // Navigate to a different session while project-resolve is still pending.
    pathname = `/projects/${PROJECT_HASH}/${OTHER_SESSION_ID}`;
    rerender(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    await waitFor(() => {
      expect(signalsBySession.get(SESSION_ID)!.every((s) => s.aborted)).toBe(true);
      expect(signalsBySession.get(OTHER_SESSION_ID)?.length).toBe(2);
    });
  });

  it('adopts a pre-hydration module-eval boot read without duplicate requests', async () => {
    const resolveGate = deferred<Response>();
    const requestedUrls: string[] = [];
    const outlineBody = buildOutline(SESSION_ID);
    const segment0Body = buildSegment0(SESSION_ID);
    const directoryBody = buildDirectory(SESSION_ID);
    const windowBody = buildWindow(SESSION_ID);
    const resolvePath = LocalRoute.ResolveProject.path();
    const outlinePath = LocalRoute.GetSessionTranscriptOutline.path({ id: SESSION_ID });
    const segment0Path = LocalRoute.GetSessionTranscriptSegment.path({ id: SESSION_ID, index: 0 });
    const directoryPath = LocalRoute.GetSessionTranscriptSegments.path({ id: SESSION_ID });
    const windowPath = LocalRoute.GetSessionTranscriptWindow.path({ id: SESSION_ID });

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      requestedUrls.push(url);
      if (parsed.pathname === resolvePath) return resolveGate.promise;
      if (parsed.pathname === outlinePath) return Promise.resolve(jsonResponse(outlineBody));
      if (parsed.pathname === segment0Path) return Promise.resolve(jsonResponse(segment0Body));
      if (parsed.pathname === directoryPath) return Promise.resolve(jsonResponse(directoryBody));
      if (parsed.pathname === windowPath) return Promise.resolve(jsonResponse(windowBody));
      return Promise.resolve(jsonResponse({}, 404));
    });

    // Simulate client module evaluation BEFORE React renders/hydrates.
    const boot = primePositionedBootRead(pathname, search);
    expect(boot?.sessionId).toBe(SESSION_ID);
    expect(requestedUrls.some((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toBe(true);
    expect(requestedUrls.some((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toBe(true);
    expect(requestedUrls.some((u) => new URL(u, 'http://localhost:3000').pathname === resolvePath)).toBe(false);

    const { container } = render(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    // Paint remains held until project-resolve settles.
    expect(container.querySelector('article[data-turn]')).toBeNull();
    resolveGate.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));

    await waitFor(() => {
      expect(container.querySelectorAll('article[data-turn]').length).toBe(2);
    });

    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toHaveLength(1);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toHaveLength(1);
  });

  it('adopts a module-eval boot read without duplicate fetches when React discards the first uncommitted render pass', async () => {
    const resolveGate = deferred<Response>();
    const requestedUrls: string[] = [];
    const outlineBody = buildOutline(SESSION_ID);
    const segment0Body = buildSegment0(SESSION_ID);
    const directoryBody = buildDirectory(SESSION_ID);
    const windowBody = buildWindow(SESSION_ID);
    const resolvePath = LocalRoute.ResolveProject.path();
    const outlinePath = LocalRoute.GetSessionTranscriptOutline.path({ id: SESSION_ID });
    const segment0Path = LocalRoute.GetSessionTranscriptSegment.path({ id: SESSION_ID, index: 0 });
    const directoryPath = LocalRoute.GetSessionTranscriptSegments.path({ id: SESSION_ID });
    const windowPath = LocalRoute.GetSessionTranscriptWindow.path({ id: SESSION_ID });

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      requestedUrls.push(url);
      if (parsed.pathname === resolvePath) return resolveGate.promise;
      if (parsed.pathname === outlinePath) return Promise.resolve(jsonResponse(outlineBody));
      if (parsed.pathname === segment0Path) return Promise.resolve(jsonResponse(segment0Body));
      if (parsed.pathname === directoryPath) return Promise.resolve(jsonResponse(directoryBody));
      if (parsed.pathname === windowPath) return Promise.resolve(jsonResponse(windowBody));
      return Promise.resolve(jsonResponse({}, 404));
    });

    // Simulate client module evaluation BEFORE React renders/hydrates.
    const boot = primePositionedBootRead(pathname, search);
    expect(boot?.sessionId).toBe(SESSION_ID);

    // Simulate React discarding ProjectsRouterMounted's first render pass
    // before commit (as happens under Suspense / concurrent rendering in the
    // built app): call #1 is ProjectsRouterMounted itself (whose useState
    // initializer runs right after), call #2 is its child ResolvedProjectViewer
    // which suspends once so the outer Suspense boundary discards and retries
    // ProjectsRouterMounted before any useEffect commits.
    let routerCalls = 0;
    const suspenseGate = deferred<void>();
    onUseRouter = () => {
      routerCalls += 1;
      if (routerCalls === 2) {
        queueMicrotask(() => suspenseGate.resolve());
        throw suspenseGate.promise;
      }
    };

    const { container } = render(
      <PublishProvider>
        <Suspense fallback={null}>
          <ProjectsRouter />
        </Suspense>
      </PublishProvider>,
    );

    resolveGate.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));

    await waitFor(() => {
      expect(container.querySelectorAll('article[data-turn]').length).toBe(2);
    });

    expect(routerCalls).toBeGreaterThanOrEqual(4);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toHaveLength(1);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toHaveLength(1);
  });

  it('aborts a boot read primed for another session and renders only the routed session', async () => {
    const requestedUrls: string[] = [];
    const signalsBySession = new Map<string, AbortSignal[]>();
    const resolvePath = LocalRoute.ResolveProject.path();
    const sessionAOutline = LocalRoute.GetSessionTranscriptOutline.path({ id: SESSION_ID });
    const sessionASegment0 = LocalRoute.GetSessionTranscriptSegment.path({ id: SESSION_ID, index: 0 });
    const sessionBOutline = LocalRoute.GetSessionTranscriptOutline.path({ id: OTHER_SESSION_ID });
    const sessionBSegment0 = LocalRoute.GetSessionTranscriptSegment.path({ id: OTHER_SESSION_ID, index: 0 });
    const sessionBDirectory = LocalRoute.GetSessionTranscriptSegments.path({ id: OTHER_SESSION_ID });
    const sessionBWindow = LocalRoute.GetSessionTranscriptWindow.path({ id: OTHER_SESSION_ID });

    vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      requestedUrls.push(url);
      if (parsed.pathname === resolvePath) {
        return Promise.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));
      }
      if (parsed.pathname === sessionAOutline || parsed.pathname === sessionASegment0) {
        const list = signalsBySession.get(SESSION_ID) ?? [];
        if (init?.signal) list.push(init.signal);
        signalsBySession.set(SESSION_ID, list);
        return new Promise<Response>(() => {});
      }
      if (parsed.pathname === sessionBOutline) return Promise.resolve(jsonResponse(buildOutline(OTHER_SESSION_ID)));
      if (parsed.pathname === sessionBSegment0) return Promise.resolve(jsonResponse(buildSegment0(OTHER_SESSION_ID)));
      if (parsed.pathname === sessionBDirectory) return Promise.resolve(jsonResponse(buildDirectory(OTHER_SESSION_ID)));
      if (parsed.pathname === sessionBWindow) return Promise.resolve(jsonResponse(buildWindow(OTHER_SESSION_ID)));
      return Promise.resolve(jsonResponse({}, 404));
    });

    // Prime boot read for SESSION_ID, then mount ProjectsRouter on OTHER_SESSION_ID.
    const boot = primePositionedBootRead(`/projects/${PROJECT_HASH}/${SESSION_ID}`, '');
    expect(boot?.sessionId).toBe(SESSION_ID);
    expect(signalsBySession.get(SESSION_ID)?.length).toBe(2);

    pathname = `/projects/${PROJECT_HASH}/${OTHER_SESSION_ID}`;
    const { container } = render(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    await waitFor(() => {
      expect(container.querySelectorAll('article[data-turn]').length).toBe(2);
      expect(container.textContent).toContain(`first prompt (${OTHER_SESSION_ID})`);
    });

    expect(signalsBySession.get(SESSION_ID)!.every((s) => s.aborted)).toBe(true);
    expect(container.textContent).toContain(`first reply (${OTHER_SESSION_ID})`);
    expect(container.textContent).not.toContain(SESSION_ID);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === sessionBOutline)).toHaveLength(1);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === sessionBSegment0)).toHaveLength(1);
  });

  it('fetches and renders the new session when navigating from a mounted SessionDetailV2 to another session', async () => {
    const requestedUrls: string[] = [];
    const resolvePath = LocalRoute.ResolveProject.path();
    const routesFor = (sid: string) => ({
      outline: LocalRoute.GetSessionTranscriptOutline.path({ id: sid }),
      segment0: LocalRoute.GetSessionTranscriptSegment.path({ id: sid, index: 0 }),
      directory: LocalRoute.GetSessionTranscriptSegments.path({ id: sid }),
      window: LocalRoute.GetSessionTranscriptWindow.path({ id: sid }),
    });
    const sessionARoutes = routesFor(SESSION_ID);
    const sessionBRoutes = routesFor(OTHER_SESSION_ID);

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      requestedUrls.push(url);
      if (parsed.pathname === resolvePath) {
        return Promise.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));
      }
      if (parsed.pathname === sessionARoutes.outline) return Promise.resolve(jsonResponse(buildOutline(SESSION_ID)));
      if (parsed.pathname === sessionARoutes.segment0) return Promise.resolve(jsonResponse(buildSegment0(SESSION_ID)));
      if (parsed.pathname === sessionARoutes.directory) return Promise.resolve(jsonResponse(buildDirectory(SESSION_ID)));
      if (parsed.pathname === sessionARoutes.window) return Promise.resolve(jsonResponse(buildWindow(SESSION_ID)));
      if (parsed.pathname === sessionBRoutes.outline) return Promise.resolve(jsonResponse(buildOutline(OTHER_SESSION_ID)));
      if (parsed.pathname === sessionBRoutes.segment0) return Promise.resolve(jsonResponse(buildSegment0(OTHER_SESSION_ID)));
      if (parsed.pathname === sessionBRoutes.directory) return Promise.resolve(jsonResponse(buildDirectory(OTHER_SESSION_ID)));
      if (parsed.pathname === sessionBRoutes.window) return Promise.resolve(jsonResponse(buildWindow(OTHER_SESSION_ID)));
      return Promise.resolve(jsonResponse({}, 404));
    });

    const { container, rerender } = render(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    await waitFor(() => {
      expect(container.textContent).toContain(`first prompt (${SESSION_ID})`);
    });

    pathname = `/projects/${PROJECT_HASH}/${OTHER_SESSION_ID}`;
    rerender(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    await waitFor(() => {
      expect(container.querySelectorAll('article[data-turn]').length).toBe(2);
      expect(container.textContent).toContain(`first prompt (${OTHER_SESSION_ID})`);
    });

    expect(container.textContent).toContain(`first reply (${OTHER_SESSION_ID})`);
    expect(container.textContent).not.toContain(SESSION_ID);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === sessionBRoutes.outline)).toHaveLength(1);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === sessionBRoutes.segment0)).toHaveLength(1);
  });

  it('restarts early positioned reads when returning to a session after visiting another route', async () => {
    const requestedUrls: string[] = [];
    const resolvePath = LocalRoute.ResolveProject.path();
    const outlinePath = LocalRoute.GetSessionTranscriptOutline.path({ id: SESSION_ID });
    const segment0Path = LocalRoute.GetSessionTranscriptSegment.path({ id: SESSION_ID, index: 0 });
    const directoryPath = LocalRoute.GetSessionTranscriptSegments.path({ id: SESSION_ID });
    const windowPath = LocalRoute.GetSessionTranscriptWindow.path({ id: SESSION_ID });
    let resolveGate = deferred<Response>();

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, 'http://localhost:3000');
      requestedUrls.push(url);
      if (parsed.pathname === resolvePath) return resolveGate.promise;
      if (parsed.pathname === outlinePath) return Promise.resolve(jsonResponse(buildOutline(SESSION_ID)));
      if (parsed.pathname === segment0Path) return Promise.resolve(jsonResponse(buildSegment0(SESSION_ID)));
      if (parsed.pathname === directoryPath) return Promise.resolve(jsonResponse(buildDirectory(SESSION_ID)));
      if (parsed.pathname === windowPath) return Promise.resolve(jsonResponse(buildWindow(SESSION_ID)));
      return Promise.resolve(jsonResponse({}, 404));
    });

    const { container, rerender } = render(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    resolveGate.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));
    await waitFor(() => {
      expect(container.textContent).toContain(`first prompt (${SESSION_ID})`);
    });
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toHaveLength(1);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toHaveLength(1);

    // Navigate away to a non-viewer route so claimedSessionRef resets.
    pathname = '/projects';
    rerender(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );
    await waitFor(() => {
      expect(container.querySelector('article[data-turn]')).toBeNull();
    });

    // Return to SESSION_ID with project-resolve held pending: early outline +
    // segment-0 reads must start again before resolve settles.
    resolveGate = deferred<Response>();
    pathname = `/projects/${PROJECT_HASH}/${SESSION_ID}`;
    rerender(
      <PublishProvider>
        <ProjectsRouter />
      </PublishProvider>,
    );

    await waitFor(() => {
      expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toHaveLength(2);
      expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toHaveLength(2);
    });

    resolveGate.resolve(jsonResponse({ project: 'alpha-project', projectHash: PROJECT_HASH }));
    await waitFor(() => {
      expect(container.textContent).toContain(`first prompt (${SESSION_ID})`);
    });

    // Adopted without duplicating the second visit's reads.
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === outlinePath)).toHaveLength(2);
    expect(requestedUrls.filter((u) => new URL(u, 'http://localhost:3000').pathname === segment0Path)).toHaveLength(2);
  });
});
