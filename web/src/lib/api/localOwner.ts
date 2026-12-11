import {
  zLocalOwnerClaimResult,
  zLocalOwnerStatus,
  type LocalOwnerClaimResult,
  type LocalOwnerStatus,
} from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { decodeLocalAnswer, localRefusal, readLocalAnswer, type LocalContract } from './validated-local';

/**
 * The local owner and claim calls the web claim controls make: read the owner
 * status, claim the local artifacts for the signed-in account, and decline the
 * one-time prompt. Every answer is checked against the Local API contract
 * before the page uses it; an answer that breaks it is an error, never a guess.
 * The paths come from the schema contract's route members, so a renamed route
 * fails here at compile time instead of 404ing at runtime.
 */

/** GET /api/v1/local-owner: the owner, the claim log, the prompt, the counts. */
export const LOCAL_OWNER_STATUS_PATH = LocalRoute.GetLocalOwnerStatus.path();
/** POST /api/v1/local-owner/claim: claim for the signed-in account. */
export const LOCAL_OWNER_CLAIM_PATH = LocalRoute.ClaimLocalOwner.path();
/** POST /api/v1/local-owner/decline: record "not now" for this account scope. */
export const LOCAL_OWNER_DECLINE_PATH = LocalRoute.DeclineLocalOwnerPrompt.path();

/** One validated call on the shared Local API transport: refuse, or decode. */
async function localOwnerCall<T>(path: string, contract: LocalContract<T>, init?: RequestInit): Promise<T> {
  const answer = await readLocalAnswer(path, init);
  if (!answer.ok) throw localRefusal(path, answer);
  return decodeLocalAnswer(path, answer, contract);
}

/** The owner, the claim log, the prompt, and the ownership counts. */
export function fetchLocalOwnerStatus(before?: string): Promise<LocalOwnerStatus> {
  const path = before ? `${LOCAL_OWNER_STATUS_PATH}?before=${encodeURIComponent(before)}` : LOCAL_OWNER_STATUS_PATH;
  return localOwnerCall(path, zLocalOwnerStatus);
}

/** Claim for the signed-in account: only-unclaimed by default, or everything. */
export function claimLocalArtifacts(all: boolean): Promise<LocalOwnerClaimResult> {
  return localOwnerCall(LOCAL_OWNER_CLAIM_PATH, zLocalOwnerClaimResult, {
    method: 'POST',
    body: JSON.stringify({ all } satisfies { all: boolean }),
  });
}

/** Record "not now" for this account scope. The route declares no body. */
export function declineLocalOwnerPrompt(): Promise<LocalOwnerStatus> {
  return localOwnerCall(LOCAL_OWNER_DECLINE_PATH, zLocalOwnerStatus, { method: 'POST' });
}
