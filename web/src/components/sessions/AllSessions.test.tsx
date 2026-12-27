import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest';
import { screen, cleanup, fireEvent, waitFor, within } from '@testing-library/react';
import { renderList } from '@/test/renderList';
import { Harness } from '@peasant-labs/schema';
import type { SessionSummary } from '@/types/messages';
import type { ProjectHash } from '@/lib/navigation/projectRoutes';
import type { ComponentProps } from 'react';
import { AllSessions } from './AllSessions';
import { UNTITLED_NOTE } from './sessionRow';
import { ALL_LIST_COLUMNS, DEFAULT_LIST_COLUMNS, listColumnsOf } from '@/lib/sessions/listColumns';
import tokenSource from '@/lib/sessions/testdata/token_counts.yaml?raw';
import { ArtifactIdentityTestId } from '@/lib/identity/ArtifactIdentityLine';
import { listedOwnerCases, unlistedOwnerCases } from '@/test/fixtures/localOwner';
import { harnessName } from '@/lib/harnessName';
import pageSource from './testdata/all_sessions_pages.yaml?raw';
import stateSource from './testdata/publish_state.yaml?raw';
import { parse } from 'yaml';

/** A syntactically valid ProjectHash (64 chars) — parseProjectHash rejects
 *  anything shorter, which is what makes a row unopenable. */
function hash(seed: string): ProjectHash {
  return seed.repeat(64).slice(0, 64) as ProjectHash;
}

function session(over: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: 'e5773272aaaa',
    harness: Harness.ClaudeCode,
    startTime: '2026-08-12T14:20:00.000Z',
    durationMins: 1,
    toolCallCount: 0,
    totalTokens: 28_600,
    turnCount: 4,
    project: 'tmp',
    projectHash: hash('a'),
    ...over,
  } as SessionSummary;
}

const LIST: ComponentProps<typeof AllSessions> = { sessions: [], title: 'every session', columns: DEFAULT_LIST_COLUMNS };
const list = (props: Partial<ComponentProps<typeof AllSessions>>) => <AllSessions {...LIST} {...props} />;

const tokenCases = (parse(tokenSource) as {
  cases: { name: string; totalTokens: number; cell: string }[];
}).cases;
const pageFixture = parse(pageSource) as { requiredNames: string[]; cases: { name: string; total: number; first: number; pages: number; last: number; matchIndex: number }[] };
const stateFixture = parse(stateSource) as { requiredNames: string[]; cases: { name: string; publication?: { state: string; autoPublish: boolean }; said?: string }[] };
const REQUIRED_TOKEN_CASES = ['a session with tokens', 'a harness that reports none'];

describe('AllSessions', () => {
  it('reads every token case', () => {
    expect(tokenCases.map((entry) => entry.name)).toEqual(REQUIRED_TOKEN_CASES);
  });

  afterEach(cleanup);

  beforeEach(() => { vi.stubGlobal('fetch', vi.fn(async () => Response.json({ publications: [] }))); });
  afterEach(() => vi.unstubAllGlobals());

  const row = (id: string) => document.querySelector(`[data-session-id="${id}"]`)?.closest('tr') as HTMLElement;

  it('opens the session from its title', () => {
    renderList(list({ sessions: [session({ preview: 'add a dry run' })] }));
    expect(screen.getByRole('link', { name: `“add a dry run” ${UNTITLED_NOTE}` })).toHaveAttribute('href', `/projects/${hash('a')}/e5773272aaaa`);
  });

  it('renders a session with no project hash as static text, not a broken link', () => {
    renderList(list({ sessions: [session({ projectHash: undefined, project: undefined })] }));
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
    expect(row('e5773272aaaa')).toHaveTextContent('e5773272');
  });

  it('calls a project by its short name and keeps the recorded one for hovering and for screen readers', () => {
    const project = 'github.com:example-org/garden-app';
    renderList(list({ sessions: [session({ project })] }));
    const cell = screen.getByTitle(project);
    expect(within(cell).getByText('garden-app')).toHaveAttribute('aria-hidden', 'true');
    expect(within(cell).getByText(project)).toBeInTheDocument();
  });

  it('finds a session by its project, its harness, its short id and its first message', () => {
    const sessions = [
      session({ id: 'aaaa1111zzzz', project: 'peasant', projectHash: hash('b') }),
      session({ id: 'bbbb2222zzzz', project: 'village', projectHash: hash('c'), preview: 'fix the redaction gate' }),
    ];
    const found = (query: string) => {
      const { unmount } = renderList(list({ sessions, query }));
      const ids = [...document.querySelectorAll('[data-session-id]')].map((node) => node.getAttribute('data-session-id'));
      unmount();
      return ids;
    };
    expect(found('village')).toEqual(['bbbb2222zzzz']);
    expect(found('aaaa1111')).toEqual(['aaaa1111zzzz']);
    expect(found('redaction')).toEqual(['bbbb2222zzzz']);
    expect(found('claude')).toHaveLength(2);
  });

  it('says how many a search found, or only that nothing matches', () => {
    const sessions = [session({ id: 'aaaa1111zzzz', project: 'peasant' }), session({ id: 'bbbb2222zzzz', project: 'village' })];
    const { rerender } = renderList(list({ sessions, query: 'village' }));
    expect(screen.getByText('1 session of 2')).toBeInTheDocument();
    rerender(list({ sessions, query: 'nothing-matches-this' }));
    expect(screen.getByRole('status')).toHaveTextContent('no sessions match “nothing-matches-this”.');
    expect(screen.queryByText(/of 2/)).not.toBeInTheDocument();
  });

  it.each(pageFixture.cases)('cuts the list into pages and searches all of them: $name', ({ total, first, pages, last, matchIndex }) => {
    const sessions = Array.from({ length: total }, (_, index) => session({
      id: `id${String(index).padStart(6, '0')}`,
      startTime: new Date(Date.UTC(2026, 0, 1) - index * 3_600_000).toISOString(),
      project: index === matchIndex ? 'needle' : 'haystack',
    }));
    const drawn = () => document.querySelectorAll('[data-session-id]');
    const { rerender } = renderList(list({ sessions }));
    expect(drawn()).toHaveLength(first);
    expect(screen.getByText(`page 1 of ${pages}`)).toBeInTheDocument();
    if (pages > 1) {
      fireEvent.click(screen.getByRole('button', { name: `page ${pages}` }));
      expect(drawn()).toHaveLength(last);
    }
    rerender(list({ sessions, query: 'needle' }));
    expect([...drawn()].map((node) => node.getAttribute('data-session-id'))).toEqual([sessions[matchIndex].id]);
    expect(screen.getByText('page 1 of 1')).toBeInTheDocument();
  });

  it('keeps every required page case and publish state', () => {
    expect(pageFixture.cases.map(({ name }) => name)).toEqual(pageFixture.requiredNames);
    expect(stateFixture.cases.map(({ name }) => name)).toEqual(stateFixture.requiredNames);
  });

  it('shows the rows first, then reads the publish state once for the page of them', async () => {
    const sessions = stateFixture.cases.map(({ name }, index) => session({ id: `state-${index}`, preview: name }));
    let answer = (_: Response) => {};
    vi.mocked(fetch).mockReturnValue(new Promise<Response>((settle) => { answer = settle; }));
    renderList(list({ sessions }));
    expect(document.querySelectorAll('[data-session-id]')).toHaveLength(sessions.length);
    expect(document.querySelector('.session-state')).toBeNull();
    expect(fetch).toHaveBeenCalledTimes(1);
    const asked = new URL(String(vi.mocked(fetch).mock.calls[0][0]), 'http://mounted.test');
    expect(asked.searchParams.get('sessionIds')?.split(',').sort()).toEqual(sessions.map(({ id }) => id).sort());
    answer(Response.json({ publications: stateFixture.cases.flatMap(({ publication }, index) => publication
      ? [{ sessionId: `state-${index}`, outsideSelection: false, ...publication }] : []) }));
    await waitFor(() => expect(document.querySelector('.session-state')).not.toBeNull());
    stateFixture.cases.forEach(({ said }, index) => {
      const status = row(`state-${index}`).querySelector('.session-state');
      if (said) expect(status).toHaveTextContent(said); else expect(status).toBeNull();
    });
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it('asks for the publish state of the next page only when it is shown, and keeps the list when the read fails', async () => {
    vi.mocked(fetch).mockRejectedValue(new TypeError('offline'));
    const sessions = Array.from({ length: 30 }, (_, index) => session({ id: `sess-${index}`, startTime: new Date(Date.UTC(2026, 0, 1) - index).toISOString() }));
    renderList(list({ sessions }));
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    fireEvent.click(screen.getByRole('button', { name: 'page 2' }));
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
    expect(document.querySelectorAll('[data-session-id]')).toHaveLength(5);
  });

  for (const testCase of listedOwnerCases) {
    it(`renders the projected owner: ${testCase.name}`, () => {
      renderList(list({ sessions: [session({ owner: testCase.identity })] }));
      const line = screen.getByTestId(ArtifactIdentityTestId.Owner.wire);
      expect(line).toHaveTextContent(testCase.ownerText);
      expect(line).toHaveAttribute('data-owner', testCase.ownerText);
    });
  }

  for (const testCase of unlistedOwnerCases) {
    it(`says nothing about an owner that is this computer: ${testCase.name}`, () => {
      renderList(list({ sessions: [session({ owner: testCase.identity })] }));
      expect(screen.queryByTestId(ArtifactIdentityTestId.Owner.wire)).not.toBeInTheDocument();
    });
  }

  for (const testCase of tokenCases) {
    it(`states a token count only when there is one: ${testCase.name}`, () => {
      renderList(list({ sessions: [session({ totalTokens: testCase.totalTokens })], columns: listColumnsOf(['tokens']) }));
      expect(screen.getAllByRole('cell').at(-1)).toHaveTextContent(testCase.cell);
    });
  }

  it('shows every column the reader can add', () => {
    renderList(list({ sessions: [session({ inputSubmissionCount: 3 })], columns: ALL_LIST_COLUMNS }));
    expect(screen.getAllByRole('columnheader').map((head) => head.textContent)).toEqual(ALL_LIST_COLUMNS.map(({ label }) => label));
    expect(row('e5773272aaaa')).toHaveTextContent(new RegExp(harnessName(Harness.ClaudeCode), 'i'));
    expect(row('e5773272aaaa')).toHaveTextContent('3 input submissions');
    expect(row('e5773272aaaa')).toHaveTextContent('2026');
  });

  it('says so in home’s words when nothing is indexed', () => {
    renderList(list({}));
    expect(screen.getByText('no sessions indexed yet')).toBeInTheDocument();
  });

  it('orders newest first', () => {
    renderList(list({ sessions: [
      session({ id: 'older0000000', startTime: '2026-08-01T10:00:00.000Z' }),
      session({ id: 'newer0000000', startTime: '2026-08-20T10:00:00.000Z' }),
    ] }));
    expect(screen.getAllByRole('link')[0]).toHaveTextContent('newer000');
  });
});
