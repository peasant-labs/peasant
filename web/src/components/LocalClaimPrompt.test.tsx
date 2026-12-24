/**
 * The one-time web claim prompt, mounted under the REAL API client: `fetch` is
 * the one dependency replaced, and every answer is the contract shape the
 * server sends. The prompt shows only while the server computes it as due —
 * a signed-in account with no recorded decision for this local owner plus
 * account scope — and a claim or a decline here is the same decision the CLI
 * sign-in prompt records.
 */
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StrictMode } from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { HttpMethod } from '@peasant-labs/schema/local-api';
import { LOCAL_CLAIM_DECLINE_LABEL, LOCAL_CLAIM_PRIMARY_LABEL, LOCAL_CLAIM_PROMPT_TESTID } from './LocalClaimPrompt';
import { LOCAL_OWNER_CLAIM_PATH, LOCAL_OWNER_DECLINE_PATH, LOCAL_OWNER_STATUS_PATH } from '@/lib/api/localOwner';
import { LOCAL_HEALTH_ROUTE } from '@/hooks/useLocalAppHealth';
import { PageNotices } from './PageNotices';
import { WebSocketProvider } from '@/contexts/WebSocketContext';
import { MockWebSocket } from '@/test/mockWebSocket';
import { parseStrictYAML, requireExactFields, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { claimResultFor, dueLocalOwnerStatus, notApplicableLocalOwnerStatus, settledLocalOwnerStatus } from '@/test/fixtures/localOwner';

interface CardCase { name: string; sessions: { total: number; unclaimed: number }; annotations: { total: number; unclaimed: number }; card: string }
const CARDS = 'src/components/testdata/local_claim_prompt.yaml';
const cards = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), CARDS), 'utf8'), 'claim card fixture'), 'claim card fixture') as unknown as { requiredNames: string[]; cases: CardCase[] };
requireExactRequiredFields(cards as unknown as Record<string, unknown>, ['requiredNames', 'cases'], 'claim card fixture');
requireUniqueNames(cards.cases as unknown as Record<string, unknown>[], 'claim card fixture.cases');
for (const entry of cards.cases) requireExactFields(entry as unknown as Record<string, unknown>, ['name', 'sessions', 'annotations', 'card'], `claim card fixture.${entry.name}`);

type Route = (body: unknown) => { status: number; body: unknown };

let routes: Map<string, Route>;
let calls: { method: string; path: string; body: unknown }[];
// Whether the local app's health route answers; a test that stops the app
// mid-session turns it off.
let healthUp: boolean;

function serve(method: string, path: string, route: Route) {
  routes.set(`${method} ${path}`, route);
}

/**
 * Mounts the prompt inside StrictMode, as the app shell renders it — through
 * PageNotices, which reads the app's health once for both notices, inside the
 * real connection provider, whose socket is answered so the prompt's offline
 * gate (the offline notice owns the stopped-app story) stands down.
 */
function mountPrompt() {
  render(
    <StrictMode>
      <WebSocketProvider>
        <PageNotices />
      </WebSocketProvider>
    </StrictMode>,
  );
  const socket = MockWebSocket.latest();
  act(() => socket.onopen?.(new Event('open')));
}

let originalWebSocket: typeof globalThis.WebSocket;

beforeEach(() => {
  routes = new Map();
  calls = [];
  healthUp = true;
  originalWebSocket = globalThis.WebSocket;
  // @ts-expect-error — a scripted stand-in for the browser WebSocket.
  globalThis.WebSocket = MockWebSocket;
  MockWebSocket.reset();
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input));
    const method = init?.method ?? HttpMethod.Get;
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, path: url.pathname, body });
    if (url.pathname === LOCAL_HEALTH_ROUTE) {
      if (!healthUp) throw new TypeError('the local app stopped');
      return { ok: true, status: 200, json: async () => ({ status: 'ok' }) };
    }
    const route = routes.get(`${method} ${url.pathname}`);
    const answer = route ? route(body) : { status: 404, body: { error: `no route ${method} ${url.pathname}` } };
    return {
      ok: answer.status >= 200 && answer.status < 300,
      status: answer.status,
      json: async () => answer.body,
    };
  }));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  globalThis.WebSocket = originalWebSocket;
});

describe('LocalClaimPrompt', () => {
  it('keeps every required card', () => {
    expect(new Set(cards.cases.map((entry) => entry.name))).toEqual(new Set(cards.requiredNames));
  });

  it.each(cards.cases)('says what claiming does: $name', async ({ sessions, annotations, card }) => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus(sessions, annotations) }));
    mountPrompt();
    const mounted = await screen.findByTestId(LOCAL_CLAIM_PROMPT_TESTID);
    expect(screen.getByText(card)).toBeInTheDocument();
    expect(mounted).not.toHaveTextContent(/record/);
  });

  it('shows the two controls while the prompt is due, with the unclaimed counts', async () => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus({ total: 2, unclaimed: 2 }, { total: 1, unclaimed: 1 }) }));
    mountPrompt();

    const card = await screen.findByTestId(LOCAL_CLAIM_PROMPT_TESTID);
    expect(card).toHaveTextContent('claim your local sessions and annotations?');
    expect(card).toHaveTextContent('2 sessions');
    expect(card).toHaveTextContent('1 annotation');
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL })).toBeInTheDocument();
  });

  it('claims only the unclaimed artifacts and disappears once completed', async () => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus() }));
    serve(HttpMethod.Post, LOCAL_OWNER_CLAIM_PATH, () => ({ status: 200, body: claimResultFor(settledLocalOwnerStatus('completed', { total: 3, unclaimed: 0 }, { total: 1, unclaimed: 0 })) }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL }));
    await waitFor(() => expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument());
    expect(calls.filter((call) => call.method === HttpMethod.Post)).toEqual([
      { method: HttpMethod.Post, path: LOCAL_OWNER_CLAIM_PATH, body: { all: false } },
    ]);
  });

  it('declines without claiming, and the prompt never renders again for the scope', async () => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus() }));
    serve(HttpMethod.Post, LOCAL_OWNER_DECLINE_PATH, () => ({ status: 200, body: settledLocalOwnerStatus('declined') }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL }));
    await waitFor(() => expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument());
    // The decline posts bodyless: the route declares no body.
    expect(calls.filter((call) => call.method === HttpMethod.Post)).toEqual([
      { method: HttpMethod.Post, path: LOCAL_OWNER_DECLINE_PATH, body: undefined },
    ]);
  });

  it('never renders, and never POSTs, once the CLI recorded the decision', async () => {
    // The decision file is shared with the CLI: a `peasant user claim` or a
    // CLI decline settles the scope, and the server reports the settled prompt
    // with its decidedAt. The browser card must stay down on such a status —
    // the prompt is offered once across all surfaces.
    for (const settled of [
      settledLocalOwnerStatus('completed'),
      settledLocalOwnerStatus('declined'),
    ]) {
      cleanup();
      serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: settled }));
      mountPrompt();
      await waitFor(() => expect(fetch).toHaveBeenCalled());
      expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument();
      expect(calls.filter((call) => call.method === HttpMethod.Post)).toEqual([]);
    }
  });

  it('stays silent when signed out, and while the status is unreadable', async () => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: notApplicableLocalOwnerStatus() }));
    mountPrompt();
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument();
    cleanup();

    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 500, body: { error: 'the store is broken' } }));
    mountPrompt();
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument();
  });

  it('reads the shared status again after a decision, so other readers see it', async () => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus() }));
    serve(HttpMethod.Post, LOCAL_OWNER_CLAIM_PATH, () => ({ status: 200, body: claimResultFor(settledLocalOwnerStatus('completed')) }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL }));
    await waitFor(() => expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument());
    const claimAt = calls.findIndex((call) => call.method === HttpMethod.Post);
    await waitFor(() => expect(calls.slice(claimAt + 1).filter((call) => call.method === HttpMethod.Get && call.path === LOCAL_OWNER_STATUS_PATH)).toHaveLength(1));
  });

  it('stands down when the local app stops mid-session, so it never stacks on the offline notice', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus() }));
      mountPrompt();
      expect(await screen.findByTestId(LOCAL_CLAIM_PROMPT_TESTID)).toBeInTheDocument();

      healthUp = false;
      await act(async () => MockWebSocket.latest().simulateClose());
      await waitFor(() => expect(screen.queryByTestId(LOCAL_CLAIM_PROMPT_TESTID)).not.toBeInTheDocument());
    } finally {
      vi.useRealTimers();
    }
  });

  it('states a refused decision instead of inventing one', async () => {
    serve(HttpMethod.Get, LOCAL_OWNER_STATUS_PATH, () => ({ status: 200, body: dueLocalOwnerStatus() }));
    serve(HttpMethod.Post, LOCAL_OWNER_CLAIM_PATH, () => ({ status: 500, body: { error: 'the store refused the claim' } }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL }));
    const card = await screen.findByTestId(LOCAL_CLAIM_PROMPT_TESTID);
    expect(card).toHaveTextContent('the store refused the claim');
    // The prompt is still due: nothing was decided.
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).toBeInTheDocument();
  });
});
