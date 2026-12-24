import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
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
import { PublishProvider } from '@/contexts/PublishContext';
import { parseTranscriptRouteQuery, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { parseStrictYAML, requireExactRequiredFields, requireRecord } from '@/test/strictYaml';
import { READ_AGAIN } from './FlowGraph';
import { SESSION_DETAIL_ACTIONS, SessionDetailV2 } from './SessionDetailV2';

/**
 * Mounts the real viewer and the real flow engine: the engine redraws only when
 * the number of turns changes, which a stand-in for it would hide.
 */
const FIXTURE = 'src/components/session-detail/v2/testdata/flow_and_copy.yaml';
const SESSION_ID = 'sess_flowAndCopy';
const PROJECT_HASH = 'a'.repeat(64) as ProjectHash;

interface SessionCase { name: string; loaded: number; stored: number; reads: number[] }
interface FlowCase extends SessionCase { drawn: { turns: number; tools: number; failed: number }; says: string }
interface CopyCase extends SessionCase { clipboardItem: boolean; refused?: boolean; copied?: { turns: number; tools: number }; toast: string }

function loadCases(): { flow: FlowCase[]; copy: CopyCase[] } {
  const read = (file: string) => requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), file), 'utf8'), file), file);
  const cases = read(FIXTURE);
  const required = read(FIXTURE.replace(/\.yaml$/, '.manifest.yaml'));
  requireExactRequiredFields(cases, ['flow', 'copy'], FIXTURE);
  requireExactRequiredFields(required, ['flow', 'copy'], `${FIXTURE} manifest`);
  const loaded = cases as unknown as { flow: FlowCase[]; copy: CopyCase[] };
  expect(loaded.flow.map((row) => row.name)).toEqual(required.flow);
  expect(loaded.copy.map((row) => row.name)).toEqual(required.copy);
  return loaded;
}
const CASES = loadCases();

let mounted: SessionCase;
let wholeReads = 0;

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));
vi.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(),
  usePathname: () => `/projects/${PROJECT_HASH}/${SESSION_ID}`,
  useRouter: () => ({ replace: vi.fn(), push: vi.fn() }),
}));
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({
    data: { ...sessionFrame(), turns: [] },
    channelFault: null, connectionFault: null, connected: true, error: null, refresh: vi.fn(),
  }),
}));
vi.mock('./lib/useEntryLabels', () => ({
  useEntryLabels: () => ({ entryTypes: [], labelsByEntry: new Map(), addLabel: vi.fn() }),
}));
vi.mock('@/hooks/useTheme', () => ({ useTheme: () => ({ theme: 'dark', setTheme: vi.fn(), toggle: vi.fn() }) }));

function sessionFrame() {
  return {
    id: SESSION_ID, project: 'peasant', harness: Harness.ClaudeCode, title: 'flow and copy', revision: '7',
    startTime: '2026-07-15T08:00:00Z', endTime: '2026-07-15T08:05:00Z', durationMins: 5,
    totalTokens: 100, tokensIn: 60, tokensOut: 40, turnCount: mounted.stored, toolCallCount: mounted.stored / 2,
  };
}

const turnAt = (index: number) => ({
  index,
  role: index % 2 === 0 ? Role.User : Role.Assistant,
  entryType: EntryType.Text,
  depth: 0,
  content: `turn ${index} says`,
  timestamp: '2026-07-15T08:00:00Z',
  toolCalls: index % 2 === 0 ? [] : [{ id: `call-${index}`, name: 'Bash', arguments: '{"command":"pnpm test"}', result: 'ran', isError: index % 4 === 1 }],
  provenance: {
    origin: index % 2 === 0 ? ContentOrigin.SubmittedInput : ContentOrigin.AgentOutput,
    actor: ActorOrigin.Unknown, delivery: DeliveryOrigin.Unknown, ownership: ContentOwnership.Local,
    evidence: EvidenceKind.NativeTyped, inputModality: InputModality.None,
  },
});
const turnsTo = (count: number) => Array.from({ length: count }, (_, index) => turnAt(index));

function answer(path: string): Response | Promise<Response> {
  const { loaded, stored, reads } = mounted;
  const segments = stored / loaded;
  const partition = { kind: TranscriptSegmentPartitionKind.Main };
  const context = {
    transport: { kind: TranscriptReadTransportKind.LocalSession, sessionId: SESSION_ID },
    contentSessionId: SESSION_ID, protocolVersion: SegmentedReadAPIVersion, revision: '7', representation: 'generation:v1',
    harness: Harness.ClaudeCode, totalTurns: stored, totalSegments: segments, totalConversationTurns: stored,
    validation: TranscriptReadValidation.ServedLegacy, nativePresence: TranscriptNativePresence.Absent,
  };
  const placed = (index: number) => ({
    position: index, recordedIndexState: TranscriptRecordedIndexState.Present, recordedIndex: index, displayNumber: `${Math.floor(index / 2) + 1}${index % 2 === 0 ? '' : 'a'}`,
  });
  const id = { id: SESSION_ID };
  switch (path) {
    case LocalRoute.GetSession.path(id): {
      const status = reads[wholeReads] ?? 500;
      wholeReads += 1;
      return status === 200 ? Response.json({ ...sessionFrame(), turns: turnsTo(stored) }) : new Response('no', { status });
    }
    case LocalRoute.GetSessionTranscriptOutline.path(id):
      return Response.json({
        sessionId: SESSION_ID, revision: '7', representation: 'generation:v1', hasMore: segments > 1,
        rows: turnsTo(loaded).map((turn) => ({
          ...placed(turn.index), role: turn.role, entryType: turn.entryType, depth: 0, timestampMs: 1764000000000 + turn.index,
          hasProse: true, hasToolUse: turn.toolCalls.length > 0, hasThinking: false, isError: false, compaction: false, resumeBoundary: false,
        })),
      });
    case LocalRoute.GetSessionTranscriptSegments.path(id):
      return Response.json({
        context, partition, usagePresent: TranscriptUsagePresence.Empty,
        segments: Array.from({ length: segments }, (_, index) => ({
          index, sourceFirstPosition: index * loaded, sourceLastPosition: (index + 1) * loaded - 1,
          firstTurn: index * loaded, lastTurn: (index + 1) * loaded - 1, byteLength: 64,
          conversationTurns: { before: index * loaded, count: loaded },
        })),
      });
    case LocalRoute.GetSessionTranscriptWindow.path(id):
      return Response.json({
        context, partition, anchorPosition: 0, anchorTurn: 0, anchorSegment: 0, span: 10,
        firstPosition: 0, lastPosition: loaded - 1, segments: [0], hasOlder: false, hasNewer: segments > 1,
      });
    case LocalRoute.GetSessionTranscriptSegment.path({ ...id, index: 0 }):
      return Response.json({
        context, partition, index: 0, byteLength: 64, hasOlder: false, hasNewer: segments > 1,
        rows: turnsTo(loaded).map((turn) => ({ ...placed(turn.index), turn: { ...turn, truncated: false, byteLength: 64 } })),
      });
    case LocalRoute.GetSessionTranscriptSegment.path({ ...id, index: 1 }):
      return new Promise(() => undefined); // the rest stays unloaded
    default:
      return Response.json({ error: 'unexpected' }, { status: 404 });
  }
}

/** jsdom's Blob has no text(). */
const textOf = (blob: Blob) => new Promise<string>((done) => {
  const reader = new FileReader();
  reader.onload = () => done(String(reader.result));
  reader.readAsText(blob);
});

async function mount(row: SessionCase) {
  mounted = row;
  const routeQuery = parseTranscriptRouteQuery(new URLSearchParams());
  if (!routeQuery) throw new Error('route query must parse');
  const view = render(
    <>
      <PublishProvider>
        <SessionDetailV2 sessionId={SESSION_ID} projectHash={PROJECT_HASH} projectName="peasant" routeQuery={routeQuery} />
      </PublishProvider>
    </>,
  );
  await waitFor(() => expect(view.container.querySelectorAll('article[data-turn]')).toHaveLength(row.loaded));
  await waitFor(() => expect(view.container.textContent).toContain('turn 0 says'));
  return view;
}

beforeEach(() => {
  wholeReads = 0;
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => answer(new URL(String(input), 'http://localhost').pathname)));
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal('DOMMatrixReadOnly', class { m22 = 1; });
});
afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.unstubAllGlobals();
});

describe('the flow graph of a mounted session', () => {
  for (const row of CASES.flow) {
    it(row.name, async () => {
      const { container } = await mount(row);
      expect(wholeReads).toBe(0);
      // unstring-allow: copy-query-literal — the view's label is fairtrade's own and fairtrade exports no member for it
      fireEvent.click(screen.getByRole('button', { name: 'graphs' }));
      // unstring-allow: copy-query-literal — the tab's label is fairtrade's own and fairtrade exports no member for it
      const flow = await screen.findByRole('tab', { name: 'flow' });
      // the other graphs of a loaded session draw what is on the page
      if (row.loaded === row.stored) expect(wholeReads).toBe(0);
      fireEvent.click(flow);
      for (let read = 1; read < row.reads.length; read += 1) fireEvent.click(await screen.findByRole('button', { name: READ_AGAIN }));
      await waitFor(() => {
        expect({
          turns: container.querySelectorAll('.react-flow__node-turn').length,
          tools: container.querySelectorAll('.react-flow__node-toolCall').length,
          failed: container.querySelectorAll('.react-flow__node-toolCall .ft-gnode-tools-row-failed').length,
        }).toEqual(row.drawn);
        expect(wholeReads).toBe(row.reads.length);
      });
      const said = screen.queryAllByRole('status').map((node) => node.textContent ?? '').filter((text) => text.includes('could not'));
      expect(said).toHaveLength(row.says === '' ? 0 : 1);
      if (row.says !== '') expect(said[0]).toContain(row.says);
    });
  }
});

describe('copy transcript on a mounted session', () => {
  for (const row of CASES.copy) {
    it(row.name, async () => {
      const kept: string[] = [];
      const writeText = vi.fn(async (text: string) => { kept.push(text); });
      const write = vi.fn(async (items: { data: Record<string, Promise<Blob>> }[]) => {
        const text = await textOf(await items[0].data['text/plain']);
        if (row.refused) throw new DOMException('refused', 'NotAllowedError');
        kept.push(text);
      });
      Object.assign(navigator, { clipboard: row.clipboardItem ? { writeText, write } : { writeText } });
      if (row.clipboardItem) vi.stubGlobal('ClipboardItem', class { constructor(readonly data: Record<string, Promise<Blob>>) {} });

      await mount(row);
      fireEvent.click(screen.getByRole('button', { name: SESSION_DETAIL_ACTIONS.CopyTranscript }));
      // Safari takes a write only inside the click, so it starts before the session is read
      expect(write).toHaveBeenCalledTimes(row.clipboardItem ? 1 : 0);
      expect(screen.queryByText(row.toast)).not.toBeInTheDocument();
      expect(await screen.findByText(row.toast)).toBeInTheDocument();
      await act(async () => undefined);

      expect(wholeReads).toBe(1);
      expect(kept).toHaveLength(row.copied ? 1 : 0);
      if (!row.copied) return;
      expect(kept[0].match(/^turn \d+ says$/gm)).toHaveLength(row.copied.turns);
      expect(kept[0].match(/^- tool: Bash$/gm)).toHaveLength(row.copied.tools);
    });
  }
});
