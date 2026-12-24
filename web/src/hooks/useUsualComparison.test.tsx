import { act, renderHook } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loadNamedCases } from '@/test/namedCases';
import { useUsualComparison } from './useUsualComparison';

interface UsualCase {
  name: string;
  others: number;
  minutes: number | null;
  ready: boolean;
  refused?: boolean;
  reads: number;
  want: string | null;
}

const FIXTURE = 'src/hooks/testdata/usual_comparison.yaml';
const CASES = loadNamedCases<UsualCase>(FIXTURE);
const session = (id: string, durationMins: number) => ({
  id, durationMins, harness: 'claude-code', startTime: '2026-08-12T10:00:00Z', totalTokens: 100, turnCount: 3, toolCallCount: 2, project: 'demo-app',
});

afterEach(() => { vi.unstubAllGlobals(); });

describe('useUsualComparison', () => {
  it.each(CASES.map((row) => [row.name, row] as const))('%s', async (_name, row) => {
    const sessions = [...Array.from({ length: row.others }, (_, index) => session(`other-${index}`, 10)), ...(row.minutes === null ? [] : [session('this', row.minutes)])];
    const read = vi.fn(async () => new Response(JSON.stringify(row.refused ? { error: 'refused' } : { sessions }), { status: row.refused ? 500 : 200, headers: { 'content-type': 'application/json' } }));
    vi.stubGlobal('fetch', read);
    const { result } = renderHook(() => useUsualComparison('this', row.ready));
    await act(async () => { await new Promise((done) => setTimeout(done, 0)); });
    expect(read).toHaveBeenCalledTimes(row.reads);
    expect(result.current?.[0].note ?? null).toBe(row.want);
  });
});
