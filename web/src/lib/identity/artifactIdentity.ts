import {
  LocalArtifactIdentityKind,
  type LocalArtifactIdentity,
} from '@peasant-labs/schema';

/** The role an artifact identity is named for. */
export type ArtifactIdentityRole = 'owner' | 'author';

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
 * so its case is kept), else the village host, else a short user id.
 */
export function formatArtifactIdentity(
  role: ArtifactIdentityRole,
  identity: LocalArtifactIdentity | undefined | null,
): string | null {
  if (identity == null) return null;
  switch (identity.kind) {
    case LocalArtifactIdentityKind.Unknown:
      return `${role} withheld`;
    case LocalArtifactIdentityKind.Local:
      return `${role} this computer`;
    case LocalArtifactIdentityKind.Village:
    case LocalArtifactIdentityKind.Foreign: {
      if (identity.username) return `${role} @${identity.username}`;
      const host = villageHost(identity.villageUrl);
      if (host) return `${role} ${host}`;
      if (identity.userId) return `${role} ${identity.userId.slice(0, 8)}`;
      return `${role} withheld`;
    }
    default:
      return null;
  }
}

/** The producer line for a session's adapter version, or null when absent. */
export function formatAdapterVersion(
  adapterVersion: number | undefined | null,
): string | null {
  if (adapterVersion == null) return null;
  return `producer adapter v${adapterVersion}`;
}
