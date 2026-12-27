import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { renderList } from '@/test/renderList';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Harness } from '@peasant-labs/schema';
import { harnessName } from '@/lib/harnessName';
import { DEFAULT_LIST_COLUMNS, listColumnsOf } from '@/lib/sessions/listColumns';
import { HelperThreadsLabels } from './GroupedSessionRows';
import { GroupedSessionsLabels, GroupedSessionsSection } from './GroupedSessionsSection';
import { PUBLICATIONS_PATH } from '@/lib/api/publications';
import type { LocalSessionListPayload } from '@/lib/api/grouped';

const PROJECT_HASH = 'a'.repeat(64);

function session(id: string) {
  return {
    id,
    harness: 'codex',
    startTime: '2026-01-01T00:00:00Z',
    durationMins: 1,
    turnCount: 2,
    totalTokens: 10,
    toolCallCount: 0,
    projectHash: PROJECT_HASH,
  };
}

// The rendered fixture: one owner with one helper group, whose member page
// holds one helper session.
const STORE_LOCKED = 'the store is locked by another process';
const OWNER = { ...session('agent-a1'), harness: Harness.ClaudeCode };
const MEMBER = session('agent-b1');
const GROUP_ID = 'hg_p1';

/** The closed helper group's button, found by the group it opens rather than by its words. */
function collapsedGroupToggle(groupId: string): HTMLElement {
  const group = document.querySelector(`[data-helper-family="${groupId}"]`);
  if (!group) throw new Error(`helper group ${groupId} is not rendered`);
  return within(group as HTMLElement).getByRole('button', { expanded: false });
}

function listResponse(): LocalSessionListPayload {
  return {
    page: 1,
    perPage: 25,
    total: 1,
    nextItems: [],
    revision: '0',
    ordinarySessionTotal: 1,
    helperThreadTotal: 2,
    items: [
      {
        kind: 'transcript',
        transcript: { session: OWNER },
        helperGroups: [{ groupId: GROUP_ID, purpose: 'helper_review', helperThreadCount: 2, memberScope: 'scope-p1' }],
      },
    ],
  } as unknown as LocalSessionListPayload;
}

function okResponse(payload: unknown) {
  return Promise.resolve({ ok: true, json: async () => payload } as Response);
}

describe('GroupedSessionsSection', () => {
  let fetchMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(listResponse());
      if (url.pathname === '/api/v1/session-groups/hg_p1/members') {
        return okResponse({ members: [{ kind: 'transcript', transcript: { session: MEMBER } }], nextItems: [], page: 1, perPage: 25, total: 2, revision: '0' });
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    vi.stubGlobal('fetch', fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('names the harness in its column the way people write it, not by its id', async () => {
    renderList(<GroupedSessionsSection columns={listColumnsOf(['harness'])} variant="sessions" label="all sessions" />);
    expect(await screen.findByRole('cell', { name: new RegExp(`^${harnessName(OWNER.harness)}$`, 'i') })).toBeInTheDocument();
    expect(screen.queryByRole('cell', { name: OWNER.harness })).not.toBeInTheDocument();
  });

  it('is a one-line table, so a narrow one puts the figures under the title', async () => {
    const { container } = renderList(<GroupedSessionsSection columns={listColumnsOf(['tokens'])} variant="sessions" label="all sessions" />);
    await screen.findByText(OWNER.id);
    expect(container.querySelector('.libt')).toHaveClass('libt-one-line');
    // Under the title a column has no head, so its figure says what it counts.
    const tokens = [...container.querySelectorAll('.libt-row > .tbl-td')].at(-1);
    expect(tokens?.querySelector('.libt-unit')).toHaveTextContent('tokens');
  });

  it('says what went wrong without the request line, and reads the list again', async () => {
    fetchMock.mockResolvedValueOnce(Response.json({ error: STORE_LOCKED }, { status: 500 }));
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    expect(await screen.findByText(GroupedSessionsLabels.LoadFailed)).toBeInTheDocument();
    expect(screen.getByText(STORE_LOCKED)).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/view=grouped/);
    fireEvent.click(screen.getByRole('button', { name: GroupedSessionsLabels.TryAgain }));
    expect(await screen.findByText(OWNER.id)).toBeInTheDocument();
  });

  it('fetches the grouped route and renders its items and counts', async () => {
    const onTotals = vi.fn();
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" onTotals={onTotals} />);
    expect(await screen.findByText('agent-a1')).toBeInTheDocument();
    expect(onTotals).toHaveBeenLastCalledWith(expect.objectContaining({ ordinarySessionTotal: 1, helperThreadTotal: 2 }));
    const listCalls = fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'));
    expect(listCalls).toHaveLength(1);
  });

  it('pages the grouped list and renders the numbered pager from the server total', async () => {
    const pageOne = {
      ...listResponse(),
      total: 60,
      nextItems: [{ kind: 'transcript', transcript: { session: session('agent-next') } }],
      items: [{ kind: 'transcript', transcript: { session: session('agent-a1') } }],
    } as unknown as LocalSessionListPayload;
    const pageTwo = {
      ...listResponse(),
      page: 2,
      total: 60,
      nextItems: [],
      items: [{ kind: 'transcript', transcript: { session: session('page-two') } }],
    } as unknown as LocalSessionListPayload;
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') {
        return okResponse(url.searchParams.get('page') === '2' ? pageTwo : pageOne);
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    expect(await screen.findByText('agent-a1')).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('page 1 of 3');
    await userEvent.click(screen.getByRole('button', { name: 'page 2' }));
    expect(await screen.findByText('page-two')).toBeInTheDocument();
    const pageCalls = fetchMock.mock.calls
      .map((call) => new URL(String(call[0])))
      .filter((url) => url.pathname === '/api/v1/sessions');
    expect(pageCalls.at(-1)?.searchParams.get('page')).toBe('2');
    expect(pageCalls.at(-1)?.searchParams.get('perPage')).toBe('25');
    expect(screen.getByRole('status')).toHaveTextContent('page 2 of 3');
  });

  it('pages grouped search results through the same numbered pager', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/search') {
        const page = Number(url.searchParams.get('page') ?? '1');
        return okResponse({
          ...listResponse(),
          page,
          total: 60,
          nextItems: [],
          items: [{ kind: 'transcript', transcript: { session: session(page === 2 ? 'search-2' : 'search-1') } }],
        });
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="search" query="needle" label="search results" />);
    expect(await screen.findByText('search-1')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'page 2' }));
    expect(await screen.findByText('search-2')).toBeInTheDocument();
    const searches = fetchMock.mock.calls
      .map((call) => new URL(String(call[0])))
      .filter((url) => url.pathname === '/api/v1/search');
    expect(searches.at(-1)?.searchParams.get('page')).toBe('2');
    expect(searches.at(-1)?.searchParams.get('perPage')).toBe('25');
  });

  it('says how many a search found, and in home’s words that it found none', async () => {
    let answer: LocalSessionListPayload = listResponse();
    fetchMock.mockImplementation(() => okResponse(answer));
    const { unmount } = renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="search" query="needle" label="search results" />);
    expect(await screen.findByText('1 session, 2 helper threads found')).toBeInTheDocument();
    unmount();
    answer = { ...answer, items: [], total: 0, ordinarySessionTotal: 0, helperThreadTotal: 0 };
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="search" query="needle" label="search results" />);
    expect(await screen.findByText('no sessions match “needle”.')).toBeInTheDocument();
    expect(screen.queryByText(/found/)).not.toBeInTheDocument();
  });

  const stateReads = () => fetchMock.mock.calls.filter((call) => String(call[0]).includes(PUBLICATIONS_PATH)).length;

  it('refetches the grouped read when the live session channel invalidates it', async () => {
    const view = renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" invalidationKey="a" />);
    await screen.findByText('agent-a1');
    view.rerender(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" invalidationKey="b" />);
    await waitFor(() =>
      expect(fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'))).toHaveLength(2),
    );
    // Each read of the list brings one read of the publish state, not more.
    await waitFor(() => expect(stateReads()).toBe(2));
  });

  it('starts an opened helper group from nothing when a live reload hands back the same scope', async () => {
    const memberReads = () => fetchMock.mock.calls.filter((call) => String(call[0]).includes('/members')).length;
    const view = renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" invalidationKey="a" />);
    await screen.findByText(OWNER.id);
    await userEvent.click(collapsedGroupToggle(GROUP_ID));
    await screen.findByText(MEMBER.id);
    expect(memberReads()).toBe(1);

    // The reload answers with the same group and the same scope, so only the
    // list read can tell the group's loaded members apart from the new list's.
    view.rerender(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" invalidationKey="b" />);
    await waitFor(() =>
      expect(fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'))).toHaveLength(2),
    );
    await waitFor(() => expect(screen.queryByText(MEMBER.id)).not.toBeInTheDocument());

    await userEvent.click(collapsedGroupToggle(GROUP_ID));
    await screen.findByText(MEMBER.id);
    expect(memberReads()).toBe(2);
  });

  it('scopes the grouped read to one project through the route filter', async () => {
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" projectHash={PROJECT_HASH} label="sessions" />);
    await screen.findByText('agent-a1');

    const listCalls = fetchMock.mock.calls.filter(
      (call) => new URL(String(call[0])).pathname === '/api/v1/sessions',
    );
    expect(listCalls).toHaveLength(1);
    const url = new URL(String(listCalls[0][0]));
    expect(url.searchParams.get('view')).toBe('grouped');
    expect(url.searchParams.get('project')).toBe(PROJECT_HASH);
  });

  it('refuses a cross-project grouped response instead of rendering it under the project heading', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') {
        return okResponse({
          ...listResponse(),
          items: [
            {
              kind: 'transcript',
              transcript: { session: { ...session('other'), projectHash: 'b'.repeat(64) } },
            },
          ],
        });
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" projectHash={PROJECT_HASH} label="sessions" />);

    expect(await screen.findByText(/carries other projects' sessions/i)).toBeInTheDocument();
    expect(screen.queryByText('other')).not.toBeInTheDocument();
  });

  it('reports a server that did not apply the project filter so the host can fall back', async () => {
    const onScopeUnavailable = vi.fn();
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') {
        return okResponse({
          ...listResponse(),
          items: [
            {
              kind: 'transcript',
              transcript: { session: { ...session('other'), projectHash: 'b'.repeat(64) } },
            },
          ],
        });
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(
      <GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS}
        variant="sessions"
        projectHash={PROJECT_HASH}
        label="sessions"
        onScopeUnavailable={onScopeUnavailable}
      />,
    );

    await waitFor(() => expect(onScopeUnavailable).toHaveBeenCalledTimes(1));
    expect(screen.queryByText('other')).not.toBeInTheDocument();
    expect(screen.queryByText(/carries other projects' sessions/i)).not.toBeInTheDocument();
    expect(screen.queryByText('sessions')).not.toBeInTheDocument();
  });

  it('refreshes the originating list when an expanded group scope expires, never a broader set', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(listResponse());
      if (url.pathname === '/api/v1/session-groups/hg_p1/members') {
        return Promise.resolve({ ok: false, status: 409, text: async () => JSON.stringify({ error: 'expired', code: 'group_scope_expired' }) } as Response);
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(collapsedGroupToggle(GROUP_ID));
    await waitFor(() => expect(screen.getByText(HelperThreadsLabels.Expired)).toBeInTheDocument());

    await userEvent.click(screen.getByRole('button', { name: /refresh list/ }));
    await waitFor(() =>
      expect(fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'))).toHaveLength(2),
    );
    const memberCalls = fetchMock.mock.calls.filter((call) => String(call[0]).includes('/members'));
    expect(memberCalls).toHaveLength(1);
    expect(String(memberCalls[0][0])).not.toContain('all');
  });
});
