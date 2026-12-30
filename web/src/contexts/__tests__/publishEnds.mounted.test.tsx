import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { SyncJobStep, SyncPushSessionStatus } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import HomePage from '@/app/page';
import { ALPHA_HASH } from '@/app/review/[[...segments]]/test-fixtures';
import { PushStep, PushStepLabels } from '@/components/share/PushStep';
import type { ShareFooterActions } from '@/components/share/footer-actions';
import { GroupedSessionsSection } from '@/components/sessions/GroupedSessionsSection';
import { PublishProvider } from '@/contexts/PublishContext';
import { JOBS_POLL_MS, PublishJobsProvider, usePublishJobs } from '@/contexts/PublishJobsContext';
import type { ShareSession } from '@/lib/share/types';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import { loadNamedCases } from '@/test/namedCases';

vi.mock('@/contexts/WebSocketContext', () => ({ useChannel: () => ({ connected: true, data: { sessions: [] }, error: null }) }));
vi.mock('next/navigation', () => ({ useRouter: () => ({ push: vi.fn() }) }));

const SHARE_PAGE = 'share page';
interface Case { name: string; from: string; sends: string[]; online: string[]; answer?: string[] | 'none'; cancel?: boolean }
const FIXTURE = 'src/contexts/__tests__/testdata/publish_ends.yaml';
const cases = loadNamedCases<Case>(FIXTURE);

const SESSIONS = ['sess-0', 'sess-1', 'sess-2'];
const START = '2026-06-01T10:00:00Z';
const LISTS = 'open the lists';
const CANCEL = 'cancel all';
const SCROLLED = 480;
/** The session with a thread under it, at home and in the older list. */
const OWNER = 'sess-2';
const THREAD = 'thread-1';
const GROUP = 'group-1';

/** The parts of the peasant server these pages read. */
class Server {
  online: readonly string[] = [];
  jobs: readonly string[] = [];
  homeReads = 0;
  /** The reads of the state of every listed session at once. */
  listReads = 0;
  answerPush = (_: Response) => {};

  private publication = (sessionId: string) => ({ sessionId, autoPublish: false, outsideSelection: false, ...(this.online.includes(sessionId) ? { state: 'published', publishedAt: START } : { state: 'unpublished' }) });

  private homeRow = (id: string) => ({
    sync: { id, harness: 'claude-code', projectName: 'orchard', projectHash: ALPHA_HASH, hostSlug: 'host', startTime: START, durationMs: 60000, totalTokens: 10, turnCount: 2, model: 'demo', syncStatus: 'new', previouslyPushed: false },
    publication: this.publication(id), title: id, preview: '', childCount: id === OWNER ? 1 : 0,
  });

  private olderRow = (id: string) => ({
    kind: 'transcript', helperGroups: id === OWNER ? [{ groupId: GROUP, purpose: 'helper_review', helperThreadCount: 1, memberScope: 'scope-1' }] : [],
    transcript: { title: id, session: { id, harness: 'claude-code', startTime: START, durationMins: 1, turnCount: 2, totalTokens: 10, toolCallCount: 0, projectHash: ALPHA_HASH } },
  });

  readonly fetch = async (input: RequestInfo | URL): Promise<Response> => {
    const { pathname, searchParams } = new URL(String(input), 'http://mounted.test');
    const page = { page: 1, perPage: 25, total: SESSIONS.length, nextItems: [], revision: '0' };
    switch (pathname) {
      case LocalRoute.PushSyncSessions.path(): return new Promise((resolve) => { this.answerPush = resolve; });
      case LocalRoute.ListSyncJobs.path(): return Response.json({ jobs: this.jobs.map((sessionId) => ({ sessionId, step: SyncJobStep.Uploading })) });
      case LocalRoute.ListVillageCollectives.path(): return Response.json({ collectives: [] });
      case LocalRoute.GetSyncAuth.path(): return Response.json({ authenticated: true, username: 'demo' });
      case LocalRoute.GetSessionSummariesByID.path(): return Response.json({ sessions: [] });
      case LocalRoute.ListPublications.path(): {
        const asked = searchParams.get('sessionIds')!.split(',');
        if (SESSIONS.every((id) => asked.includes(id))) this.listReads += 1;
        return Response.json({ publications: asked.map(this.publication) });
      }
      case LocalRoute.ListSyncSessionsGrouped.path():
        if (!searchParams.has('page')) return Response.json({ projects: [] });
        if (searchParams.has('parentSessionId')) return Response.json({ ...page, total: 1, items: [this.homeRow(THREAD)] });
        this.homeReads += 1;
        return Response.json({ ...page, items: SESSIONS.map(this.homeRow) });
      case LocalRoute.ListSessions.path():
        return Response.json({ ...page, ordinarySessionTotal: SESSIONS.length, helperThreadTotal: 1, items: SESSIONS.map(this.olderRow) });
      default:
        if (pathname.endsWith(`/${GROUP}/members`)) return Response.json({ ...page, total: 1, members: [this.olderRow(THREAD)] });
        if (pathname.startsWith(LocalRoute.ListSyncJobs.path())) return new Response(null, { status: 204 });
        throw new Error(`unexpected request ${pathname}`);
    }
  };
}

let server: Server;
beforeEach(() => {
  server = new Server();
  window.history.replaceState({}, '', '/');
  window.sessionStorage.clear();
  window.localStorage.clear();
  vi.stubGlobal('fetch', vi.fn(server.fetch));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function CancelAll() {
  const { jobs, cancel } = usePublishJobs();
  return <button type="button" disabled={jobs.length === 0} onClick={() => { for (const { id } of jobs) void cancel(id); }}>{CANCEL}</button>;
}

function App({ sends }: { sends: readonly string[] }) {
  const [listing, setListing] = useState(false);
  const [actions, setActions] = useState<ShareFooterActions | null>(null);
  const [sessions] = useState(() => sends.map((id): ShareSession => ({
    id, provider: 'claude-code', projectName: 'orchard', projectHash: ALPHA_HASH, hostSlug: 'host', startTime: START,
    durationMins: 1, totalTokens: 10, conversationTurns: 2, model: 'demo', shareStatus: 'new', preview: id,
  })));
  const [selected] = useState(() => new Set(sends));
  return (
    <PublishJobsProvider><PublishProvider>
      <button type="button" onClick={() => setListing(true)}>{LISTS}</button>
      <CancelAll />
      {listing
        ? <><section aria-label="home"><HomePage /></section><section aria-label="older list"><GroupedSessionsSection variant="sessions" label="older" columns={DEFAULT_LIST_COLUMNS} /></section></>
        : <><PushStep sessions={sessions} selectedIds={selected} onFooterActionsChange={setActions} />{actions && <button type="button" onClick={actions.primary.onClick}>{actions.primary.label}</button>}</>}
    </PublishProvider></PublishJobsProvider>
  );
}

const press = (name: string) => act(async () => { screen.getByRole('button', { name }).click(); });
/** The sessions a page shows as published. */
const published = (page: string) => SESSIONS.filter((id) => screen.getByRole('region', { name: page })
  .querySelector(`[data-session-id="${id}"]`)?.closest('tr')?.querySelector('.pub-state-published'));

describe('a publish that ends while session lists are open', () => {
  it.each(cases)('$name', async ({ from, sends, online, answer, cancel }) => {
    if (from !== SHARE_PAGE) server.jobs = sends;
    render(<App sends={sends} />);
    if (from === SHARE_PAGE) {
      await press(PushStepLabels.Publish);
      server.jobs = sends;
    }
    await press(LISTS);
    await waitFor(() => expect([server.homeReads, server.listReads]).toEqual([1, 1]));
    // Open the thread of each list, and remember the rows as they are drawn.
    const rows = () => [...document.querySelectorAll('[data-session-id], [data-session-group-child]')];
    await waitFor(() => expect(rows()).toHaveLength(2 * SESSIONS.length));
    for (const family of [`[data-session-group="${OWNER}"]`, `[data-helper-family="${GROUP}"]`]) {
      fireEvent.click(within(document.querySelector<HTMLElement>(family)!).getByRole('button', { expanded: false }));
    }
    await waitFor(() => expect(rows()).toHaveLength(2 * (SESSIONS.length + 1)));
    const drawn = rows();
    document.documentElement.scrollTop = SCROLLED;
    expect([published('home'), published('older list')]).toEqual([[], []]);

    const listed = screen.getByRole('button', { name: CANCEL });
    await waitFor(() => expect(listed).toBeEnabled(), { timeout: 3 * JOBS_POLL_MS });
    // An older list asks for the state of its opened thread too, once.
    const before = [server.homeReads, server.listReads];
    if (cancel) await press(CANCEL);
    server.online = online;
    server.jobs = [];
    if (from === SHARE_PAGE) await act(async () => {
      if (!Array.isArray(answer)) return server.answerPush(Response.json({ error: 'peasant online stopped answering' }, { status: 502 }));
      const errors = answer.filter((status) => status === SyncPushSessionStatus.Error).length;
      server.answerPush(Response.json({ new: sends.length - errors, updated: 0, skipped: 0, errors, sessions: sends.map((sessionId, index) => ({ sessionId, status: answer[index] })) }));
    });
    await waitFor(() => expect([published('home'), published('older list')]).toEqual([online, online]), { timeout: 3 * JOBS_POLL_MS });

    // The list of running publishes sees the end too, and that is no second one.
    await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 1.2 * JOBS_POLL_MS); }); });
    expect([server.homeReads, server.listReads]).toEqual(before.map((count) => count + 1));
    // The same rows are still there, the open threads among them, and the page did not scroll.
    expect(document.documentElement.scrollTop).toBe(SCROLLED);
    expect(rows().map((row) => drawn.indexOf(row))).toEqual([...drawn.keys()]);
  });
});
