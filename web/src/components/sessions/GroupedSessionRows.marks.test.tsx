import { screen, waitFor } from '@testing-library/react';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import { markedText } from '@/test/markedText';
import { loadNamedCases } from '@/test/namedCases';
import { renderList } from '@/test/renderList';
import { GroupedSessionsSection } from './GroupedSessionsSection';

interface Case { name: string; query: string; text: string; shows: string }
const FIXTURE = 'src/lib/search/testdata/matched_words.yaml';
const TITLE = 'Read the station';
const [inCode, inBrackets] = loadNamedCases<Case>(FIXTURE);

const answer = (snippet: string) => Response.json({
  page: 1, perPage: 25, total: 1, nextItems: [], revision: '0', ordinarySessionTotal: 1, helperThreadTotal: 0,
  items: [{
    kind: 'transcript', helperGroups: [],
    transcript: {
      title: TITLE, session: { id: 'sess-1', harness: 'codex', startTime: '2026-01-01T00:00:00Z', durationMins: 1, turnCount: 2, totalTokens: 10, toolCallCount: 0, projectHash: 'a'.repeat(64) },
      matches: [{ sessionId: 'sess-1', project: 'orchard', projectHash: 'a'.repeat(64), entryIndex: 1, role: 'assistant', snippet, score: 1 }],
    },
  }],
});
const search = (query: string) => <GroupedSessionsSection variant="search" query={query} label="results" columns={DEFAULT_LIST_COLUMNS} />;
const shown = () => markedText(document.querySelector('.session-snippet')!);

afterEach(() => { vi.unstubAllGlobals(); });

describe('the text a search found, in the list', () => {
  it('marks the searched words, and keeps the marks of the old results until the next ones are here', async () => {
    let answerNext = (_: Response) => {};
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const { pathname, searchParams } = new URL(input, 'http://mounted.test');
      if (pathname !== LocalRoute.SearchMessages.path()) return Response.json({ publications: [] });
      return searchParams.get('q') === inCode.query ? answer(inCode.text) : new Promise<Response>((resolve) => { answerNext = resolve; });
    }));
    const { rerender } = renderList(search(inCode.query));
    await screen.findByText(TITLE);
    expect(shown()).toBe(`assistant: ${inCode.shows}`);

    rerender(search(`${inBrackets.query} snow`));
    await waitFor(() => expect(fetch).toHaveBeenCalledWith(expect.stringContaining('snow')));
    expect(shown()).toBe(`assistant: ${inCode.shows}`);
    answerNext(answer(inBrackets.text));
    await waitFor(() => expect(shown()).toBe(`assistant: ${inBrackets.shows}`));
  });
});
