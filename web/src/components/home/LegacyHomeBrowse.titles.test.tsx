import { cleanup, screen, waitFor } from '@testing-library/react';
import { renderList } from '@/test/renderList';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { parse } from 'yaml';
import { PageSize } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import LegacyHomeBrowse from './LegacyHomeBrowse';
import { PUBLICATIONS_PATH } from '@/lib/api/publications';
import { UNTITLED_NOTE } from '@/components/sessions/sessionRow';
import source from './testdata/every_session_titles.yaml?raw';

interface Case {
  name: string;
  sessions: { id: string; preview?: string }[];
  pages: Record<string, string>[];
  names: string[];
  reads: number[];
  search?: { query: string; names: string[]; reads: number[] };
}
const fixture = parse(source) as { requiredNames: string[]; cases: Case[] };

const channel = vi.hoisted(() => ({ data: undefined as unknown }));
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({ data: channel.data, connected: true, channelFault: null, connectionFault: null, refresh: () => {} }),
}));

const summary = ({ id, preview }: Case['sessions'][number], index: number) => ({
  id, harness: 'codex', startTime: `2026-01-0${9 - index}T00:00:00Z`, durationMins: 1, turnCount: 2, totalTokens: 10, toolCallCount: 0,
  project: 'demo-project', projectHash: 'a'.repeat(64), ...(preview === undefined ? {} : { preview }),
});

/** Answers the grouped list's pages and records which were asked for. */
function mount(entry: Case): { reads: number[]; search: (query: string) => void } {
  const reads: number[] = [];
  channel.data = { sessions: entry.sessions.map(summary) };
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://mounted.test');
    if (url.pathname === PUBLICATIONS_PATH) return Response.json({ publications: [] });
    if (url.pathname !== LocalRoute.ListSessions.path()) throw new Error(`unexpected request ${url.pathname}`);
    const page = Number(url.searchParams.get('page'));
    reads.push(page);
    const titles = entry.pages[page - 1];
    if (!titles) return Response.json({ error: 'the store is locked by another process' }, { status: 500 });
    const items = (of: Record<string, string> = {}) => Object.entries(of).map(([id, title]) => ({ kind: 'transcript', transcript: { session: summary({ id }, 0), title } }));
    return Response.json({
      items: items(titles),
      nextItems: items(entry.pages[page]), page, perPage: PageSize.P100, total: (entry.pages.length - 1) * PageSize.P100 + 1, revision: '1',
      ordinarySessionTotal: entry.sessions.length, helperThreadTotal: 0,
    });
  }));
  const list = (query: string) => <LegacyHomeBrowse view="flat" query={query} columns={DEFAULT_LIST_COLUMNS} onTotals={() => {}} />;
  const { rerender } = renderList(list(''));
  return { reads, search: (query: string) => rerender(list(query)) };
}

/** The names on screen, as a person reads them. */
const names = () => screen.getAllByRole('link').map((link) => link.textContent?.replace(UNTITLED_NOTE, ''));

describe('the names in "every session"', () => {
  afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

  it('keeps every required case', () => {
    expect(fixture.cases.map((entry) => entry.name)).toEqual(fixture.requiredNames);
  });

  it.each(fixture.cases)('$name', async (entry) => {
    const { reads, search } = mount(entry);
    await waitFor(() => expect(reads).toEqual(entry.reads));
    await waitFor(() => expect(names()).toEqual(entry.names));
    if (!entry.search) return;
    search(entry.search.query);
    await waitFor(() => expect(names()).toEqual(entry.search!.names));
    expect(reads).toEqual(entry.search.reads);
  });
});
