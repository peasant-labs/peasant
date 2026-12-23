import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, render, screen, within } from '@testing-library/react';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { JOBS_POLL_MS, PublishJobsProvider } from '@/contexts/PublishJobsContext';
import { PublishProvider, usePublishState } from '@/contexts/PublishContext';
import { PublishJobsDock } from '@/components/share/PublishJobsDock';

const SESSION = 'sess-1';
const TITLE = 'Fix the ledger rounding';

/** The parts of the peasant server the list reads. A test moves it; the page only asks. */
class Server {
  jobs: object[] = [];
  published = false;
  down = false;
  stops: string[] = [];
  onStop: () => Response | Promise<Response> = () => { this.jobs = []; return new Response(null, { status: 204 }); };
  answerPush: () => void = () => {};
  reads = 0;

  readonly fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const { pathname } = new URL(String(input), 'http://jobs.test');
    if (this.down) throw new TypeError('connection refused');
    switch (pathname) {
      case LocalRoute.ListSyncJobs.path(): this.reads += 1; return Response.json({ jobs: this.jobs });
      case LocalRoute.CancelSyncJob.path({ sessionId: SESSION }):
        expect(init?.method).toBe('DELETE');
        this.stops.push(SESSION);
        return this.onStop();
      case LocalRoute.GetSessionSummariesByID.path(): return Response.json({ sessions: [{ id: SESSION, harness: 'claude-code', startTime: '2026-02-24T09:00:00Z', durationMins: 1, totalTokens: 1, turnCount: 1, toolCallCount: 0, preview: TITLE, projectHash: 'a'.repeat(64) }] });
      case LocalRoute.ListPublications.path(): return Response.json({ publications: [{ sessionId: SESSION, autoPublish: false, outsideSelection: false, ...(this.published ? { state: 'published', publishedAt: '2026-02-24T10:00:00Z', transcriptId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001', transcriptUrl: 'https://online.example.test/t1' } : { state: 'unpublished' }) }] });
      case LocalRoute.PushSyncSessions.path(): return new Promise((resolve) => {
        this.answerPush = () => resolve(Response.json({ new: 1, updated: 0, skipped: 0, errors: 0, sessions: [{ sessionId: SESSION, status: 'new' }] }));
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

function PublishOne() {
  const { publish } = usePublishState();
  return <button type="button" onClick={() => void publish(SESSION, { sessionIds: [SESSION], redactionLevel: 'standard' }, 0)}>send</button>;
}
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

  it('leaves a privacy check to the page that shows it', async () => {
    server.jobs = [{ sessionId: SESSION, step: 'checking' }];
    open();
    await tick(0);
    expect(dock()).toBeNull();
  });
});
