import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { WholeDocumentStatus, type TranscriptViewModel } from '@peasant-labs/fairtrade/ui';
import { loadNamedCases } from '@/test/namedCases';
import { useWholeSession } from './useWholeSession';

interface ReadCase {
  name: string;
  stored: number;
  counted?: number;
  load: boolean;
  httpStatus?: number;
  after?: 'new version';
  status: string;
  turns?: number;
  reads: number;
}

const FIXTURE = 'src/components/session-detail/v2/lib/testdata/whole_session.yaml';
const CASES = loadNamedCases<ReadCase>(FIXTURE);
const cook = (_detail: unknown, turns: unknown[]) => ({ turns }) as unknown as TranscriptViewModel;

afterEach(() => vi.unstubAllGlobals());

describe('useWholeSession', () => {
  it.each(CASES.map((row) => [row.name, row] as const))('%s', async (_name, row) => {
    let answer = () => undefined as void;
    const fetchSession = vi.fn(() => new Promise<Response>((resolve) => {
      answer = () => resolve(row.httpStatus
        ? new Response('no', { status: row.httpStatus })
        : Response.json({ id: 'here', revision: '7', turns: Array.from({ length: row.stored }, (_, index) => ({ index })) }));
    }));
    vi.stubGlobal('fetch', fetchSession);
    const { result, rerender } = renderHook(
      ({ representation }) => useWholeSession({ sessionId: 'here', representation, totalTurns: row.counted, cook }),
      { initialProps: { representation: 'v1' } },
    );
    if (row.load) {
      // a second request while one is under way starts nothing
      act(() => { result.current.wholeDocument.load?.(); result.current.wholeDocument.load?.(); });
      expect(result.current.wholeDocument.status).toBe(WholeDocumentStatus.Loading);
    }
    if (row.after) rerender({ representation: 'v2' });
    await act(async () => { answer(); await Promise.resolve(); });
    await waitFor(() => expect(result.current.wholeDocument.status.wire).toBe(row.status));
    expect(result.current.whole?.turns.length).toBe(row.turns);
    expect(result.current.wholeDocument.viewModel?.turns.length).toBe(row.turns);
    expect(fetchSession).toHaveBeenCalledTimes(row.reads);
  });
});
