import { screen, waitFor, within } from '@testing-library/react';
import { renderList } from '@/test/renderList';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { LocalSessionListPayload } from '@/lib/api/grouped';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import { HelperThreadWord } from '@/lib/sessions/helperThreadWords';
import { HelperThreadsLabels } from './GroupedSessionRows';
import { GroupedSessionsSection } from './GroupedSessionsSection';
import { ArtifactIdentityTestId } from '@/lib/identity/ArtifactIdentityLine';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { artifactIdentityCases } from '@/test/fixtures/localOwner';

const PROJECT_HASH = 'a'.repeat(64);

/** The button that opens a session's helper threads, by how many there are. */
const helpers = (count: number) => screen.getByRole('button', { name: `${HelperThreadWord.Many} ${count}` });

function session(id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    harness: 'codex',
    startTime: '2026-01-01T00:00:00Z',
    durationMins: 1,
    turnCount: 2,
    totalTokens: 10,
    toolCallCount: 0,
    projectHash: PROJECT_HASH,
    ...overrides,
  };
}

function group(groupId: string, helperThreadCount: number, memberScope: string) {
  return { groupId, purpose: 'helper_review', helperThreadCount, memberScope };
}

/** P1 with two saved helpers, P2 with one, plus an ordinary session O1. */
function orderedPayload(): LocalSessionListPayload {
  return {
    page: 1,
    perPage: 25,
    total: 3,
    nextItems: [],
    revision: '0',
    ordinarySessionTotal: 3,
    helperThreadTotal: 3,
    items: [
      { kind: 'transcript', transcript: { session: session('agent-a1') }, helperGroups: [group('hg_p1', 2, 'scope-p1')] },
      { kind: 'transcript', transcript: { session: session('agent-a2') }, helperGroups: [group('hg_p2', 1, 'scope-p2')] },
      { kind: 'transcript', transcript: { session: session('agent-a3') }, helperGroups: [] },
    ],
  } as unknown as LocalSessionListPayload;
}

/** A helper-only search result: an explicit owner context container. */
function contextPayload(): LocalSessionListPayload {
  return {
    page: 1,
    perPage: 25,
    total: 1,
    nextItems: [],
    revision: '0',
    ordinarySessionTotal: 0,
    helperThreadTotal: 2,
    items: [
      {
        kind: 'context_container',
        context: { groupId: 'hg_p1', ownerStatus: 'known_unavailable' },
        helperGroups: [group('hg_p1', 2, 'scope-p1')],
      },
    ],
  } as unknown as LocalSessionListPayload;
}

function okResponse(payload: unknown) {
  return Promise.resolve({ ok: true, json: async () => payload } as Response);
}

function errorResponse(status: number, body: unknown) {
  return Promise.resolve({ ok: false, status, text: async () => JSON.stringify(body) } as Response);
}

function membersResponse(ids: string[], page: number, total: number, perPage = 25) {
  return {
    members: ids.map((id) => ({
      kind: 'transcript',
      transcript: { session: session(id) },
    })),
    nextItems: [],
    page,
    perPage,
    total,
    revision: '0',
  };
}

describe('grouped rows through the shared table', () => {
  let fetchMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      return okResponse(membersResponse([], 1, 0));
    });
    vi.stubGlobal('fetch', fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('renders ordinary rows and keeps saved helpers collapsed with their counts', async () => {
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    expect(await screen.findByText('agent-a1')).toBeInTheDocument();
    expect(screen.getByText('agent-a2')).toBeInTheDocument();
    expect(screen.getByText('agent-a3')).toBeInTheDocument();
    expect(helpers(2)).toBeInTheDocument();
    expect(helpers(1)).toBeInTheDocument();
    expect(fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'))).toHaveLength(1);
  });

  it('names the owner of a row unless it is this computer or none was projected', async () => {
    const byName = new Map(artifactIdentityCases.map((entry) => [entry.name, entry]));
    const payload = {
      page: 1,
      perPage: 25,
      total: 4,
      nextItems: [],
      revision: '0',
      ordinarySessionTotal: 4,
      helperThreadTotal: 0,
      items: [
        { kind: 'transcript', transcript: { session: session('agent-a1', { owner: byName.get('village-with-username')!.identity }) }, helperGroups: [] },
        { kind: 'transcript', transcript: { session: session('agent-a2', { owner: byName.get('local-without-username')!.identity }) }, helperGroups: [] },
        { kind: 'transcript', transcript: { session: session('agent-a3', { owner: byName.get('unknown-withheld')!.identity }) }, helperGroups: [] },
        { kind: 'transcript', transcript: { session: session('agent-a4') }, helperGroups: [] },
      ],
    } as unknown as LocalSessionListPayload;
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(payload);
      return okResponse(membersResponse([], 1, 0));
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    expect(await screen.findByText(byName.get('village-with-username')!.ownerText)).toBeInTheDocument();
    // This computer is the usual owner, so its rows say nothing.
    expect(screen.queryByText(byName.get('local-without-username')!.ownerText)).not.toBeInTheDocument();
    expect(screen.getByText(byName.get('unknown-withheld')!.ownerText)).toBeInTheDocument();
    expect(screen.getAllByTestId(ArtifactIdentityTestId.Owner.wire)).toHaveLength(2);
    expect(screen.getAllByTestId(ArtifactIdentityTestId.Owner.wire)[0]).toHaveAttribute('data-owner', byName.get('village-with-username')!.ownerText);
  });

  it('renders an owner context container without a fake ordinary title', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(contextPayload());
      return okResponse(membersResponse([], 1, 0));
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    expect(await screen.findByText('owner is unavailable')).toBeInTheDocument();
    expect(screen.queryByText('agent-a1')).not.toBeInTheDocument();
    expect(helpers(2)).toBeInTheDocument();
  });

  it('expands a group with exactly the issued scope and page, and links each member', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      return okResponse(membersResponse(['agent-b1', 'agent-b2'], 1, 2));
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');
    await userEvent.click(helpers(2));

    await waitFor(() => expect(screen.getByText('agent-b1')).toBeInTheDocument());
    const memberCalls = fetchMock.mock.calls.map((call) => new URL(String(call[0]))).filter((url) => url.pathname.includes('/members'));
    expect(memberCalls).toHaveLength(1);
    const call = memberCalls[0];
    expect(call.pathname).toBe('/api/v1/session-groups/hg_p1/members');
    expect(call.searchParams.get('scope')).toBe('scope-p1');
    expect(call.searchParams.get('page')).toBe('1');
    expect(call.searchParams.get('perPage')).toBe('25');
    expect([...call.searchParams.keys()].sort()).toEqual(['page', 'perPage', 'scope']);

    const memberLink = screen.getByRole('link', { name: /agent-b1/ });
    expect(memberLink).toHaveAttribute('href', `/projects/${PROJECT_HASH}/agent-b1`);
    expect(screen.getByText('agent-b2')).toBeInTheDocument();
  });

  it('keeps one independent paging state per expanded group', async () => {
    const responses = [
      membersResponse(['agent-b1', 'agent-b2'], 1, 26),
      membersResponse(['agent-c1'], 1, 1),
      membersResponse(['agent-b3'], 2, 26),
    ];
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      if (!url.pathname.endsWith('/members')) return okResponse({ publications: [] });
      return okResponse(responses.shift());
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(helpers(2));
    await waitFor(() => expect(screen.getByText('agent-b1')).toBeInTheDocument());
    await userEvent.click(helpers(1));
    await waitFor(() => expect(screen.getByText('agent-c1')).toBeInTheDocument());

    const p1Footer = document.querySelector('[data-helper-member-paging="hg_p1"]') as HTMLElement;
    expect(p1Footer.textContent).toContain('page 1 of 2');
    // The pages are the line right after the last thread, and the open group owns them.
    const lines = [...document.querySelectorAll('.libt-row')];
    const lastThread = screen.getByText('agent-b2').closest('.libt-row')!;
    expect(lines[lines.indexOf(lastThread) + 1]).toContainElement(p1Footer);
    expect(document.getElementById('helper-threads-hg_p1')!.getAttribute('aria-owns')!.split(' ').at(-1)).toBe(p1Footer.closest('.trow')!.id);
    // One page has nothing to turn.
    expect(document.querySelector('[data-helper-member-paging="hg_p2"]')).toBeNull();

    await userEvent.click(within(p1Footer).getByRole('button', { name: 'next' }));

    await waitFor(() => expect(screen.getByText('agent-b3')).toBeInTheDocument());
    expect(document.querySelector('[data-helper-member-paging="hg_p1"]')).toHaveTextContent('page 2 of 2');
    const memberCalls = fetchMock.mock.calls.map((call) => new URL(String(call[0]))).filter((url) => url.pathname.includes('/members'));
    expect(memberCalls[2].searchParams.get('scope')).toBe('scope-p1');
    expect(memberCalls[2].searchParams.get('page')).toBe('2');
    expect(memberCalls.filter((url) => url.searchParams.get('scope') === 'scope-p2')).toHaveLength(1);
  });

  it('turns the pages below the threads: the button keeps the focus, and a page that fails says so there and is tried again', async () => {
    const answers = [
      () => okResponse(membersResponse(['agent-b1'], 1, 60)),
      () => errorResponse(500, { error: 'the store is busy' }),
      () => okResponse(membersResponse(['agent-b2'], 2, 60)),
    ];
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      return url.pathname.endsWith('/members') ? answers.shift()!() : okResponse({ publications: [] });
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');
    await userEvent.click(helpers(2));
    await screen.findByText('agent-b1');

    const pages = () => document.querySelector('[data-helper-member-paging="hg_p1"]') as HTMLElement;
    const next = within(pages()).getByRole('button', { name: 'next' });
    await userEvent.click(next);
    expect(await within(pages()).findByRole('alert')).toBeInTheDocument();
    expect(screen.getByText('agent-b1')).toBeInTheDocument();
    expect(next).toHaveFocus();

    await userEvent.click(next);
    expect(await screen.findByText('agent-b2')).toBeInTheDocument();
    expect(pages()).toHaveTextContent('page 2 of 3');
    expect(within(pages()).queryByRole('alert')).not.toBeInTheDocument();
    expect(next).toHaveFocus();
  });

  it('fails closed on an expired scope: hides members and refreshes the originating list only', async () => {
    let memberRequests = 0;
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      if (!url.pathname.endsWith('/members')) return okResponse({ publications: [] });
      memberRequests += 1;
      return errorResponse(409, { error: 'expired', code: 'group_scope_expired' });
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(helpers(2));

    await waitFor(() =>
      expect(screen.getByText(HelperThreadsLabels.Expired)).toBeInTheDocument(),
    );
    expect(screen.queryByText('agent-b1')).not.toBeInTheDocument();
    expect(helpers(2)).toHaveAttribute('aria-expanded', 'true');

    const refresh = screen.getByRole('button', { name: HelperThreadsLabels.Refresh });
    await userEvent.click(refresh);
    // The button is gone with the notice, so the one that opened the group has the focus.
    expect(helpers(2)).toHaveFocus();
    await waitFor(() =>
      expect(fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'))).toHaveLength(2),
    );
    expect(memberRequests).toBe(1);
    const memberCall = fetchMock.mock.calls.map((call) => new URL(String(call[0]))).find((url) => url.pathname.includes('/members'))!;
    expect(memberCall.searchParams.get('scope')).toBe('scope-p1');
  });

  it('opens a group with the keyboard, keeps the focus there, and reads on into its threads', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      return okResponse(membersResponse(['agent-b1', 'agent-b2'], 1, 2));
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');
    const button = helpers(2);
    button.focus();
    await userEvent.keyboard('{Enter}');
    await screen.findByText('agent-b1');
    expect(button).toHaveFocus();
    const reached: (string | null | undefined)[] = [];
    for (let step = 0; step < 3; step += 1) {
      await userEvent.tab();
      reached.push(document.activeElement?.closest('tr')?.querySelector('[data-session-id]')?.getAttribute('data-session-id'));
    }
    expect(reached).toEqual(['agent-b1', 'agent-b2', 'agent-a2']);
  });

  it('reads a group again after a failure, without losing the focus', async () => {
    let answer = () => errorResponse(500, { error: 'the store is locked' });
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      return answer();
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');
    await userEvent.click(helpers(2));
    expect(await screen.findByRole('alert')).toHaveTextContent('the store is locked');
    answer = () => okResponse(membersResponse(['agent-b1', 'agent-b2'], 1, 2));
    await userEvent.click(screen.getByRole('button', { name: HelperThreadsLabels.Retry }));
    expect(await screen.findByText('agent-b1')).toBeInTheDocument();
    expect(helpers(2)).toHaveFocus();
  });

  it('shows the explicit empty notice when a group has no surviving members', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === LocalRoute.ListSessions.pattern) return okResponse(orderedPayload());
      return okResponse(membersResponse([], 1, 0));
    });
    renderList(<GroupedSessionsSection columns={DEFAULT_LIST_COLUMNS} variant="sessions" label="all sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(helpers(1));
    await waitFor(() =>
      expect(screen.getByText(HelperThreadsLabels.Empty)).toBeInTheDocument(),
    );
  });
});
