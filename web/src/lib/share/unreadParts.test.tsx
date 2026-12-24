import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { useState } from 'react';
import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { boundaryResponse } from '@/test/fixtures/redaction-review-boundaries';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { useRedactionPipeline, type RedactionCache, type RedactionScanTarget } from './redactionScan';
import { countUnreadParts, scanNoteWithUnreadParts, unreadPartsLine } from './unreadParts';

interface Case { name: string; sessions: { status: number; unread: unknown }[]; line: string | null }
const PATH = 'src/lib/share/testdata/unread-parts.yaml';
const fixture = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), PATH), 'utf8'), PATH), PATH) as unknown as { requiredNames: string[]; cases: Case[] };
requireExactRequiredFields(fixture as unknown as Record<string, unknown>, ['requiredNames', 'cases'], PATH);
requireUniqueNames(fixture.cases as unknown as Record<string, unknown>[], PATH);

function answer({ status, unread }: Case['sessions'][number]): Response {
  if (status !== 200) return Response.json({ error: 'refused' }, { status });
  if (unread === 0) return Response.json({ id: 'session' });
  return Response.json({ id: 'session', retainedUnknown: typeof unread === 'number' ? Array.from({ length: unread }, (_, position) => ({ position })) : unread });
}

afterEach(() => { vi.unstubAllGlobals(); });

describe('the parts peasant can’t read', () => {
  it('names its fixture cases', () => {
    expect(fixture.cases.map((entry) => entry.name)).toEqual(expect.arrayContaining(fixture.requiredNames));
  });

  it.each(fixture.cases)('$name', async ({ sessions, line }) => {
    const counts = await Promise.all(sessions.map((session) => countUnreadParts({ sessionId: 'session', fetchImpl: async () => answer(session) })));
    expect(unreadPartsLine(counts)).toBe(line);
    // The scan's own note stays, with its details; the count joins it.
    const note = { line: 'one line couldn’t be read.', detail: 'line 4' };
    expect(scanNoteWithUnreadParts(undefined, counts)).toEqual(line === null ? undefined : { line });
    expect(scanNoteWithUnreadParts(note, counts)).toEqual(line === null ? note : { line: `${note.line} ${line}`, detail: note.detail });
  });

  function mountScan(targets: RedactionScanTarget[]) {
    return renderHook(() => {
      const [cache, setCache] = useState<RedactionCache>(() => new Map());
      return useRedactionPipeline(targets, 'standard', false, cache, setCache);
    });
  }

  it('holds the review until the count is known', async () => {
    let settle: (response: Response) => void = () => {};
    vi.stubGlobal('fetch', vi.fn((url: string) => (url.includes('/sync/redactions')
      ? Promise.resolve(Response.json(boundaryResponse()))
      : new Promise<Response>((done) => { settle = done; }))));
    const hook = mountScan([{ id: 'session' }]);
    await waitFor(() => expect(vi.mocked(fetch)).toHaveBeenCalledTimes(2));
    expect(hook.result.current.phase).toBe('scanning');
    expect(hook.result.current.isReviewReady()).toBe(false);
    await act(async () => settle(answer({ status: 200, unread: 3 })));
    await waitFor(() => expect(hook.result.current.isReviewReady()).toBe(true));
    expect(hook.result.current.sessionUnreadParts.get('session')).toBe(3);
  });
});
