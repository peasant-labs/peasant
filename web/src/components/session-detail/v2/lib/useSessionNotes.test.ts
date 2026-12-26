import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { NOTE_TYPE_ID, NoteReader, type NoteDraft } from '@peasant-labs/fairtrade/ui';
import { Harness, zBatchCreateAnnotationsRequest } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import type { SessionAnnotationRow } from '@/lib/api/annotations';
import type { ProjectHash } from '@/lib/navigation/projectRoutes';
import { loadNamedCases } from '@/test/namedCases';
import { useSessionNotes } from './useSessionNotes';

interface NoteRow { id: string; value: string; targetSessionId?: string; targetEntryIndex: number; targetEntryEndIndex?: number }
interface NotesCase {
  name: string;
  annotations?: NoteRow[];
  elsewhere?: NoteRow[];
  refuseDelete?: string;
  act?: { save?: NoteDraft; remove?: string; search?: string };
  items?: { reader: string }[];
  calls?: string[];
  fails?: boolean;
  linkedFrom?: Record<string, string[]>;
  /** The entry of the other session the transcript search finds. */
  hit?: number;
  found?: string[];
  foundTitles?: string[];
}

const FIXTURE = 'src/components/session-detail/v2/lib/testdata/session_notes.yaml';
const CASES = loadNamedCases<NotesCase>(FIXTURE);
/** The fixture's links name this project. */
const PROJECT = 'b'.repeat(64) as ProjectHash;
/** Loopback, or the page's own origin. Anything else would take a note off this computer. */
const HERE = new Set(['localhost', '127.0.0.1']);

let everywhere: unknown;
vi.mock('@/contexts/WebSocketContext', () => ({ useChannel: () => ({ data: everywhere, refresh: () => undefined }) }));

const annotation = (row: NoteRow) => ({
  targetKind: 'entry', targetSessionId: 'here', isPrimary: false, annotatorKind: 'human', annotatorName: 'human-web',
  typeId: NOTE_TYPE_ID, typeName: 'Note', createdAt: BigInt(0), ...row,
}) as unknown as SessionAnnotationRow;

afterEach(() => vi.unstubAllGlobals());

describe('useSessionNotes', () => {
  it.each(CASES.map((row) => [row.name, row] as const))('%s', async (_name, row) => {
    const annotations = (row.annotations ?? []).map(annotation);
    everywhere = { annotations: [...annotations, ...(row.elsewhere ?? []).map(annotation)] };
    const calls: string[] = [];
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost');
      expect(HERE.has(url.hostname), url.href).toBe(true);
      const method = init?.method ?? 'GET';
      if (method === LocalRoute.CreateAnnotation.method) {
        const [sent] = zBatchCreateAnnotationsRequest.parse(JSON.parse(String(init?.body))).annotations!;
        calls.push(`POST ${sent.sessionId} ${sent.targetEntryIndex}-${sent.targetEntryEndIndex} ${sent.value}`);
        return Response.json({ ids: ['new-1'] });
      }
      if (method === LocalRoute.DeleteAnnotation.method) {
        const id = url.pathname.split('/').at(-1)!;
        calls.push(`DELETE ${id}`);
        return id === row.refuseDelete ? new Response('no', { status: 500 }) : new Response(null, { status: 204 });
      }
      const there = { id: 'there', harness: Harness.ClaudeCode, startTime: '2026-12-01T09:00:00Z', durationMins: 5, totalTokens: 100, turnCount: 4, toolCallCount: 1, projectHash: PROJECT, project: 'demo-app', preview: 'Add retries to the importer and…' };
      const items = row.hit === undefined ? [] : [{ kind: 'transcript', transcript: { session: there, matches: [{ sessionId: there.id, entryIndex: row.hit, project: there.project, projectHash: PROJECT, role: 'user', score: 1, snippet: 'retries' }] } }];
      if (url.pathname.endsWith('/search')) return Response.json({ items, page: 1, perPage: 25, total: items.length, nextItems: [], revision: '0', ordinarySessionTotal: 0, helperThreadTotal: 0 });
      return Response.json({ sessions: [there] });
    }));
    const { result } = renderHook(() => useSessionNotes({
      sessionId: 'here', projectHash: PROJECT, annotations, reload: async () => { calls.push('reload'); },
    }));

    // the one choice a note has here is the reader alone
    expect(result.current.readers).toBeUndefined();
    for (const note of result.current.items) expect(note.reader).toBe(NoteReader.OnlyYou);
    if (row.items) expect(result.current.items.map((note) => ({ ...note, reader: note.reader.wire }))).toEqual(row.items.map((want) => expect.objectContaining(want)));

    const { save, remove, search } = row.act ?? {};
    let outcome: Promise<unknown> = Promise.resolve();
    await act(async () => {
      if (save) outcome = result.current.save!(save);
      if (remove) outcome = result.current.remove!(remove);
      if (search) outcome = Promise.resolve(result.current.search!(search));
      await outcome.catch(() => undefined);
    });
    if (row.fails) await expect(outcome).rejects.toThrow();
    else {
      const answer = await outcome;
      if (row.foundTitles) expect((answer as { title: string }[]).map((target) => target.title)).toEqual(row.foundTitles);
      if (row.found) expect((answer as { href: string }[]).map((target) => target.href)).toEqual(row.found);
    }
    if (row.calls) expect(calls).toEqual(row.calls);
    if (row.linkedFrom) {
      await waitFor(() => expect(Object.fromEntries(Object.entries(result.current.linkedFrom ?? {}).map(([id, from]) => [id, from.map((target) => target.href)]))).toEqual(row.linkedFrom));
    }
  });
});
