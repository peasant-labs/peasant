import {
  LocalArtifactIdentityKind,
  LocalClaimSource,
  LocalOwnerPromptState,
  type LocalArtifactIdentity,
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

/** One projected artifact identity case: the wire value and the owner line it renders. */
export interface ArtifactIdentityCase {
  name: string;
  identity: LocalArtifactIdentity;
  ownerText: string;
}

/**
 * Every artifact identity kind, with and without a username to name: the
 * local holder, a village account, a foreign account, and a projected but
 * withheld identity. Usernames keep their case.
 */
export const artifactIdentityCases: readonly ArtifactIdentityCase[] = [
  {
    name: 'local-without-username',
    identity: { kind: LocalArtifactIdentityKind.Local, localOwnerId: 'lo_fixture' },
    ownerText: 'owner this computer',
  },
  {
    name: 'village-with-username',
    identity: {
      kind: LocalArtifactIdentityKind.Village,
      villageUrl: localOwnerFixtureAccount.villageUrl,
      userId: localOwnerFixtureAccount.userId,
      username: 'AliceExample',
    },
    ownerText: 'owner @AliceExample',
  },
  {
    name: 'village-without-username',
    identity: {
      kind: LocalArtifactIdentityKind.Village,
      villageUrl: localOwnerFixtureAccount.villageUrl,
      userId: localOwnerFixtureAccount.userId,
    },
    ownerText: 'owner village.example',
  },
  {
    name: 'village-without-username-or-host',
    identity: {
      kind: LocalArtifactIdentityKind.Village,
      userId: localOwnerFixtureAccount.userId,
    },
    ownerText: 'owner withheld',
  },
  {
    name: 'foreign-with-username',
    identity: {
      kind: LocalArtifactIdentityKind.Foreign,
      villageUrl: 'https://foreign.example/team',
      userId: '22222222-2222-4222-8222-222222222222',
      username: 'BobExample',
    },
    ownerText: 'owner @BobExample',
  },
  {
    name: 'foreign-without-username',
    identity: {
      kind: LocalArtifactIdentityKind.Foreign,
      villageUrl: 'https://foreign.example/team',
      userId: '22222222-2222-4222-8222-222222222222',
    },
    ownerText: 'owner foreign.example',
  },
  {
    name: 'unknown-withheld',
    identity: { kind: LocalArtifactIdentityKind.Unknown },
    ownerText: 'owner withheld',
  },
];

/** The claim answer an explicit claim returns over the settled status. */
export function claimResultFor(status: LocalOwnerStatus, claimed = 3): LocalOwnerClaimResult {
  return { status, claimed, alreadyClaimed: 0, claimId: 'clm_fixture' };
}

/** The owners a session list names: every kind but this computer's own. */
export const listedOwnerCases = artifactIdentityCases.filter((entry) => entry.identity.kind !== LocalArtifactIdentityKind.Local);
/** The owner a session list leaves out. */
export const unlistedOwnerCases = artifactIdentityCases.filter((entry) => entry.identity.kind === LocalArtifactIdentityKind.Local);
