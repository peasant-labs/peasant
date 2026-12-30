import { fireEvent, screen, waitFor } from '@testing-library/react';
import { Harness, newProjectHash, Role, SessionListItemKind, SessionPurpose } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { transcriptHref } from '@/lib/navigation/projectRoutes';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import { loadNamedCases } from '@/test/namedCases';
import { renderList } from '@/test/renderList';
import { GroupedSessionsSection } from './GroupedSessionsSection';

interface Case { name: string; matches: { entryIndex: number; snippet: string }[]; turn: number | null }
const FIXTURE = 'src/components/sessions/testdata/quoted_turns.yaml';
const PROJECT = newProjectHash('a'.repeat(64));
const FAMILY = 'hg-1';
const FOUND = 'found';
const THREAD = 'thread';

const row = (id: string, matches: Case['matches'] = []) => ({
  title: id,
  session: { id, harness: Harness.Codex, startTime: '2026-01-01T00:00:00Z', durationMins: 1, turnCount: 2, totalTokens: 10, toolCallCount: 0, projectHash: PROJECT },
  matches: matches.map((match) => ({ sessionId: id, project: 'orchard', projectHash: PROJECT, role: Role.Assistant, score: 1, ...match })),
});
const page = { page: 1, perPage: 25, total: 1, nextItems: [], revision: '0' };

/** A search that found one session, with one helper thread. */
function answerSearch(found: ReturnType<typeof row>, thread: ReturnType<typeof row>) {
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const { pathname } = new URL(input, 'http://mounted.test');
    if (pathname === LocalRoute.SearchMessages.path()) return Response.json({
      ...page, ordinarySessionTotal: 1, helperThreadTotal: 1,
      items: [{
        kind: SessionListItemKind.Transcript, transcript: found,
        helperGroups: [{ groupId: FAMILY, purpose: SessionPurpose.HelperReview, helperThreadCount: 1, memberScope: 'scope' }],
      }],
    });
    if (pathname.endsWith('/members')) return Response.json({ ...page, members: [{ kind: SessionListItemKind.Transcript, transcript: thread }] });
    return Response.json({ publications: [] });
  }));
}

/** Where a row's title leads. */
const opens = (id: string) => document.querySelector(`[data-session-id="${id}"] a`)?.getAttribute('href');

afterEach(() => { vi.unstubAllGlobals(); });

describe('where a search result opens', () => {
  for (const { name, matches, turn } of loadNamedCases<Case>(FIXTURE)) {
    const expected = (id: string) => transcriptHref(PROJECT, id, turn === null ? {} : { turn });

    it(name, async () => {
      answerSearch(row(FOUND, matches), row(THREAD));
      renderList(<GroupedSessionsSection variant="search" query="seedlings" label="results" columns={DEFAULT_LIST_COLUMNS} />);
      await screen.findByText(FOUND);
      expect(opens(FOUND)).toBe(expected(FOUND));
    });

    it(`${name}, in a helper thread`, async () => {
      answerSearch(row(FOUND), row(THREAD, matches));
      renderList(<GroupedSessionsSection variant="search" query="seedlings" label="results" columns={DEFAULT_LIST_COLUMNS} />);
      await screen.findByText(FOUND);
      fireEvent.click(document.querySelector(`[data-helper-family="${FAMILY}"] button`)!);
      await waitFor(() => expect(opens(THREAD)).toBe(expected(THREAD)));
      expect(opens(FOUND)).toBe(transcriptHref(PROJECT, FOUND));
    });
  }
});
