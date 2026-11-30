'use client';

import { closed } from '@peasant-labs/fairtrade/closed-value';

import { useCallback, useEffect, useRef, useState } from 'react';
import { fetchProjectResolution } from '@/lib/api/map';
import { DiscoveryRequestError } from '@/lib/api/errors';
import { parseProjectHash, parseTranscriptRoute, ProjectRouteKind, type ProjectHash } from './projectRoutes';

export const ProjectIdentityPhase = Object.freeze({ Resolving: closed('resolving', 'resolving').wire, Ready: closed('ready', 'ready').wire, Missing: closed('missing', 'missing').wire, Error: closed('error', 'error').wire } as const);

export type ProjectIdentityState =
  | { phase: typeof ProjectIdentityPhase.Resolving; requestedIdentity: string }
  | { phase: typeof ProjectIdentityPhase.Ready; requestedIdentity: string; projectHash: ProjectHash; label: string }
  | { phase: typeof ProjectIdentityPhase.Missing; requestedIdentity: string; message: string }
  | { phase: typeof ProjectIdentityPhase.Error; requestedIdentity: string; message: string };

type ResolutionPayload = Awaited<ReturnType<typeof fetchProjectResolution>>;
type BootResolution = {
  identity: string;
  promise: Promise<ResolutionPayload>;
  settled?: { ok: true; payload: ResolutionPayload } | { ok: false; error: unknown };
};

let bootResolution: BootResolution | null = null;

function stateFromPayload(requestedIdentity: string, payload: ResolutionPayload): ProjectIdentityState {
  const projectHash = parseProjectHash(payload.projectHash);
  if (!projectHash) {
    return {
      phase: ProjectIdentityPhase.Error,
      requestedIdentity,
      message: `Project resolution returned malformed identity ${JSON.stringify(payload.projectHash)}. Update Peasant and retry; no stale project was opened.`,
    };
  }
  return { phase: ProjectIdentityPhase.Ready, requestedIdentity, projectHash, label: payload.project };
}

function stateFromError(requestedIdentity: string, error: unknown): ProjectIdentityState {
  const message = error instanceof DiscoveryRequestError
    ? error.detail
    : error instanceof Error ? error.message : 'Project resolution failed without an error message. Retry, then inspect the Peasant server logs.';
  return error instanceof DiscoveryRequestError && error.status === 404
    ? { phase: ProjectIdentityPhase.Missing, requestedIdentity, message }
    : { phase: ProjectIdentityPhase.Error, requestedIdentity, message };
}

function primeProjectIdentityFromWindow(): void {
  if (typeof window === 'undefined') return;
  const route = parseTranscriptRoute(window.location.pathname);
  const identity = route.kind === ProjectRouteKind.Canonical
    ? route.projectHash
    : route.kind === ProjectRouteKind.Legacy
      ? route.projectLabel
      : null;
  if (!identity) return;
  const entry: BootResolution = {
    identity,
    promise: fetchProjectResolution(identity),
  };
  entry.promise.then(
    (payload) => { entry.settled = { ok: true, payload }; },
    (error: unknown) => { entry.settled = { ok: false, error }; },
  );
  bootResolution = entry;
}

primeProjectIdentityFromWindow();

export function useProjectIdentity(requestedIdentity: string | null): {
  state: ProjectIdentityState;
  retry: () => void;
} {
  const [revision, setRevision] = useState(0);
  const adoptedBootRef = useRef<{ identity: string; revision: number } | null>(null);
  const [state, setState] = useState<ProjectIdentityState>(() => {
    if (!requestedIdentity) {
      return { phase: ProjectIdentityPhase.Missing, requestedIdentity: '', message: 'No project identity was provided. Pick a project and retry.' };
    }
    if (bootResolution && bootResolution.identity === requestedIdentity && bootResolution.settled) {
      const settled = bootResolution.settled;
      adoptedBootRef.current = { identity: requestedIdentity, revision: 0 };
      return settled.ok
        ? stateFromPayload(requestedIdentity, settled.payload)
        : stateFromError(requestedIdentity, settled.error);
    }
    return { phase: ProjectIdentityPhase.Resolving, requestedIdentity };
  });
  const request = useRef(0);

  useEffect(() => {
    if (
      requestedIdentity
      && adoptedBootRef.current?.identity === requestedIdentity
      && adoptedBootRef.current.revision === revision
    ) {
      if (bootResolution?.identity === requestedIdentity) {
        bootResolution = null;
      }
      return;
    }
    adoptedBootRef.current = null;
    const generation = ++request.current;
    if (!requestedIdentity) {
      setState({ phase: ProjectIdentityPhase.Missing, requestedIdentity: '', message: 'No project identity was provided. Pick a project and retry.' });
      return;
    }
    setState({ phase: ProjectIdentityPhase.Resolving, requestedIdentity });
    let pending: Promise<ResolutionPayload>;
    if (revision === 0 && bootResolution && bootResolution.identity === requestedIdentity) {
      pending = bootResolution.promise;
      bootResolution = null;
    } else {
      bootResolution = null;
      pending = fetchProjectResolution(requestedIdentity);
    }
    pending
      .then((payload) => {
        if (generation !== request.current) return;
        setState(stateFromPayload(requestedIdentity, payload));
      })
      .catch((error: unknown) => {
        if (generation !== request.current) return;
        setState(stateFromError(requestedIdentity, error));
      });
    return () => {
      request.current++;
    };
  }, [requestedIdentity, revision]);

  const retry = useCallback(() => setRevision((value) => value + 1), []);
  const visibleState: ProjectIdentityState = requestedIdentity
    ? state.requestedIdentity === requestedIdentity
      ? state
      : { phase: ProjectIdentityPhase.Resolving, requestedIdentity }
    : { phase: ProjectIdentityPhase.Missing, requestedIdentity: '', message: 'No project identity was provided. Pick a project and retry.' };
  return { state: visibleState, retry };
}
