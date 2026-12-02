/**
 * The one-time web claim prompt, mounted under the REAL API client: `fetch` is
 * the one dependency replaced, and every answer is the contract shape the
 * server sends. The prompt shows only while the server computes it as due —
 * a signed-in account with no recorded decision for this local owner plus
 * account scope — and a claim or a decline here is the same decision the CLI
 * sign-in prompt records.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StrictMode } from 'react';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import type { LocalOwnerClaimResult, LocalOwnerStatus } from '@peasant-labs/schema';
import { LocalClaimPrompt } from './LocalClaimPrompt';

const ACCOUNT = { villageUrl: 'https://village.example/team', userId: '11111111-1111-4111-8111-111111111111' };

function ownerStatus(prompt: LocalOwnerStatus['prompt'], unclaimedSessions = 2, unclaimedAnnotations = 1): LocalOwnerStatus {
  return {
    owner: { id: 'lo_fixture', createdAt: '2026-11-12T00:00:00Z' },
    claims: [],
    totalClaims: 0,
    prompt,
    ownership: {
      sessions: { total: unclaimedSessions, unclaimed: unclaimedSessions, mine: 0, others: 0 },
      annotations: { total: unclaimedAnnotations, unclaimed: unclaimedAnnotations, mine: 0, others: 0 },
    },
  };
}

function claimResult(status: LocalOwnerStatus): LocalOwnerClaimResult {
  return { status, claimed: 3, alreadyClaimed: 0, claimId: 'clm_fixture' };
}

type Route = (body: unknown) => { status: number; body: unknown };

let routes: Map<string, Route>;
let calls: { method: string; path: string; body: unknown }[];

function serve(method: string, path: string, route: Route) {
  routes.set(`${method} ${path}`, route);
}

/** Mounts the prompt inside StrictMode, as the app shell renders it. */
function mountPrompt() {
  render(<StrictMode><LocalClaimPrompt /></StrictMode>);
}

beforeEach(() => {
  routes = new Map();
  calls = [];
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input));
    const method = init?.method ?? 'GET';
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, path: url.pathname, body });
    const route = routes.get(`${method} ${url.pathname}`);
    const answer = route ? route(body) : { status: 404, body: { error: `no route ${method} ${url.pathname}` } };
    return {
      ok: answer.status >= 200 && answer.status < 300,
      status: answer.status,
      text: async () => JSON.stringify(answer.body),
    };
  }));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('LocalClaimPrompt', () => {
  it('shows the two controls while the prompt is due, with the unclaimed counts', async () => {
    serve('GET', '/api/v1/local-owner', () => ({ status: 200, body: ownerStatus({ state: 'due', account: ACCOUNT }) }));
    mountPrompt();

    const card = await screen.findByTestId('local-claim-prompt');
    expect(card).toHaveTextContent('claim your local sessions and annotations?');
    expect(card).toHaveTextContent('2 sessions');
    expect(card).toHaveTextContent('1 annotation');
    expect(screen.getByRole('button', { name: 'assign all of this to me' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'not now' })).toBeInTheDocument();
  });

  it('claims only the unclaimed artifacts and disappears once completed', async () => {
    const due = ownerStatus({ state: 'due', account: ACCOUNT });
    const completed = ownerStatus({ state: 'completed', account: ACCOUNT, decidedAt: '2026-11-12T01:00:00Z' });
    serve('GET', '/api/v1/local-owner', () => ({ status: 200, body: due }));
    serve('POST', '/api/v1/local-owner/claim', () => ({ status: 200, body: claimResult(completed) }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: 'assign all of this to me' }));
    await waitFor(() => expect(screen.queryByTestId('local-claim-prompt')).not.toBeInTheDocument());
    expect(calls.filter((call) => call.method === 'POST')).toEqual([
      { method: 'POST', path: '/api/v1/local-owner/claim', body: { all: false } },
    ]);
  });

  it('declines without claiming, and the prompt never renders again for the scope', async () => {
    const due = ownerStatus({ state: 'due', account: ACCOUNT });
    const declined = ownerStatus({ state: 'declined', account: ACCOUNT, decidedAt: '2026-11-12T01:00:00Z' });
    serve('GET', '/api/v1/local-owner', () => ({ status: 200, body: due }));
    serve('POST', '/api/v1/local-owner/decline', () => ({ status: 200, body: declined }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: 'not now' }));
    await waitFor(() => expect(screen.queryByTestId('local-claim-prompt')).not.toBeInTheDocument());
    expect(calls.filter((call) => call.method === 'POST')).toEqual([
      { method: 'POST', path: '/api/v1/local-owner/decline', body: {} },
    ]);
  });

  it('stays silent when signed out, when settled, and while the status is unreadable', async () => {
    for (const prompt of [
      { state: 'not_applicable' as const },
      { state: 'declined' as const, account: ACCOUNT, decidedAt: '2026-11-12T01:00:00Z' },
      { state: 'completed' as const, account: ACCOUNT, decidedAt: '2026-11-12T01:00:00Z' },
    ]) {
      serve('GET', '/api/v1/local-owner', () => ({ status: 200, body: ownerStatus(prompt) }));
      mountPrompt();
      await waitFor(() => expect(fetch).toHaveBeenCalled());
      expect(screen.queryByTestId('local-claim-prompt')).not.toBeInTheDocument();
      cleanup();
    }
    serve('GET', '/api/v1/local-owner', () => ({ status: 500, body: { error: 'the store is broken' } }));
    mountPrompt();
    await waitFor(() => expect(fetch).toHaveBeenCalled());
    expect(screen.queryByTestId('local-claim-prompt')).not.toBeInTheDocument();
  });

  it('states a refused decision instead of inventing one', async () => {
    const due = ownerStatus({ state: 'due', account: ACCOUNT });
    serve('GET', '/api/v1/local-owner', () => ({ status: 200, body: due }));
    serve('POST', '/api/v1/local-owner/claim', () => ({ status: 500, body: { error: 'the store refused the claim' } }));
    mountPrompt();

    fireEvent.click(await screen.findByRole('button', { name: 'assign all of this to me' }));
    const card = await screen.findByTestId('local-claim-prompt');
    expect(card).toHaveTextContent('the store refused the claim');
    // The prompt is still due: nothing was decided.
    expect(screen.getByRole('button', { name: 'assign all of this to me' })).toBeInTheDocument();
  });
});
