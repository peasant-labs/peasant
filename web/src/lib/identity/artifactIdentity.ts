import { closed } from '@peasant-labs/fairtrade/closed-value';
import {
  LocalArtifactIdentityKind,
  type LocalArtifactIdentity,
} from '@peasant-labs/schema';

/** The role an artifact identity is named for. */
export const ArtifactIdentityRole = Object.freeze({
  Owner: closed('owner', 'owner'),
  Author: closed('author', 'author'),
} as const);
export type ArtifactIdentityRole = (typeof ArtifactIdentityRole)[keyof typeof ArtifactIdentityRole];

/** The bare host of a village url, or null when the value names no host. */
function villageHost(villageUrl: string | undefined): string | null {
  if (!villageUrl) return null;
  try {
    const host = new URL(villageUrl).host;
    return host || null;
  } catch {
    return null;
  }
}

/**
 * The display line for one projected artifact identity, named by role.
 *
 * An absent identity renders nothing: the server did not project it, so
 * this computer never invents one from the signed-in account or any local
 * holder. A projected-but-withheld identity says so plainly. A local
 * identity names this computer and never exposes its raw local id. Village
 * and foreign identities name their username when projected (user content,
 * so its case is kept), else the village host, else withheld: a truncated
 * user id is never presented as a person label.
 */
export function formatArtifactIdentity(
  role: ArtifactIdentityRole,
  identity: LocalArtifactIdentity | undefined | null,
): string | null {
  if (identity == null) return null;
  switch (identity.kind) {
    case LocalArtifactIdentityKind.Unknown:
      return `${role.wire} withheld`;
    case LocalArtifactIdentityKind.Local:
      return `${role.wire} this computer`;
    case LocalArtifactIdentityKind.Village:
    case LocalArtifactIdentityKind.Foreign: {
      if (identity.username) return `${role.wire} @${identity.username}`;
      const host = villageHost(identity.villageUrl);
      if (host) return `${role.wire} ${host}`;
      return `${role.wire} withheld`;
    }
    default:
      return null;
  }
}

/**
 * The owner a session list names. Nearly every row belongs to this computer, so
 * a list says so by naming nobody: only another account's session, or an owner
 * the server withheld, is worth a line.
 */
export function listedOwner(identity: LocalArtifactIdentity | undefined | null): LocalArtifactIdentity | undefined {
  return identity == null || identity.kind === LocalArtifactIdentityKind.Local ? undefined : identity;
}

/** The producer line for a session's adapter version, or null when absent. */
export function formatAdapterVersion(
  adapterVersion: number | undefined | null,
): string | null {
  if (adapterVersion == null) return null;
  return `producer adapter v${adapterVersion}`;
}
