/**
 * The local owner API client, under the real validated transport: only
 * `fetch` is replaced. The paths must be the schema contract's route members
 * (never string literals), every call must carry exactly the wire shape the
 * route declares — a bodyless decline, an `{all}` claim, an encoded `?before=`
 * cursor — and an answer that breaks the contract is an error, never a guess.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { HttpMethod, LocalRoute } from '@peasant-labs/schema/local-api';
import { LocalOwnerPromptState } from '@peasant-labs/schema';
import {
  claimLocalArtifacts,
  declineLocalOwnerPrompt,
  fetchLocalOwnerStatus,
  LOCAL_OWNER_CLAIM_PATH,
  LOCAL_OWNER_DECLINE_PATH,
  LOCAL_OWNER_STATUS_PATH,
} from './localOwner';
import { claimResultFor, dueLocalOwnerStatus, settledLocalOwnerStatus } from '@/test/fixtures/localOwner';

type Call = { method: string; path: string; body: unknown };

let calls: Call[];
let answer: { status: number; body: unknown };

beforeEach(() => {
  calls = [];
  answer = { status: 200, body: dueLocalOwnerStatus() };
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost');
    calls.push({
      method: init?.method ?? HttpMethod.Get,
      path: url.pathname + url.search,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    });
    return { ok: answer.status < 300, status: answer.status, json: async () => answer.body };
  }));
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('the local owner client paths', () => {
  it('come from the contract route members, not string literals', () => {
    expect(LOCAL_OWNER_STATUS_PATH).toBe(LocalRoute.GetLocalOwnerStatus.path());
    expect(LOCAL_OWNER_CLAIM_PATH).toBe(LocalRoute.ClaimLocalOwner.path());
    expect(LOCAL_OWNER_DECLINE_PATH).toBe(LocalRoute.DeclineLocalOwnerPrompt.path());
  });
});

describe('the status read', () => {
  it('reads the bare route, then pages with an encoded ?before cursor', async () => {
    await fetchLocalOwnerStatus();
    await fetchLocalOwnerStatus('clm_7abc/def');
    expect(calls).toEqual([
      { method: HttpMethod.Get, path: LOCAL_OWNER_STATUS_PATH, body: undefined },
      { method: HttpMethod.Get, path: `${LOCAL_OWNER_STATUS_PATH}?before=clm_7abc%2Fdef`, body: undefined },
    ]);
  });
});

describe('the claim call', () => {
  it('posts only-unclaimed by default and everything on the labelled control', async () => {
    answer = { status: 200, body: claimResultFor(settledLocalOwnerStatus(LocalOwnerPromptState.Completed)) };
    await claimLocalArtifacts(false);
    await claimLocalArtifacts(true);
    expect(calls).toEqual([
      { method: HttpMethod.Post, path: LOCAL_OWNER_CLAIM_PATH, body: { all: false } },
      { method: HttpMethod.Post, path: LOCAL_OWNER_CLAIM_PATH, body: { all: true } },
    ]);
  });
});

describe('the decline call', () => {
  it('posts bodyless: the route declares no body', async () => {
    answer = { status: 200, body: settledLocalOwnerStatus(LocalOwnerPromptState.Declined) };
    await declineLocalOwnerPrompt();
    expect(calls).toEqual([{ method: HttpMethod.Post, path: LOCAL_OWNER_DECLINE_PATH, body: undefined }]);
  });
});

describe('an answer that breaks the contract', () => {
  it('is an error, never a guess: a status answer missing its fields', async () => {
    answer = { status: 200, body: { owner: { id: 'lo_1' } } };
    await expect(fetchLocalOwnerStatus()).rejects.toThrow(/breaks the Local API contract/);
  });

  it('is an error, never a guess: a claim answer whose counts are wrong', async () => {
    answer = { status: 200, body: { claimed: 'three', alreadyClaimed: 0, claimId: 'clm_fixture' } };
    await expect(claimLocalArtifacts(false)).rejects.toThrow(/breaks the Local API contract/);
  });

  it('carries the refusal reason, without decoding a partial answer', async () => {
    answer = { status: 500, body: { error: 'the store refused the claim' } };
    await expect(claimLocalArtifacts(false)).rejects.toThrow(
      `${LOCAL_OWNER_CLAIM_PATH} was refused (HTTP 500): the store refused the claim`,
    );
  });
});
