'use client';

import { ProjectRouteKind } from '@/lib/navigation/projectRoutes';

import { useCallback, useEffect, useRef, useState } from 'react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { Skeleton } from '@/lib/ft-ui';
import { SessionDetailV2 } from '@/components/session-detail/v2/SessionDetailV2';
import { SessionNotFound } from '@/components/session-detail/v2/SessionNotFound';
import { adoptPositionedBootRead, peekPositionedBootRead, sessionIsMissing, startPositionedInitialRead, type PositionedInitialRead } from '@/components/session-detail/v2/lib/positionedTransport';
import { parseProjectDetailRoute, parseTranscriptRoute, parseTranscriptRouteQuery, sessionsHref, transcriptHref, type ProjectHash, type TranscriptHrefOptions, type TranscriptRouteQuery } from '@/lib/navigation/projectRoutes';
import { ProjectIdentityPhase, useProjectIdentity } from '@/lib/navigation/useProjectIdentity';
import { BrokenLinkLabels, BrokenLinkState } from '@/components/BrokenLinkState';
import { ProjectIdentityProblem } from '@/components/ProjectIdentityProblem';

/**
 * /projects/[name]/[id] is the session viewer — the deep-link target Map and
 * Review drill into while preserving the viewer route.
 *
 * The legacy /projects list and /projects/[name] detail pages are retired:
 * Home and /sessions/[project] replaced them. Old links redirect: the list to
 * Home, a project to its sessions once the project is known to exist here.
 */
export function ProjectsRouter() {
  const [mounted, setMounted] = useState(false);

  useEffect(() => {
    setMounted(true);
  }, []);

  if (!mounted) {
    return <ProjectsRouteSkeleton />;
  }

  return <ProjectsRouterMounted />;
}

function ProjectsRouterMounted() {
  const claimedSessionRef = useRef<string | null>(null);
  const pathname = usePathname();
  const router = useRouter();
  const searchParams = useSearchParams();

  const route = parseTranscriptRoute(pathname);
  const detailRoute = parseProjectDetailRoute(pathname);
  const query = parseTranscriptRouteQuery(searchParams ?? '');
  const detailIdentity = detailRoute.kind === ProjectRouteKind.Canonical
    ? detailRoute.projectHash
    : detailRoute.kind === ProjectRouteKind.Legacy ? detailRoute.projectLabel : null;
  const isViewer = route.kind === ProjectRouteKind.Canonical || route.kind === ProjectRouteKind.Legacy;
  const earlySessionId = isViewer && query ? route.sessionId : null;

  const [initialRead, setInitialRead] = useState<PositionedInitialRead | null>(
    () => (earlySessionId ? peekPositionedBootRead(earlySessionId) : null),
  );
  const initialReadRef = useRef(initialRead);
  initialReadRef.current = initialRead;

  const markPositionedMount = useCallback((sessionId: string) => {
    claimedSessionRef.current = sessionId;
  }, []);

  // Adopt the module-eval boot read (or start a fresh single-session read on
  // client navigation) in parallel with project-resolve. Paint still waits for
  // the route gates below.
  useEffect(() => {
    if (claimedSessionRef.current !== earlySessionId) {
      claimedSessionRef.current = null;
    }
    if (!earlySessionId) {
      setInitialRead(null);
      return;
    }
    const existing = initialReadRef.current;
    if (existing?.sessionId === earlySessionId) {
      adoptPositionedBootRead(earlySessionId);
      return () => {
        existing.abort();
        setInitialRead((current) => (current === existing ? null : current));
      };
    }
    if (claimedSessionRef.current === earlySessionId) {
      setInitialRead(null);
      return;
    }
    const read = adoptPositionedBootRead(earlySessionId) ?? startPositionedInitialRead(earlySessionId);
    setInitialRead(read);
    return () => {
      read.abort();
      setInitialRead((current) => (current === read ? null : current));
    };
  }, [earlySessionId]);

  useEffect(() => {
    if (isViewer || detailIdentity !== null) return;
    if (route.kind === ProjectRouteKind.Missing) router.replace('/');
  }, [detailIdentity, isViewer, route, router]);

  if (isViewer && !query) {
    return <BrokenSessionLink key={pathname} projectHash={route.kind === ProjectRouteKind.Canonical ? route.projectHash : null} sessionId={route.sessionId} href={pathname} />;
  }
  if (route.kind === ProjectRouteKind.Canonical && query) return <ResolvedProjectViewer projectLabel={route.projectHash} sessionId={route.sessionId} query={query} canonical initialRead={initialRead} onPositionedMount={markPositionedMount} />;
  if (route.kind === ProjectRouteKind.Legacy && query) return <LegacyProjectViewer projectLabel={route.projectLabel} sessionId={route.sessionId} query={query} initialRead={initialRead} onPositionedMount={markPositionedMount} />;
  if (detailIdentity !== null) return <ProjectDetailRedirect identity={detailIdentity} />;
  if (route.kind === ProjectRouteKind.Malformed) return <p role="alert">{route.message}</p>;

  // Redirecting (effect above) — show a brief affordance instead of a blank
  // frame, so the interim is never a flash of nothing.
  return (
    <div className="flex h-[40vh] items-center justify-center font-mono text-[length:var(--fs-label)] text-ink-3">
      taking you home…
    </div>
  );
}

/** A session link whose details cannot be read. It offers the session only after checking that this computer has it. */
function BrokenSessionLink({ projectHash, sessionId, href }: { projectHash: ProjectHash | null; sessionId: string; href: string }) {
  const [missing, setMissing] = useState<boolean | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    const settle = (answer: boolean) => { if (!controller.signal.aborted) setMissing(answer); };
    // A check that fails is not a missing session: opening it says what went wrong and offers to try again.
    sessionIsMissing(sessionId, controller.signal).then(settle, () => settle(false));
    return () => controller.abort();
  }, [sessionId]);
  if (missing === null) return <ProjectsRouteSkeleton />;
  if (missing) return <SessionNotFound projectHash={projectHash} crumbs={[{ label: 'sessions', href: '/' }, { label: 'session not found' }]} />;
  return <BrokenLinkState message="part of its address can’t be read." action={BrokenLinkLabels.OpenSession} href={href} />;
}

/** Looks the project up first, so an unknown one says so instead of showing an empty session list. */
function ProjectDetailRedirect({ identity }: { identity: string }) {
  const router = useRouter();
  const { state, retry } = useProjectIdentity(identity);
  useEffect(() => {
    if (state.phase === ProjectIdentityPhase.Ready && state.requestedIdentity === identity) router.replace(sessionsHref(state.projectHash));
  }, [identity, router, state]);
  if (state.phase === ProjectIdentityPhase.Missing || state.phase === ProjectIdentityPhase.Error) return <ProjectIdentityProblem state={state} onRetry={retry} />;
  return <ProjectsRouteSkeleton />;
}

function transcriptOptions(query: TranscriptRouteQuery): TranscriptHrefOptions {
  return {
    turn: query.turn ?? undefined,
    scope: query.scope ?? undefined,
    scopeVal: query.scopeVal || undefined,
    origin: query.origin ?? undefined,
    originNode: query.originNode ?? undefined,
    originBranch: query.originBranch ?? undefined,
    returnLocation: query.returnLocation ?? undefined,
    earlierHistoryOpen: query.earlierHistoryOpen,
    publish: query.publish,
  };
}

function LegacyProjectViewer({ projectLabel, sessionId, query, initialRead, onPositionedMount }: { projectLabel: string; sessionId: string; query: TranscriptRouteQuery; initialRead: PositionedInitialRead | null; onPositionedMount: (sessionId: string) => void }) {
  return <ResolvedProjectViewer projectLabel={projectLabel} sessionId={sessionId} query={query} canonical={false} initialRead={initialRead} onPositionedMount={onPositionedMount} />;
}

function ResolvedProjectViewer({ projectLabel, sessionId, query, canonical, initialRead, onPositionedMount }: { projectLabel: string; sessionId: string; query: TranscriptRouteQuery; canonical: boolean; initialRead: PositionedInitialRead | null; onPositionedMount: (sessionId: string) => void }) {
  const router = useRouter();
  const { state, retry } = useProjectIdentity(projectLabel);
  useEffect(() => {
    if (!canonical && state.phase === ProjectIdentityPhase.Ready && state.requestedIdentity === projectLabel) router.replace(transcriptHref(state.projectHash, sessionId, transcriptOptions(query)));
  }, [canonical, projectLabel, query, router, sessionId, state]);
  useEffect(() => {
    if (
      (state.phase === ProjectIdentityPhase.Missing || state.phase === ProjectIdentityPhase.Error)
      && initialRead?.sessionId === sessionId
    ) {
      initialRead.abort();
    }
  }, [initialRead, sessionId, state.phase]);
  if (state.phase === ProjectIdentityPhase.Missing || state.phase === ProjectIdentityPhase.Error) return <ProjectIdentityProblem state={state} onRetry={retry} />;
  // Keyed by session: opening a different stored session (a followed context or
  // starter link) is a new document, so its host-owned reading state must be
  // rehydrated from that session's own persisted state instead of leaking the
  // previous session's search, disclosure, selection, and scroll.
  if (canonical && state.phase === ProjectIdentityPhase.Ready && state.requestedIdentity === projectLabel) return <SessionDetailV2 key={sessionId} sessionId={sessionId} projectHash={state.projectHash} projectName={state.label} routeQuery={query} initialRead={initialRead} onPositionedMount={onPositionedMount} />;
  return <ProjectsRouteSkeleton />;
}

function ProjectsRouteSkeleton() {
  return (
    <div className="asb-page">
      <Skeleton className="h-4 w-44" />
      <Skeleton className="h-[min(72vh,760px)] min-h-[480px]" />
    </div>
  );
}
