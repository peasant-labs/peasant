/**
 * The settings claim control, under the REAL API client: `fetch` is the one
 * dependency replaced, and every answer is the contract shape the server sends.
 * The claim control stays available after the prompt was declined or completed;
 * "not now" is offered only while the prompt is due.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StrictMode } from 'react';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import type { LocalOwnerStatus } from '@peasant-labs/schema';
import { LocalOwnershipRow } from './LocalOwnershipRow';

const ACCOUNT = { villageUrl: 'https://village.example/team', userId: '11111111-1111-4111-8111-111111111111' };

function ownerStatus(state: LocalOwnerStatus['prompt']['state'], sessions = { total: 3, unclaimed: 2 }, annotations = { total: 1, unclaimed: 1 }): LocalOwnerStatus {
  const prompt: LocalOwnerStatus['prompt'] = state === 'not_applicable'
    ? { state }
    : state === 'due'
      ? { state, account: ACCOUNT }
      : { state, account: ACCOUNT, decidedAt: '2026-11-12T01:00:00Z' };
  return {
    owner: { id: 'lo_fixture', createdAt: '2026-11-12T00:00:00Z' },
    claims: [],
    totalClaims: 0,
    prompt,
    ownership: {
      sessions: { ...sessions, mine: sessions.total - sessions.unclaimed, others: 0 },
      annotations: { ...annotations, mine: annotations.total - annotations.unclaimed, others: 0 },
    },
  };
}

type Route = (body: unknown) => { status: number; body: unknown };

let routes: Map<string, Route>;
let calls: { method: string; path: string; body: unknown }[];

function serve(method: string, path: string, route: Route) {
  routes.set(`${method} ${path}`, route);
}

function mountRow(onChanged: () => void | Promise<void> = () => {}) {
  render(<StrictMode><LocalOwnershipRow status={current} onChanged={onChanged} /></StrictMode>);
}

/** The status the parent page currently holds; a decision replaces it. */
let current: LocalOwnerStatus;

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

describe('LocalOwnershipRow', () => {
  it('reads the counts while the prompt is due and offers claim, claim everything, and not now', async () => {
    current = ownerStatus('due');
    mountRow();

    const row = await screen.findByText('local ownership').then((node) => node.closest('[data-local-ownership]')!);
    expect(row).toHaveTextContent('3 sessions');
    expect(row).toHaveTextContent('2 sessions and 1 annotation still name no owner');
    expect(screen.getByRole('button', { name: 'assign all of this to me' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'claim everything' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'not now' })).toBeInTheDocument();
  });

  it('claims the unclaimed artifacts and reports the completed prompt', async () => {
    current = ownerStatus('due');
    const done = ownerStatus('completed');
    serve('POST', '/api/v1/local-owner/claim', () => {
      current = done;
      return { status: 200, body: { status: done, claimed: 3, alreadyClaimed: 0, claimId: 'clm_fixture' } };
    });
    const onChanged = vi.fn();
    mountRow(onChanged);

    fireEvent.click(screen.getByRole('button', { name: 'assign all of this to me' }));
    await waitFor(() => expect(onChanged).toHaveBeenCalled());
    expect(calls).toEqual([{ method: 'POST', path: '/api/v1/local-owner/claim', body: { all: false } }]);
  });

  it('keeps the claim control after the prompt was declined or completed, and drops not now', async () => {
    for (const state of ['declined', 'completed'] as const) {
      cleanup();
      current = ownerStatus(state);
      mountRow();
      expect(screen.getByRole('button', { name: 'assign all of this to me' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'claim everything' })).toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'not now' })).not.toBeInTheDocument();
    }
  });

  it('claims everything only on the labelled control, never as the primary action', async () => {
    current = ownerStatus('due');
    const done = ownerStatus('completed', { total: 3, unclaimed: 0 }, { total: 1, unclaimed: 0 });
    serve('POST', '/api/v1/local-owner/claim', (body) => {
      expect((body as { all: boolean }).all).toBe(true);
      current = done;
      return { status: 200, body: { status: done, claimed: 2, alreadyClaimed: 2, claimId: 'clm_fixture' } };
    });
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: 'claim everything' }));
    await waitFor(() => expect(calls).toEqual([{ method: 'POST', path: '/api/v1/local-owner/claim', body: { all: true } }]));
  });

  it('declines without writing a claim entry', async () => {
    current = ownerStatus('due');
    const declined = ownerStatus('declined');
    serve('POST', '/api/v1/local-owner/decline', () => {
      current = declined;
      return { status: 200, body: declined };
    });
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: 'not now' }));
    await waitFor(() => expect(calls).toEqual([{ method: 'POST', path: '/api/v1/local-owner/decline', body: {} }]));
  });

  it('sends a signed-out reader to the sign-in row instead of the claim routes', () => {
    current = ownerStatus('not_applicable');
    mountRow();
    expect(screen.getByText('sign in to claim them for your peasant online account.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'assign all of this to me' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'not now' })).not.toBeInTheDocument();
  });

  it('states a refused claim instead of pretending it was recorded', async () => {
    current = ownerStatus('due');
    serve('POST', '/api/v1/local-owner/claim', () => ({ status: 500, body: { error: 'the store refused the claim' } }));
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: 'assign all of this to me' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('the store refused the claim');
  });
});
