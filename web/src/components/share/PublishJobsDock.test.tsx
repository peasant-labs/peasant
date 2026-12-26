import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, render, screen, within } from '@testing-library/react';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { CANCELS_CHANNEL, JOBS_POLL_MS, PublishJobsProvider, usePublishJobs, type CancelNotice } from '@/contexts/PublishJobsContext';
import { MAX_OPEN_PUBLISHES, PublishProvider, usePublishState } from '@/contexts/PublishContext';
import { PublishJobsDock } from '@/components/share/PublishJobsDock';
import { buildGroupedSyncResponse } from '@/app/share/testdata/grouped-sync';
import { loadNamedCases } from '@/test/namedCases';

const SESSION = 'sess-1';
const TITLE = 'Fix the ledger rounding';
const SUMMARY = { id: SESSION, harness: 'claude-code', startTime: '2026-02-24T09:00:00Z', durationMins: 1, totalTokens: 1, turnCount: 1, toolCallCount: 0 };
const PROJECT = 'a'.repeat(64);

interface NameCase { name: string; preview: string; titles: Record<string, string> | null; shown: string }
const nameCases = loadNamedCases<NameCase>('src/components/share/testdata/publish_job_names.yaml');

/** The parts of the peasant server the list reads. A test moves it; the page only asks. */
class Server {
  jobs: object[] = [];
  preview = TITLE;
  /** The stored titles the project's list carries, or null when it cannot be read. */
  titles: Record<string, string> | null = {};
  published = false;
  down = false;
  stops: string[] = [];
  onStop: () => Response | Promise<Response> = () => { this.jobs = []; return new Response(null, { status: 204 }); };
  answerPush: () => void = () => {};
  /** How the push ended for the session. */
  status = 'new';
  reads = 0;

  readonly fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const { pathname, searchParams } = new URL(String(input), 'http://jobs.test');
    if (this.down) throw new TypeError('connection refused');
    switch (pathname) {
      case LocalRoute.ListSyncJobs.path(): this.reads += 1; return Response.json({ jobs: this.jobs });
      case LocalRoute.CancelSyncJob.path({ sessionId: SESSION }):
        expect(init?.method).toBe('DELETE');
        this.stops.push(SESSION);
        return this.onStop();
      case LocalRoute.GetSessionSummariesByID.path(): return Response.json({ sessions: [{ ...SUMMARY, preview: this.preview, projectHash: PROJECT }] });
      case LocalRoute.ListSessions.path():
        expect(searchParams.get('project')).toBe(PROJECT);
        return this.titles === null
          ? Response.json({ error: 'the store is locked by another process' }, { status: 500 })
          : Response.json(buildGroupedSyncResponse([{ ...SUMMARY, projectHash: PROJECT, title: this.titles[SESSION] }]));
      case LocalRoute.ListPublications.path(): return Response.json({ publications: [{ sessionId: SESSION, autoPublish: false, outsideSelection: false, ...(this.published ? { state: 'published', publishedAt: '2026-02-24T10:00:00Z', transcriptId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001', transcriptUrl: 'https://online.example.test/t1' } : { state: 'unpublished' }) }] });
      case LocalRoute.PushSyncSessions.path(): return new Promise((resolve) => {
        this.answerPush = () => resolve(Response.json({ new: 0, updated: 0, skipped: 0, errors: 0, sessions: [{ sessionId: SESSION, status: this.status }] }));
      });
      default: throw new Error(`unexpected request ${pathname}`);
    }
  };
}

let server: Server;
beforeEach(() => {
  vi.useFakeTimers();
  server = new Server();
  vi.stubGlobal('fetch', server.fetch);
});
afterEach(() => { cleanup(); vi.useRealTimers(); vi.unstubAllGlobals(); });

let publishState: ReturnType<typeof usePublishState>;
let publishJobs: ReturnType<typeof usePublishJobs>;
function PublishOne() {
  publishState = usePublishState();
  publishJobs = usePublishJobs();
  return <button type="button" onClick={() => void send(SESSION)}>send</button>;
}
const send = (id: string, afterPublish?: () => Promise<void>) => publishState.publish(id, { sessionIds: [id], redactionLevel: 'standard' }, 0, afterPublish);
const open = () => render(<PublishJobsProvider><PublishProvider><PublishOne /><PublishJobsDock /></PublishProvider></PublishJobsProvider>);
const tick = (ms = JOBS_POLL_MS) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const press = (button: HTMLElement) => act(async () => { button.click(); await vi.advanceTimersByTimeAsync(0); });
const dock = () => document.querySelector<HTMLElement>('.publish-jobs-dock');
const toggle = () => within(dock()!).getByRole('button', { expanded: false });
const row = () => within(dock()!).getByRole('listitem');

describe('the list of running publishes', () => {
  it('finds a publish that was running before the page loaded, and follows it to its end', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'uploading', bytes: { done: 1048576, total: 4194304 } }];
    open();
    await tick(0);
    await press(toggle());
    expect(row()).toHaveTextContent(TITLE);
    expect(row()).toHaveTextContent('uploading, 1 of 4 MiB');
    expect(within(row()).getByRole('link')).toHaveAttribute('href', expect.stringContaining(SESSION));
    server.jobs = [{ sessionId: SESSION, step: 'confirming' }];
    await tick();
    expect(row()).toHaveTextContent('sent, waiting for peasant online');
    server.jobs = [];
    server.published = true;
    await tick();
    expect(row()).toHaveTextContent('published');
    // Nothing runs, so nothing more is asked.
    const reads = server.reads;
    await tick(10 * JOBS_POLL_MS);
    expect(server.reads).toBe(reads);
    await press(within(row()).getAllByRole('button').at(-1)!);
    expect(dock()).toBeNull();
  });

  for (const { name, preview, titles, shown } of nameCases) {
    it(`calls the session by its name: ${name}`, async () => {
      server.preview = preview;
      server.titles = titles;
      server.jobs = [{ sessionId: SESSION, step: 'uploading' }];
      open();
      await tick(0);
      await press(toggle());
      expect(within(row()).getByRole('link')).toHaveTextContent(new RegExp(`^${shown}$`));
    });
  }

  it('lists a publish this page starts, and asks for nothing before that', async () => {
    open();
    await tick(10 * JOBS_POLL_MS);
    expect(server.reads).toBe(1);
    expect(dock()).toBeNull();
    await press(screen.getByRole('button'));
    server.jobs = [{ sessionId: SESSION, step: 'preparing' }];
    await tick();
    expect(dock()).toHaveTextContent('publishing 1 session');
    server.jobs = [];
    server.published = true;
    server.answerPush();
    await tick();
    expect(dock()).toHaveTextContent('published');
  });

  it('cancels, and then says that nothing is online', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'preparing' }];
    open();
    await tick(0);
    await press(toggle());
    await press(within(row()).getByRole('button'));
    await tick(0);
    expect(server.stops).toEqual([SESSION]);
    expect(row()).toHaveTextContent('cancelled. it is not online.');
  });

  it('does not say cancelled when the transcript was online first', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'confirming' }];
    server.onStop = () => { server.jobs = []; server.published = true; return Response.json({ error: 'nothing is running', code: 'sync_job_not_found' }, { status: 404 }); };
    open();
    await tick(0);
    await press(toggle());
    await press(within(row()).getByRole('button'));
    await tick(0);
    expect(row()).toHaveTextContent('it was online before the cancel.');
  });

  it('says so when the cancel was refused, and keeps following the publish', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'preparing' }];
    server.onStop = () => Response.json({ error: 'the store is locked' }, { status: 500 });
    open();
    await tick(0);
    await press(toggle());
    await press(within(row()).getByRole('button'));
    expect(row()).toHaveTextContent(/it was not cancelled\..*the store is locked/);
    expect(within(row()).getByRole('button')).toBeEnabled();
  });

  it('does not call a publish ended when peasant does not answer', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'uploading' }];
    open();
    await tick(0);
    server.down = true;
    await tick();
    expect(dock()).toHaveTextContent('publishing 1 session');
    server.down = false;
    server.jobs = [];
    server.published = true;
    await tick(10_000);
    expect(dock()).toHaveTextContent('published');
  });

  it('waits for the answer of its own push, and says what it said', async () => {
    server.published = true;
    server.status = 'skipped';
    open();
    await tick(0);
    server.jobs = [{ sessionId: SESSION, step: 'preparing' }];
    await press(screen.getByRole('button'));
    await tick();
    server.jobs = [];
    await tick();
    expect(dock()).toHaveTextContent('publishing 1 session');
    server.answerPush();
    await tick();
    await press(toggle());
    expect(row()).toHaveTextContent('already up to date');
  });

  it('says that a publish it could not find was not cancelled', async () => {
    server.onStop = () => Response.json({ error: 'nothing is running', code: 'sync_job_not_found' }, { status: 404 });
    open();
    await tick(0);
    await press(screen.getByRole('button'));
    const refused = publishJobs.cancel(SESSION);
    await tick(10 * JOBS_POLL_MS);
    expect(await refused).toMatch(/does not list this publish yet/);
    expect(publishJobs.wasCancelled(SESSION)).toBe(false);
  });

  it('keeps nothing of a cancel for the next publish of the session', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'preparing' }];
    open();
    await tick(0);
    await act(async () => { await publishJobs.cancel(SESSION); await vi.advanceTimersByTimeAsync(0); });
    expect(publishJobs.wasCancelled(SESSION)).toBe(true);
    // Another page publishes it.
    server.jobs = [{ sessionId: SESSION, step: 'preparing' }];
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')); await vi.advanceTimersByTimeAsync(0); });
    expect(publishJobs.wasCancelled(SESSION)).toBe(false);
  });

  it('does not go on after another page cancelled its publish', async () => {
    open();
    await tick(0);
    const goOn = vi.fn(async () => {});
    let sent!: Promise<unknown>;
    await act(async () => { sent = send(SESSION, goOn); });
    const other = new BroadcastChannel(CANCELS_CHANNEL);
    const notice: CancelNotice = { sessionId: SESSION, cancelled: true };
    other.postMessage(notice);
    vi.useRealTimers();
    await vi.waitFor(() => expect(publishJobs.wasCancelled(SESSION)).toBe(true));
    // One it does not follow leaves no mark for a later publish.
    other.postMessage({ sessionId: 'sess-2', cancelled: true } satisfies CancelNotice);
    other.postMessage({ sessionId: SESSION, cancelled: false } satisfies CancelNotice);
    await vi.waitFor(() => expect(publishJobs.wasCancelled(SESSION)).toBe(false));
    expect(publishJobs.wasCancelled('sess-2')).toBe(false);
    other.postMessage(notice);
    await vi.waitFor(() => expect(publishJobs.wasCancelled(SESSION)).toBe(true));
    other.close();
    await act(async () => { server.answerPush(); await sent; });
    expect(goOn).not.toHaveBeenCalled();
  });

  it('keeps connections free for the pages', async () => {
    open();
    await tick(0);
    await act(async () => { for (let i = 0; i < MAX_OPEN_PUBLISHES; i += 1) void send(`sess-open-${i}`); });
    await expect(send(SESSION)).rejects.toThrow('4 are already publishing. try again when one is done');
  });

  it('leaves a privacy check to the page that shows it', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'checking' }];
    open();
    await tick(0);
    expect(dock()).toBeNull();
  });
});
