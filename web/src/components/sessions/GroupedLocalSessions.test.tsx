import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { LocalSessionListPayload } from '@/lib/api/grouped';
import { GroupedSessionsSection } from './GroupedSessionsSection';
import { ArtifactIdentityTestId } from '@/lib/identity/ArtifactIdentityLine';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { artifactIdentityCases } from '@/test/fixtures/localOwner';

const PROJECT_HASH = 'a'.repeat(64);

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
      if (url.pathname === '/api/v1/sessions') return okResponse(orderedPayload());
      return okResponse(membersResponse([], 1, 0));
    });
    vi.stubGlobal('fetch', fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('renders ordinary rows and keeps saved helpers collapsed with their counts', async () => {
    render(<GroupedSessionsSection variant="sessions" />);
    expect(await screen.findByText('agent-a1')).toBeInTheDocument();
    expect(screen.getByText('agent-a2')).toBeInTheDocument();
    expect(screen.getByText('agent-a3')).toBeInTheDocument();
    expect(screen.getByText('2 helper threads')).toBeInTheDocument();
    expect(screen.getByText('1 helper thread')).toBeInTheDocument();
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
    render(<GroupedSessionsSection variant="sessions" />);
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
      if (url.pathname === '/api/v1/sessions') return okResponse(contextPayload());
      return okResponse(membersResponse([], 1, 0));
    });
    render(<GroupedSessionsSection variant="sessions" />);
    expect(await screen.findByText('owner is unavailable')).toBeInTheDocument();
    expect(screen.queryByText('agent-a1')).not.toBeInTheDocument();
    expect(screen.getByText('2 helper threads')).toBeInTheDocument();
  });

  it('expands a group with exactly the issued scope and page, and links each member', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(orderedPayload());
      return okResponse(membersResponse(['agent-b1', 'agent-b2'], 1, 2));
    });
    render(<GroupedSessionsSection variant="sessions" />);
    await screen.findByText('agent-a1');
    await userEvent.click(screen.getByText('2 helper threads'));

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
      if (url.pathname === '/api/v1/sessions') return okResponse(orderedPayload());
      return okResponse(responses.shift());
    });
    render(<GroupedSessionsSection variant="sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(screen.getByText('2 helper threads'));
    await waitFor(() => expect(screen.getByText('agent-b1')).toBeInTheDocument());
    await userEvent.click(screen.getByText('1 helper thread'));
    await waitFor(() => expect(screen.getByText('agent-c1')).toBeInTheDocument());

    const p1Footer = document.querySelector('[data-group-id="hg_p1"] [data-helper-member-paging]') as HTMLElement;
    const p2Footer = document.querySelector('[data-group-id="hg_p2"] [data-helper-member-paging]') as HTMLElement;
    expect(p1Footer.textContent).toContain('page 1 of 2');
    expect(p2Footer.textContent).toContain('page 1 of 1');
    expect(within(p2Footer).getByRole('button', { name: 'next' })).toBeDisabled();

    await userEvent.click(within(p1Footer).getByRole('button', { name: 'next' }));

    await waitFor(() => expect(screen.getByText('agent-b3')).toBeInTheDocument());
    const memberCalls = fetchMock.mock.calls.map((call) => new URL(String(call[0]))).filter((url) => url.pathname.includes('/members'));
    expect(memberCalls[2].searchParams.get('scope')).toBe('scope-p1');
    expect(memberCalls[2].searchParams.get('page')).toBe('2');
    expect(memberCalls.filter((url) => url.searchParams.get('scope') === 'scope-p2')).toHaveLength(1);
  });

  it('selects exactly the chosen member and never the owner or a sibling', async () => {
    const onSelect = vi.fn();
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(orderedPayload());
      return okResponse(membersResponse(['agent-b1', 'agent-b2'], 1, 2));
    });
    render(
      <GroupedSessionsSection
        variant="sessions"
        selection={{ selectedIds: new Set<string>(), onSelect }}
      />,
    );
    await screen.findByText('agent-a1');

    await userEvent.click(screen.getByText('2 helper threads'));
    await waitFor(() => expect(screen.getByText('agent-b1')).toBeInTheDocument());

    await userEvent.click(screen.getByLabelText('select agent-b1 (agent-b1)'));

    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(onSelect).toHaveBeenCalledWith('agent-b1', true);
    expect(onSelect).not.toHaveBeenCalledWith('agent-a1', expect.anything());
    expect(onSelect).not.toHaveBeenCalledWith('agent-b2', expect.anything());
  });

  it('fails closed on an expired scope: hides members and refreshes the originating list only', async () => {
    let memberRequests = 0;
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(orderedPayload());
      memberRequests += 1;
      return errorResponse(409, { error: 'expired', code: 'group_scope_expired' });
    });
    render(<GroupedSessionsSection variant="sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(screen.getByText('2 helper threads'));

    await waitFor(() =>
      expect(screen.getByText(/the saved helper query expired/)).toBeInTheDocument(),
    );
    expect(screen.queryByText('agent-b1')).not.toBeInTheDocument();
    // The group stays open: the compact disclosure carries no show/hide hint, so read its state.
    expect(screen.getByText('2 helper threads').closest('button')).toHaveAttribute('aria-expanded', 'true');

    const refresh = screen.getByRole('button', { name: /refresh list/ });
    await userEvent.click(refresh);
    await waitFor(() =>
      expect(fetchMock.mock.calls.filter((call) => String(call[0]).includes('view=grouped'))).toHaveLength(2),
    );
    expect(memberRequests).toBe(1);
    const memberCall = fetchMock.mock.calls.map((call) => new URL(String(call[0]))).find((url) => url.pathname.includes('/members'))!;
    expect(memberCall.searchParams.get('scope')).toBe('scope-p1');
  });

  it('shows the explicit empty notice when a group has no surviving members', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(orderedPayload());
      return okResponse(membersResponse([], 1, 0));
    });
    render(<GroupedSessionsSection variant="sessions" />);
    await screen.findByText('agent-a1');

    await userEvent.click(screen.getByText('1 helper thread'));
    await waitFor(() =>
      expect(screen.getByText('no saved helpers match the current query and access.')).toBeInTheDocument(),
    );
  });
});
