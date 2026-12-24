/**
 * The settings claim control, under the REAL API client: `fetch` is the one
 * dependency replaced, and every answer is the contract shape the server sends.
 * The claim and decline controls stay available after the prompt was declined
 * or completed; while the prompt is due they are the prompt's own two actions.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StrictMode } from 'react';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { HttpMethod } from '@peasant-labs/schema/local-api';
import { type LocalOwnerStatus } from '@peasant-labs/schema';
import { LocalOwnershipRow, LOCAL_CLAIM_ALL_LABEL, LOCAL_OWNERSHIP_LABEL, LOCAL_OWNERSHIP_READ_FAILED_COPY, LOCAL_OWNERSHIP_RETRY_LABEL, LOCAL_OWNERSHIP_SIGN_IN_HINT, LOCAL_OWNERSHIP_STATE_COPY } from './LocalOwnershipRow';
import { LOCAL_CLAIM_DECLINE_LABEL, LOCAL_CLAIM_PRIMARY_LABEL } from '@/components/LocalClaimPrompt';
import { LOCAL_OWNER_CLAIM_PATH, LOCAL_OWNER_DECLINE_PATH } from '@/lib/api/localOwner';
import { dueLocalOwnerStatus, notApplicableLocalOwnerStatus, settledLocalOwnerStatus } from '@/test/fixtures/localOwner';
import type { LocalOwnerPromptState } from '@peasant-labs/schema';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { parseStrictYAML } from '@/test/strictYaml';

interface RowCounts { total: number; unclaimed: number; others: number }
interface RowCase { name: string; signedIn: boolean; sessions: RowCounts; annotations: RowCounts; text: string; hint?: boolean }
const ROWS = 'src/components/settings/testdata/local_ownership_row.yaml';
const rows = parseStrictYAML(readFileSync(resolve(process.cwd(), ROWS), 'utf8'), 'local ownership row fixture') as unknown as { requiredNames: string[]; cases: RowCase[] };

type Counts = { total: number; unclaimed: number };

/** A settled status with this row's counts. */
function settled(state: Exclude<LocalOwnerPromptState, typeof LocalOwnerPromptState.Due | typeof LocalOwnerPromptState.NotApplicable>, sessions: Counts = { total: 3, unclaimed: 2 }, annotations: Counts = { total: 1, unclaimed: 1 }): LocalOwnerStatus {
  return settledLocalOwnerStatus(state, sessions, annotations);
}

/** The due status with this row's counts. */
function due(sessions: Counts = { total: 3, unclaimed: 2 }, annotations: Counts = { total: 1, unclaimed: 1 }): LocalOwnerStatus {
  return dueLocalOwnerStatus(sessions, annotations);
}

type Route = (body: unknown) => { status: number; body: unknown };

let routes: Map<string, Route>;
let calls: { method: string; path: string; body: unknown }[];

function serve(method: string, path: string, route: Route) {
  routes.set(`${method} ${path}`, route);
}

function mountRow(onChanged: () => void | Promise<void> = () => {}, readError?: string | null, onRetry?: () => void) {
  render(<StrictMode><LocalOwnershipRow status={current} readError={readError} onRetry={onRetry} onChanged={onChanged} /></StrictMode>);
}

/** The status the parent page currently holds; a decision replaces it. */
let current: LocalOwnerStatus | null;

beforeEach(() => {
  routes = new Map();
  calls = [];
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input));
    const method = init?.method ?? HttpMethod.Get;
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, path: url.pathname, body });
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
});

describe('LocalOwnershipRow', () => {
  it('keeps every required case', () => {
    expect(new Set(rows.cases.map((entry) => entry.name))).toEqual(new Set(rows.requiredNames));
  });

  it.each(rows.cases)('says who owns what is here: $name', ({ signedIn, sessions, annotations, text, hint = false }) => {
    const mine = (counts: RowCounts) => ({ ...counts, mine: counts.total - counts.unclaimed - counts.others });
    current = { ...(signedIn ? due() : notApplicableLocalOwnerStatus()), ownership: { sessions: mine(sessions), annotations: mine(annotations) } };
    mountRow();
    expect(screen.getByText(text)).toBeInTheDocument();
    expect(screen.queryAllByText(LOCAL_OWNERSHIP_SIGN_IN_HINT)).toHaveLength(hint ? 1 : 0);
  });

  it('reads the counts while the prompt is due and offers claim, claim everything, and not now', async () => {
    current = due();
    mountRow();

    const row = await screen.findByText(LOCAL_OWNERSHIP_LABEL).then((node) => node.closest('[data-local-ownership]')!);
    expect(row).toHaveTextContent('3 sessions');
    expect(row).toHaveTextContent('2 sessions and 1 annotation have no owner yet');
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_ALL_LABEL })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL })).toBeInTheDocument();
  });

  it('claims the unclaimed artifacts and reports the completed prompt', async () => {
    current = due();
    const done = settled('completed');
    serve(HttpMethod.Post, LOCAL_OWNER_CLAIM_PATH, () => {
      current = done;
      return { status: 200, body: { status: done, claimed: 3, alreadyClaimed: 0, claimId: 'clm_fixture' } };
    });
    const onChanged = vi.fn();
    mountRow(onChanged);

    fireEvent.click(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL }));
    await waitFor(() => expect(onChanged).toHaveBeenCalled());
    expect(calls).toEqual([{ method: HttpMethod.Post, path: LOCAL_OWNER_CLAIM_PATH, body: { all: false } }]);
  });

  it('keeps the claim and decline controls after the prompt was declined or completed', async () => {
    for (const state of ['declined', 'completed'] as const) {
      cleanup();
      current = settled(state);
      mountRow();
      expect(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: LOCAL_CLAIM_ALL_LABEL })).toBeInTheDocument();
      // The decline control stays available in settings once the prompt has
      // settled: "not now" can be recorded again at any time.
      expect(screen.getByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL })).toBeInTheDocument();
    }
  });

  it('records not now from a settled row without writing a claim entry', async () => {
    current = settled('declined');
    const again = settled('declined');
    serve(HttpMethod.Post, LOCAL_OWNER_DECLINE_PATH, () => {
      current = again;
      return { status: 200, body: again };
    });
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL }));
    await waitFor(() => expect(calls).toEqual([{ method: HttpMethod.Post, path: LOCAL_OWNER_DECLINE_PATH, body: undefined }]));
  });

  it('claims everything only on the labelled control, never as the primary action', async () => {
    current = due();
    const done = settled('completed', { total: 3, unclaimed: 0 }, { total: 1, unclaimed: 0 });
    serve(HttpMethod.Post, LOCAL_OWNER_CLAIM_PATH, (body) => {
      expect((body as { all: boolean }).all).toBe(true);
      current = done;
      return { status: 200, body: { status: done, claimed: 2, alreadyClaimed: 2, claimId: 'clm_fixture' } };
    });
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: LOCAL_CLAIM_ALL_LABEL }));
    await waitFor(() => expect(calls).toEqual([{ method: HttpMethod.Post, path: LOCAL_OWNER_CLAIM_PATH, body: { all: true } }]));
  });

  it('declines without writing a claim entry', async () => {
    current = due();
    const declined = settled('declined');
    serve(HttpMethod.Post, LOCAL_OWNER_DECLINE_PATH, () => {
      current = declined;
      return { status: 200, body: declined };
    });
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL }));
    await waitFor(() => expect(calls).toEqual([{ method: HttpMethod.Post, path: LOCAL_OWNER_DECLINE_PATH, body: undefined }]));
  });

  it('sends a signed-out reader to the sign-in row instead of the claim routes', () => {
    current = { ...notApplicableLocalOwnerStatus(), ownership: due().ownership };
    mountRow();
    expect(screen.getByText(LOCAL_OWNERSHIP_SIGN_IN_HINT)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL })).not.toBeInTheDocument();
  });

  it('states a refused claim instead of pretending it was recorded', async () => {
    current = due();
    serve(HttpMethod.Post, LOCAL_OWNER_CLAIM_PATH, () => ({ status: 500, body: { error: 'the store refused the claim' } }));
    mountRow();

    fireEvent.click(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL }));
    expect(await screen.findByRole('alert')).toHaveTextContent('the store refused the claim');
  });

  it('shows the read error as an alert with a retry, and the retry re-reads', () => {
    // The parent page holds the read state: the row reports the refusal and
    // hands the retry to the same read the page drives.
    current = null;
    const onRetry = vi.fn();
    mountRow(() => {}, 'the local-owner status was refused (HTTP 500)', onRetry);

    expect(screen.getByRole('alert')).toHaveTextContent('the local-owner status was refused (HTTP 500)');
    expect(screen.getByText(LOCAL_OWNERSHIP_READ_FAILED_COPY)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: LOCAL_OWNERSHIP_RETRY_LABEL }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('says what a declined prompt means, with the controls still offered', () => {
    current = settled('declined');
    mountRow();

    expect(screen.getByText(LOCAL_OWNERSHIP_STATE_COPY.declined, { exact: false })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_ALL_LABEL })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: LOCAL_CLAIM_DECLINE_LABEL })).toBeInTheDocument();
  });
});
