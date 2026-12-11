import {
  LocalClaimSource,
  LocalOwnerPromptState,
  type LocalOwnerClaimResult,
  type LocalOwnerStatus,
} from '@peasant-labs/schema';

/**
 * Shared LocalOwnerStatus fixtures for the web claim controls' tests: the
 * contract shapes the server answers with, built from the schema's closed
 * sets. Every surface's tests render the same payloads, so a contract change
 * corrects all of them at once.
 */

/** The signed-in account scope the fixtures record. */
export const localOwnerFixtureAccount = {
  villageUrl: 'https://village.example/team',
  userId: '11111111-1111-4111-8111-111111111111',
} as const;

/** The owner row the status read creates on first use. */
export function localOwnerFixtureOwner(): LocalOwnerStatus['owner'] {
  return { id: 'lo_fixture', createdAt: '2026-11-12T00:00:00Z' };
}

/** The claim entry an explicit claim appends for the fixture account. */
export function localOwnerFixtureClaim(): LocalOwnerStatus['claims'][number] {
  return {
    id: 'clm_fixture',
    localOwnerId: 'lo_fixture',
    villageUrl: localOwnerFixtureAccount.villageUrl,
    userId: localOwnerFixtureAccount.userId,
    username: 'alice',
    source: LocalClaimSource.Manual,
    claimedAt: '2026-11-12T01:00:00Z',
  };
}

/** The signed-out answer: the prompt names no account and stays silent. */
export function notApplicableLocalOwnerStatus(): LocalOwnerStatus {
  const zero = { total: 0, unclaimed: 0, mine: 0, others: 0 };
  return {
    owner: localOwnerFixtureOwner(),
    claims: [],
    totalClaims: 0,
    prompt: { state: LocalOwnerPromptState.NotApplicable },
    ownership: { sessions: zero, annotations: zero },
  };
}

/** The due prompt, exactly as the server computes it for an undecided scope. */
export function dueLocalOwnerStatus(
  sessions: { total: number; unclaimed: number } = { total: 3, unclaimed: 2 },
  annotations: { total: number; unclaimed: number } = { total: 1, unclaimed: 1 },
): LocalOwnerStatus {
  return {
    owner: localOwnerFixtureOwner(),
    claims: [],
    totalClaims: 0,
    prompt: { state: LocalOwnerPromptState.Due, account: { ...localOwnerFixtureAccount } },
    ownership: {
      sessions: { ...sessions, mine: sessions.total - sessions.unclaimed, others: 0 },
      annotations: { ...annotations, mine: annotations.total - annotations.unclaimed, others: 0 },
    },
  };
}

/** A settled prompt (declined or completed), as a CLI-recorded decision reports
 * it: the same account scope, with its decidedAt. */
export function settledLocalOwnerStatus(
  state: typeof LocalOwnerPromptState.Declined | typeof LocalOwnerPromptState.Completed,
  sessions: { total: number; unclaimed: number } = { total: 3, unclaimed: 2 },
  annotations: { total: number; unclaimed: number } = { total: 1, unclaimed: 1 },
): LocalOwnerStatus {
  return {
    owner: localOwnerFixtureOwner(),
    claims: state === LocalOwnerPromptState.Completed ? [localOwnerFixtureClaim()] : [],
    totalClaims: state === LocalOwnerPromptState.Completed ? 1 : 0,
    prompt: { state, account: { ...localOwnerFixtureAccount }, decidedAt: '2026-11-12T01:00:00Z' },
    ownership: {
      sessions: { ...sessions, mine: sessions.total - sessions.unclaimed, others: 0 },
      annotations: { ...annotations, mine: annotations.total - annotations.unclaimed, others: 0 },
    },
  };
}

/** The claim answer an explicit claim returns over the settled status. */
export function claimResultFor(status: LocalOwnerStatus, claimed = 3): LocalOwnerClaimResult {
  return { status, claimed, alreadyClaimed: 0, claimId: 'clm_fixture' };
}
