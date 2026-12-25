import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { useMemo, useState } from 'react';
import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { boundaryResponse } from '@/test/fixtures/redaction-review-boundaries';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { everyScanPassed, useRedactionPipeline, type HeldSession, type RedactionCache, type RedactionScanTarget } from './redactionScan';
import { countUnreadParts, scanNoteWithUnreadParts, UnreadPartsCounting, unreadPartsLine } from './unreadParts';

interface Case { name: string; sessions: { status: number; unread: unknown }[]; line: string | null }
const PATH = 'src/lib/share/testdata/unread-parts.yaml';
const fixture = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), PATH), 'utf8'), PATH), PATH) as unknown as { requiredNames: string[]; cases: Case[] };
requireExactRequiredFields(fixture as unknown as Record<string, unknown>, ['requiredNames', 'cases'], PATH);
requireUniqueNames(fixture.cases as unknown as Record<string, unknown>[], PATH);

// The server's own answers, which the Go test serves and publishes from.
interface ServedCase { name: string; leftOut: number; served: object[] | null }
const SERVED_PATH = '../internal/api/testdata/unread_parts_count.yaml';
const served = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), SERVED_PATH), 'utf8'), SERVED_PATH), SERVED_PATH) as unknown as { requiredNames: string[]; cases: ServedCase[] };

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

  it('counts every shared case', () => {
    expect(served.cases.map((entry) => entry.name)).toEqual(expect.arrayContaining(served.requiredNames));
  });

  it.each(served.cases)('counts what a publish leaves out: $name', async ({ leftOut, served: retainedUnknown }) => {
    const session = { id: 'session', ...(retainedUnknown ? { retainedUnknown } : {}) };
    expect(await countUnreadParts({ sessionId: 'session', fetchImpl: async () => Response.json(session) })).toBe(leftOut);
  });
});

describe('the review while the parts are counted', () => {
  function mountScan(ids: string[] = ['session'], heldSession?: HeldSession) {
    return renderHook(() => {
      const [cache, setCache] = useState<RedactionCache>(() => new Map());
      const targets = useMemo<RedactionScanTarget[]>(() => ids.map((id) => ({ id })), []);
      return { ...useRedactionPipeline(targets, 'standard', false, cache, setCache, heldSession), cache, targets };
    });
  }

  /** Scans answer at once; each whole session answers when the test settles it. */
  function installSessions() {
    const reads: ((response: Response) => void)[] = [];
    vi.stubGlobal('fetch', vi.fn((url: string) => (url.includes('/sync/redactions')
      ? Promise.resolve(Response.json(boundaryResponse()))
      : new Promise<Response>((done) => { reads.push(done); }))));
    return reads;
  }

  it.each([
    { name: 'a count that arrives', status: 200, unread: 3, count: 3 },
    { name: 'a count that fails', status: 500, unread: 0, count: null },
  ])('shows the review, and passes it after $name', async ({ status, unread, count }) => {
    const reads = installSessions();
    const hook = mountScan();
    await waitFor(() => expect(reads).toHaveLength(1));
    const passed = () => everyScanPassed(hook.result.current.cache, 'standard', hook.result.current.targets);
    expect(hook.result.current.phase).toBe('ready');
    expect(hook.result.current.sessionRedactions.has('session')).toBe(true);
    expect(hook.result.current.sessionUnreadParts.get('session')).toBe(UnreadPartsCounting);
    expect(unreadPartsLine([...hook.result.current.sessionUnreadParts.values()])).toBe('counting the parts peasant can’t read…');
    expect(hook.result.current.counting).toBe(true);
    expect(hook.result.current.isReviewReady()).toBe(false);
    expect(passed()).toBe(false);
    await act(async () => reads[0](answer({ status, unread })));
    await waitFor(() => expect(hook.result.current.counting).toBe(false));
    expect(hook.result.current.sessionUnreadParts.get('session')).toBe(count);
    expect(hook.result.current.isReviewReady()).toBe(true);
    expect(passed()).toBe(true);
  });

  it('scans the next session while one is counted, and counts one at a time', async () => {
    const reads = installSessions();
    const hook = mountScan(['one', 'two']);
    await waitFor(() => expect(hook.result.current.phase).toBe('ready'));
    expect(reads).toHaveLength(1);
    await act(async () => reads[0](answer({ status: 200, unread: 1 })));
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(hook.result.current.isReviewReady()).toBe(false);
    await act(async () => reads[1](answer({ status: 200, unread: 2 })));
    await waitFor(() => expect(hook.result.current.isReviewReady()).toBe(true));
    expect([...hook.result.current.sessionUnreadParts.values()]).toEqual([1, 2]);
  });

  it('keeps the count of the newest scan', async () => {
    const reads = installSessions();
    const hook = mountScan();
    await waitFor(() => expect(reads).toHaveLength(1));
    act(() => hook.result.current.runScan(true));
    await waitFor(() => expect(hook.result.current.phase).toBe('ready'));
    await act(async () => reads[0](answer({ status: 200, unread: 9 })));
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(hook.result.current.counting).toBe(true);
    await act(async () => reads[1](answer({ status: 200, unread: 4 })));
    await waitFor(() => expect(hook.result.current.sessionUnreadParts.get('session')).toBe(4));
  });

  it.each([
    { name: 'the page’s own read', held: () => Promise.resolve({ retainedUnknown: [{}, {}] }), reads: 0 },
    { name: 'a new read when the page’s read failed', held: () => Promise.reject(new Error('lost')), reads: 1 },
    { name: 'a new read when the page’s read is of another version', held: () => Promise.resolve(null), reads: 1 },
    { name: 'a new read when the page has none', held: () => null, reads: 1 },
  ])('counts on $name', async ({ held, reads: expected }) => {
    const reads = installSessions();
    const hook = mountScan(['session'], held);
    if (expected) {
      await waitFor(() => expect(reads).toHaveLength(1));
      await act(async () => reads[0](answer({ status: 200, unread: 2 })));
    }
    await waitFor(() => expect(hook.result.current.sessionUnreadParts.get('session')).toBe(2));
    expect(reads).toHaveLength(expected);
    // A re-scan never trusts what the page read before it.
    act(() => hook.result.current.runScan(true));
    await waitFor(() => expect(reads).toHaveLength(expected + 1));
  });
});
