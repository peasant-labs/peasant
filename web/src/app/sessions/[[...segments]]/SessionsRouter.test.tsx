import { cleanup, screen, waitFor } from '@testing-library/react';
import { renderList } from '@/test/renderList';
import { DOCS } from '@/lib/docs';
import { SELECTION_ROUTE } from '@/lib/kickstart/entry';
import { IngestTeachLabels } from '@/components/IngestTeach';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { parseSessionsRoute, SessionsRouter } from './SessionsRouter';
import { ALPHA_HASH, BETA_HASH, makeSession } from '@/app/review/[[...segments]]/test-fixtures';
import type { SessionsPayload } from '@/types/messages';
import { HelperThreadWord } from '@/lib/sessions/helperThreadWords';
import { viewTrigger } from '@/test/homeMenus';

const PROJECT_HASH = ALPHA_HASH;

/** The button that opens the two helper threads of the session. */
const helpersButton = () => screen.findByRole('button', { name: `${HelperThreadWord.Many} 2` });

const replace = vi.fn();
let pathname = `/sessions/${PROJECT_HASH}`;
vi.mock('next/navigation', () => ({
  usePathname: () => pathname,
  useRouter: () => ({ replace, push: vi.fn() }),
}));

let channelData: SessionsPayload | undefined = {
  sessions: [makeSession({ id: 'agent-a1' })],
};
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({ data: channelData, connected: true, channelFault: null, errorCode: undefined }),
}));

function okResponse(payload: unknown) {
  return Promise.resolve({ ok: true, json: async () => payload } as Response);
}

function groupedPayload(over: Record<string, unknown> = {}) {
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
        transcript: { session: makeSession({ id: 'agent-a1' }) },
        helperGroups: [
          { groupId: 'hg_p1', purpose: 'helper_review', helperThreadCount: 2, memberScope: 'scope-p1' },
        ],
      },
    ],
    ...over,
  };
}

describe('parseSessionsRoute', () => {
  it('reads the project hash from the path and refuses absent or malformed identities', () => {
    expect(parseSessionsRoute(`/sessions/${PROJECT_HASH}`)).toBe(PROJECT_HASH);
    expect(parseSessionsRoute('/sessions')).toBeNull();
    expect(parseSessionsRoute('/sessions/')).toBeNull();
    expect(parseSessionsRoute('/sessions/%')).toBeNull();
    expect(parseSessionsRoute('/map/thing')).toBeNull();
  });
});

describe('SessionsRouter', () => {
  let fetchMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    replace.mockReset();
    pathname = `/sessions/${PROJECT_HASH}`;
    channelData = { sessions: [makeSession({ id: 'agent-a1' })] };
    fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') return okResponse(groupedPayload());
      if (url.pathname === '/api/v1/session-groups/hg_p1/members') {
        return okResponse({
          members: [
            { kind: 'transcript', transcript: { session: makeSession({ id: 'helper01' }) } },
          ],
          nextItems: [],
          page: 1,
          perPage: 25,
          total: 2,
          revision: '0',
        });
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    vi.stubGlobal('fetch', fetchMock);
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('mounts the project-scoped grouped list from the grouped REST route', async () => {
    renderList(<SessionsRouter />);

    expect(await screen.findByRole('heading', { name: 'alpha-project' })).toBeInTheDocument();
    expect(await screen.findByText('agent-a1')).toBeInTheDocument();
    expect(await helpersButton()).toBeInTheDocument();

    const listCalls = fetchMock.mock.calls.filter(
      (call) => new URL(String(call[0])).pathname === '/api/v1/sessions',
    );
    expect(listCalls).toHaveLength(1);
    const url = new URL(String(listCalls[0][0]));
    expect(url.searchParams.get('view')).toBe('grouped');
    expect(url.searchParams.get('project')).toBe(PROJECT_HASH);
    // The flat omitted-view route is untouched and never requested here.
    expect(url.searchParams.get('view')).not.toBeNull();
  });

  it('expands a saved helper from the project-scoped member route', async () => {
    renderList(<SessionsRouter />);
    await screen.findByText('agent-a1');

    await userEvent.click(await helpersButton());
    expect(await screen.findByText('helper01')).toBeInTheDocument();
    const memberCall = fetchMock.mock.calls.find((call) => String(call[0]).includes('/members'));
    expect(memberCall).toBeDefined();
    const memberUrl = new URL(String(memberCall?.[0]));
    expect(memberUrl.pathname).toBe('/api/v1/session-groups/hg_p1/members');
    expect(memberUrl.searchParams.get('scope')).toBe('scope-p1');
  });

  it('shows the ingest teaching state when the project has no grouped items', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') {
        return okResponse(
          groupedPayload({ items: [], total: 0, ordinarySessionTotal: 0, helperThreadTotal: 0 }),
        );
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<SessionsRouter />);

    expect(await screen.findByText('no sessions indexed for this project yet')).toBeInTheDocument();
    // The way on is the page where sessions are chosen. How indexing works lives in the docs.
    expect(screen.getByRole('link', { name: IngestTeachLabels.Index })).toHaveAttribute('href', SELECTION_ROUTE);
    expect(screen.getByRole('link', { name: /^how indexing works/ })).toHaveAttribute('href', DOCS.record);
    expect(screen.queryByText('peasant ingest')).not.toBeInTheDocument();
    // Nothing is listed, so there are no columns to choose.
    expect(viewTrigger()).not.toBeInTheDocument();
  });

  it('falls back to the flat project list when the server does not apply the grouped project filter', async () => {
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') {
        return okResponse(
          groupedPayload({
            items: [
              {
                kind: 'transcript',
                transcript: { session: makeSession({ id: 'agent-other', projectHash: BETA_HASH }) },
              },
            ],
          }),
        );
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<SessionsRouter />);

    // The cross-project grouped response is never rendered; the route falls
    // back to the flat project list from the sessions channel instead.
    expect(await screen.findByText('agent-a1')).toBeInTheDocument();
    expect(screen.queryByText(/ingested session transcripts/)).not.toBeInTheDocument();
    expect(screen.queryByText('agent-other')).not.toBeInTheDocument();
  });

  it('renders the stored grouped row title without the full sessions channel', async () => {
    const storedTitle = 'refactor the ingest pipeline';
    fetchMock.mockImplementation((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      if (url.pathname === '/api/v1/sessions') {
        return okResponse(
          groupedPayload({
            items: [
              {
                kind: 'transcript',
                transcript: { session: makeSession({ id: 'agent-titled' }), title: storedTitle },
                helperGroups: [],
              },
            ],
          }),
        );
      }
      return Promise.resolve({ ok: false, status: 404, text: async () => 'not found' } as Response);
    });
    renderList(<SessionsRouter />);

    expect(await screen.findByText(storedTitle)).toBeInTheDocument();
    expect(screen.queryByText('agent-titled')).not.toBeInTheDocument();
  });

  it('redirects Home for a malformed project identity without a sessions request', async () => {
    pathname = '/sessions/%';
    renderList(<SessionsRouter />);

    await waitFor(() => expect(replace).toHaveBeenCalledWith('/'));
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
