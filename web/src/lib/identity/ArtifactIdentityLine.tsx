'use client';

import type { LocalArtifactIdentity } from '@peasant-labs/schema';
import type { FeedbackMaskProps } from '@/lib/feedback/masking';
import {
  formatArtifactIdentity,
  type ArtifactIdentityRole,
} from './artifactIdentity';

/**
 * One role-named identity line. Renders nothing when the server did not
 * project an identity for the role; never substitutes any other account.
 */
export function ArtifactIdentityLine({
  role,
  identity,
  className,
  maskProps,
}: {
  role: ArtifactIdentityRole;
  identity: LocalArtifactIdentity | undefined | null;
  className?: string;
  maskProps?: FeedbackMaskProps;
}) {
  const text = formatArtifactIdentity(role, identity);
  if (text === null) return null;
  return (
    <span
      data-testid={role === 'owner' ? 'session-owner' : `artifact-${role}`}
      data-owner={role === 'owner' ? text : undefined}
      data-author={role === 'author' ? text : undefined}
      className={className}
      {...maskProps}
    >
      {text}
    </span>
  );
}
