'use client';

import { ProjectRouteKind } from '@/lib/navigation/projectRoutes';

import { useEffect } from 'react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { ReviewSurface } from './ReviewSurface';
import { parseReviewRoute, parseReviewRouteQuery, reviewHref, type ReturnLocation } from '@/lib/navigation/projectRoutes';
import { ProjectIdentityPhase, useProjectIdentity } from '@/lib/navigation/useProjectIdentity';
import { BrokenLinkState } from '@/components/BrokenLinkState';
import { ProjectIdentityProblem } from '@/components/ProjectIdentityProblem';
import { ProjectPickerPage } from '@/components/picker/ProjectPickerPage';

/**
 * Client-side router for the Changes surface. The
 * route stays /review):
 *   /review                          → the project picker, its rows linking to changes.
 *   /review/{project}                → changes list for that project.
 *   /review/{project}?branch=<name>  → change detail. The branch rides in the
 *     query string because branch names contain slashes (feat/graph-cache).
 */
export function ReviewRouter() {
  const pathname = usePathname();
  const searchParams = useSearchParams();

  const route = parseReviewRoute(pathname);
  const query = parseReviewRouteQuery(searchParams ?? '');
  if (!query) {
    return (
      <BrokenLinkState
        message="part of it can’t be read, but the changes it points to can still be opened."
        action="open changes"
        href={pathname}
      />
    );
  }
  const { branch, returnLocation } = query;

  if (route.kind === ProjectRouteKind.Canonical) return <ReviewSurface key={`${route.projectHash}:${branch ?? ''}`} projectHash={route.projectHash} branch={branch} returnLocation={returnLocation} />;
  if (route.kind === ProjectRouteKind.Legacy) return <LegacyReviewRoute projectLabel={route.projectLabel} branch={branch} returnLocation={returnLocation} />;
  if (route.kind === ProjectRouteKind.Malformed) return <p role="alert">{route.message}</p>;
  return <ProjectPickerPage title="changes" destination="changes" docs={{ topic: 'changes', label: 'how to read changes' }} />;
}

function LegacyReviewRoute({ projectLabel, branch, returnLocation }: { projectLabel: string; branch: string | null; returnLocation: ReturnLocation | null }) {
  const router = useRouter();
  const { state, retry } = useProjectIdentity(projectLabel);
  useEffect(() => {
    if (state.phase === ProjectIdentityPhase.Ready && state.requestedIdentity === projectLabel) router.replace(reviewHref(state.projectHash, { branch: branch ?? undefined, returnLocation: returnLocation ?? undefined }));
  }, [branch, projectLabel, returnLocation, router, state]);
  if (state.phase === ProjectIdentityPhase.Missing || state.phase === ProjectIdentityPhase.Error) return <ProjectIdentityProblem state={state} onRetry={retry} />;
  return <p>resolving project…</p>;
}
