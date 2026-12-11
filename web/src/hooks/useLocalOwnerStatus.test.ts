/**
 * The shared local-owner read, mounted the way the app mounts it twice: the
 * prompt banner and the settings row each call this hook, so concurrent
 * readers must pay for one in-flight read, and a decision recorded on one
 * surface (the settings row's fresh read) must stand the prompt banner down
 * through the same shared state — not leave it up until a navigation.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import { useLocalOwnerStatus } from './useLocalOwnerStatus';
import { dueLocalOwnerStatus, settledLocalOwnerStatus } from '@/test/fixtures/localOwner';

type ScriptedAnswer = () => { status: number; body: unknown };

/** Answers are shifted in order; an empty queue refuses with a server error. */
let answers: ScriptedAnswer[];

beforeEach(() => {
  answers = [];
  vi.stubGlobal('fetch', vi.fn(async () => {
    const next = answers.shift();
    const answer = next ? next() : { status: 500, body: { error: 'no scripted answer' } };
    return { ok: answer.status < 300, status: answer.status, json: async () => answer.body };
  }));
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('useLocalOwnerStatus', () => {
  it('serves concurrent readers with one in-flight read and one shared answer', async () => {
    let release!: () => void;
    const gate = new Promise<void>((done) => { release = done; });
    let reads = 0;
    vi.stubGlobal('fetch', vi.fn(async () => {
      reads += 1;
      await gate;
      return { ok: true, status: 200, json: async () => dueLocalOwnerStatus() };
    }));

    const banner = renderHook(() => useLocalOwnerStatus());
    const row = renderHook(() => useLocalOwnerStatus());
    // Both readers are out; the shared slot carries the single in-flight read.
    expect(reads).toBe(1);
    expect(banner.result.current.status).toBeNull();
    expect(row.result.current.status).toBeNull();

    await act(async () => { release(); });
    await waitFor(() => expect(banner.result.current.status).not.toBeNull());
    // One answer, shared by identity: both readers see the same status.
    expect(row.result.current.status).toBe(banner.result.current.status);
    expect(reads).toBe(1);
  });

  it('a fresh read after a decision stands every mounted reader down', async () => {
    answers.push(() => ({ status: 200, body: dueLocalOwnerStatus() }));
    answers.push(() => ({ status: 200, body: settledLocalOwnerStatus('declined') }));
    const banner = renderHook(() => useLocalOwnerStatus());
    const row = renderHook(() => useLocalOwnerStatus());
    await waitFor(() => expect(banner.result.current.status?.prompt.state).toBe('due'));
    expect(row.result.current.status?.prompt.state).toBe('due');

    // The settings row records its decision and re-reads fresh; the banner
    // must see the settled state too, without a navigation or reload.
    await act(async () => { row.result.current.read(true); });
    await waitFor(() => expect(banner.result.current.status?.prompt.state).toBe('declined'));
    expect(row.result.current.status?.prompt.state).toBe('declined');
  });

  it('a refused or unreadable read reaches every reader, and a retry re-reads', async () => {
    answers.push(() => ({ status: 500, body: { error: 'the store is broken' } }));
    answers.push(() => ({ status: 200, body: dueLocalOwnerStatus() }));
    const banner = renderHook(() => useLocalOwnerStatus());
    const row = renderHook(() => useLocalOwnerStatus());
    // The validated transport words the refusal; the shared state carries it.
    await waitFor(() => expect(banner.result.current.error).toContain('was refused (HTTP 500)'));
    expect(row.result.current.error).toBe(banner.result.current.error);
    expect(banner.result.current.status).toBeNull();

    await act(async () => { banner.result.current.read(); });
    await waitFor(() => expect(banner.result.current.error).toBeNull());
    expect(banner.result.current.status?.prompt.state).toBe('due');
    expect(row.result.current.status).toBe(banner.result.current.status);
  });

  it('an older read that settles late never clobbers a newer read', async () => {
    // The first read stalls; a fresh read overtakes it and answers first.
    let releaseStale!: () => void;
    const stale = new Promise<void>((done) => { releaseStale = done; });
    let call = 0;
    const stalled = vi.fn(async () => {
      call += 1;
      if (call === 1) {
        await stale;
        return { ok: true, status: 200, json: async () => dueLocalOwnerStatus() };
      }
      return { ok: true, status: 200, json: async () => settledLocalOwnerStatus('completed') };
    });
    vi.stubGlobal('fetch', stalled as unknown as typeof fetch);

    const hook = renderHook(() => useLocalOwnerStatus());
    await waitFor(() => expect(call).toBe(1));
    await act(async () => { hook.result.current.read(true); });
    await waitFor(() => expect(hook.result.current.status?.prompt.state).toBe('completed'));
    // The stalled first read settles late with the stale due answer.
    await act(async () => { releaseStale(); });
    await act(async () => {});
    expect(hook.result.current.status?.prompt.state).toBe('completed');
  });
});
