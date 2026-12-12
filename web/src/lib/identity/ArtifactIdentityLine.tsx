'use client';

import { closed } from '@peasant-labs/fairtrade/closed-value';
import type { LocalArtifactIdentity } from '@peasant-labs/schema';
import type { FeedbackMaskProps } from '@/lib/feedback/masking';
import {
  ArtifactIdentityRole,
  formatArtifactIdentity,
} from './artifactIdentity';

/** The test ids the identity line renders, by role. */
export const ArtifactIdentityTestId = Object.freeze({
  Owner: closed('session-owner', 'session-owner'),
  Author: closed('artifact-author', 'artifact-author'),
} as const);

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
      data-testid={role === ArtifactIdentityRole.Owner ? ArtifactIdentityTestId.Owner.wire : ArtifactIdentityTestId.Author.wire}
      data-owner={role === ArtifactIdentityRole.Owner ? text : undefined}
      data-author={role === ArtifactIdentityRole.Author ? text : undefined}
      className={className}
      {...maskProps}
    >
      {text}
    </span>
  );
}
