'use client';

import { useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { Changes, ChangeDetail } from '@peasant-labs/fairtrade/graph';
import { ToastProvider, useToast } from '@peasant-labs/fairtrade/ui';
import { Button } from '@/lib/ft-ui';
import { COPY_REFUSED } from '@/components/session-detail/v2/lib/copyTextOnceRead';
import { displayProject } from '@/lib/quality/utils';
import { fetchChangeDiff, fetchChangeDetail, fetchReviewChanges } from '@/lib/api/map';
import {
  adaptChangeDetail,
  adaptChangeDiff,
  adaptChanges,
} from '@/lib/adapters/changes';
import { ChangeBinding, type ReviewListPayload } from '@peasant-labs/schema';
import { mapHref, reviewHref, RouteOrigin, transcriptHref, returnLocation as makeReturnLocation, type ProjectHash, type ReturnLocation } from '@/lib/navigation/projectRoutes';
import { ProjectIdentityPhase, useProjectIdentity } from '@/lib/navigation/useProjectIdentity';
import { ProjectIdentityProblem } from '@/components/ProjectIdentityProblem';
import { discoveryErrorMessage } from '@/lib/selectionGuidance';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { resolveTimelineNavigation } from './timelineNavigation';
import { ServerText } from '@/components/ServerText';

/** A fetch's three observable phases. `error` carries a message for the actionable state. */
type Load<T> =
  | { phase: 'loading' }
  | { phase: 'error'; message: string }
  | { phase: 'ready'; data: T };

type CookedDiff = ReturnType<typeof adaptChangeDiff>;

/**
 * The Changes surface, mounting the LIFTED `<Changes>` / `<ChangeDetail>` from
 * `@peasant-labs/fairtrade/graph` over peasant's `/api/v1/review` data — the thin
 * app-adapter pattern: peasant owns the data layer (project resolution + the REST
 * client) and feeds the cooked payloads in; the package owns all rendering. This
 * supersedes the prior-version review surface (ReviewPageClient + ChangeGraph +
 * ChangeTreemap + ChangeDetail); those files are retained, dormant, as deprecation
 * candidates and are NOT imported here.
 *
 * Route shape (unchanged): `/review/{project}` = the change list;
 * `/review/{project}?branch=<name>` = one change's detail (the branch rides in the
 * query string because branch names contain slashes).
 *
 * Every fetch (the review list, the change detail, and each lazy per-file diff) has an
 * explicit loading / error / ready phase: a 4xx/5xx/network failure renders an ACTIONABLE
 * error state with a retry, never a perpetual spinner.
 */
export function ReviewSurface(props: ReviewSurfaceProps) {
  return (
    <ToastProvider placement="top-right" max={1} duration={1800}>
      <ReviewSurfaceInner {...props} />
    </ToastProvider>
  );
}

interface ReviewSurfaceProps {
  projectHash?: ProjectHash | null;
  projectName?: string | null;
  branch: string | null;
  returnLocation?: ReturnLocation | null;
  returnTo?: string | null;
}

function ReviewSurfaceInner({ projectHash, projectName, branch, returnLocation, returnTo }: ReviewSurfaceProps) {
  const router = useRouter();
  const toast = useToast();
  const identity = useProjectIdentity(projectHash ?? projectName ?? null);
  const requestedIdentity = projectHash ?? projectName ?? null;
  const readyIdentity = identity.state.phase === ProjectIdentityPhase.Ready && identity.state.requestedIdentity === requestedIdentity
    ? identity.state
    : null;
  const effectiveHash = readyIdentity?.projectHash ?? null;
  const effectiveReturn = returnLocation ?? makeReturnLocation(returnTo ?? '') ?? null;
  const effectiveProject = readyIdentity?.label ?? null;

  // ── the review list (changes + recent commits) ──────────────────────────────
  // The matching ChangeSummary also supplies `filesChanged` to the detail payload
  // (the wire detail omits it), so the detail view waits for this to resolve.
  const [reviewState, setReviewState] = useState<Load<ReviewListPayload>>({ phase: 'loading' });
  const [reviewReload, setReviewReload] = useState(0);
  useEffect(() => {
    if (!effectiveHash) return;
    let alive = true;
    setReviewState({ phase: 'loading' });
    fetchReviewChanges(effectiveHash)
      .then((r) => alive && setReviewState({ phase: 'ready', data: r }))
      .catch((e) => alive && setReviewState({ phase: 'error', message: discoveryErrorMessage(e) }));
    return () => {
      alive = false;
    };
  }, [effectiveHash, reviewReload]);

  // ── the change detail (only in the ?branch= view) ───────────────────────────
  type Detail = Awaited<ReturnType<typeof fetchChangeDetail>>;
  const [detailState, setDetailState] = useState<Load<Detail>>({ phase: 'loading' });
  const [detailReload, setDetailReload] = useState(0);
  useEffect(() => {
    if (!effectiveHash || !branch) return;
    let alive = true;
    setDetailState({ phase: 'loading' });
    fetchChangeDetail(effectiveHash, branch)
      .then((d) => alive && setDetailState({ phase: 'ready', data: d }))
      .catch((e) => alive && setDetailState({ phase: 'error', message: discoveryErrorMessage(e) }));
    return () => {
      alive = false;
    };
  }, [effectiveHash, branch, detailReload]);

  // ── lazy per-file diffs ─────────────────────────────────────────────────────
  // The lifted <ChangeDetail> calls `getDiff(file)` for each OPEN file during render;
  // we return the cached cooked diff (null while it loads), or an error sentinel.
  // A child-only file toggle does not rerender this host, so the lookup schedules
  // its read directly; only the asynchronous result updates React state. The cache +
  // error set are BRANCH-SCOPED: they reset on a branch change so a stale diff from a
  // prior branch can never be served.
  const diffRequests = useRef<{
    projectHash: ProjectHash;
    branch: string;
    requested: Set<string>;
  } | null>(null);
  const [diffCache, setDiffCache] = useState<Record<string, CookedDiff>>({});
  const [diffErrors, setDiffErrors] = useState<Record<string, string>>({});
  useEffect(() => {
    const scope = effectiveHash && branch
      ? { projectHash: effectiveHash, branch, requested: new Set<string>() }
      : null;
    diffRequests.current = scope;
    setDiffCache({});
    setDiffErrors({});
    return () => { if (diffRequests.current === scope) diffRequests.current = null; };
  }, [effectiveHash, branch]);

  function requestDiff(path: string) {
    const scope = diffRequests.current;
    if (!scope || scope.projectHash !== effectiveHash || scope.branch !== branch || scope.requested.has(path)) return;
    scope.requested.add(path);
    queueMicrotask(() => {
      if (diffRequests.current !== scope) return;
      fetchChangeDiff(scope.projectHash, scope.branch, path)
        .then((wire) => {
          if (diffRequests.current === scope) setDiffCache((c) => ({ ...c, [path]: adaptChangeDiff(wire) }));
        })
        .catch((e) => {
          if (diffRequests.current === scope) setDiffErrors((m) => ({ ...m, [path]: discoveryErrorMessage(e) }));
        });
    });
  }

  function retryDiffs() {
    for (const path of Object.keys(diffErrors)) diffRequests.current?.requested.delete(path);
    setDiffErrors({});
  }

  // Project resolution is the trust boundary for every canonical Changes route.
  // Keep this after all hooks so retry/error rendering never changes hook order,
  // and before list/detail rendering so downstream REST state cannot hide a 404
  // or transient identity failure.
  if (requestedIdentity && identity.state.phase === ProjectIdentityPhase.Resolving) {
    return <ReviewState label="resolving project…" />;
  }
  if (requestedIdentity && (identity.state.phase === ProjectIdentityPhase.Missing || identity.state.phase === ProjectIdentityPhase.Error)) {
    return <ProjectIdentityProblem state={identity.state} onRetry={identity.retry} />;
  }

  // ── detail view ─────────────────────────────────────────────────────────────
  if (branch) {
    if (detailState.phase === 'error') {
      return (
        <ReviewError
          label="couldn’t load this change."
          detail={detailState.message}
          onRetry={() => setDetailReload((n) => n + 1)}
        />
      );
    }
    // Hold the render until the detail is ready AND the review list has resolved (ready
    // or error) — so `summary.filesChanged` (the authoritative count) is available and
    // we never flash the capped `detail.files.length` fallback while the list loads.
    if (detailState.phase !== 'ready' || reviewState.phase === 'loading') {
      return <ReviewState label="loading the change…" />;
    }
    const detail = detailState.data;
    const summary =
      reviewState.phase === 'ready'
        ? reviewState.data.changes.find((c) => c.branch === branch)
        : undefined;
    const filesChanged = summary?.filesChanged ?? detail.files.length;
    const payload = adaptChangeDetail(detail, filesChanged);
    // The sessions proven to be behind this change. A possible one is listed, never counted as its own.
    const provenSessions = new Set(payload.work.filter((ws) => ws.binding === ChangeBinding.Bound).map((ws) => ws.sessionId));
    const copy = async (text: string, done: string) => {
      try {
        await navigator.clipboard.writeText(text);
        toast.ok(done);
      } catch {
        // no clipboard outside a secure page, or the browser refused it
        toast.err(COPY_REFUSED);
      }
    };
    return (
      <div style={{ display: 'contents' }} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
        <ChangeDetail
          payload={payload}
          backHref={effectiveHash ? reviewHref(effectiveHash, effectiveReturn ? { returnLocation: effectiveReturn } : {}) : undefined}
          LinkComponent={Link}
          headerActions={Object.keys(diffErrors).length > 0
            ? <Button variant="secondary" size="sm" onClick={retryDiffs}>retry file diffs</Button>
            : undefined}
          getDiff={(f) => {
            const scope = diffRequests.current;
            if (!scope || scope.projectHash !== effectiveHash || scope.branch !== branch) return null;
            if (f.path in diffErrors) {
              // error sentinel: a valid (empty) diff shape carrying `error`, which the
              // lifted surface renders as an error row instead of a spinner.
              return {
                branch,
                file: f.path,
                oldPath: f.oldPath ?? null,
                status: f.status,
                binary: false,
                truncated: false,
                hunks: [],
                error: diffErrors[f.path] || 'couldn’t load this file’s diff.',
              };
            }
            if (!(f.path in diffCache)) requestDiff(f.path);
            return diffCache[f.path] ?? null;
          }}
          onOpenMap={() => {
            if (effectiveHash) router.push(effectiveReturn?.origin === RouteOrigin.Map ? effectiveReturn.href : mapHref(effectiveHash));
          }}
          onCopyRecap={() => void copy(buildRecap(detail, filesChanged, provenSessions.size), 'copied the recap')}
          onCopyDiffCommand={(command) => void copy(command, 'copied the git diff command')}
          onShare={(sessionIds) => router.push(`/share?sessions=${sessionIds.map(encodeURIComponent).join(',')}`)}
          onOpenSession={(sessionId) => {
            if (!effectiveHash) return;
            const back = makeReturnLocation(reviewHref(effectiveHash, { branch: branch ?? undefined }));
            router.push(transcriptHref(effectiveHash, sessionId, back ? { returnLocation: back } : {}));
          }}
        />
      </div>
    );
  }

  // ── list view ──────────────────────────────────────────────────────────────
  if (!effectiveHash || !effectiveProject) return <ReviewState label="pick a project from home to see its changes." />;
  if (reviewState.phase === 'error') {
    return (
      <ReviewError
        label="couldn’t load this project’s changes."
        detail={reviewState.message}
        onRetry={() => setReviewReload((n) => n + 1)}
      />
    );
  }
  if (reviewState.phase !== 'ready') return <ReviewState label="loading changes…" />;
  const review = reviewState.data;
  return (
    <div style={{ display: 'contents' }} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      <Changes
        payload={adaptChanges(review)}
        projectLabel={displayProject(effectiveProject)}
        onNavigate={(action) => {
          const command = resolveTimelineNavigation(action, {
            projectHash: effectiveHash,
            defaultBranch: review.defaultBranch,
            returnLocation: effectiveReturn,
            pagination: {
              cursorAvailable: false,
              handlerAvailable: false,
            },
          });
          if (command.kind === 'navigate') {
            router.push(command.href);
          }
        }}
      />
    </div>
  );
}

/** A concise, copyable recap of one change. */
function buildRecap(
  detail: Awaited<ReturnType<typeof fetchChangeDetail>>,
  filesChanged: number,
  sessions: number,
): string {
  return (
    `${detail.branch}: ${filesChanged} ${filesChanged === 1 ? 'file' : 'files'} across ${sessions} ${sessions === 1 ? 'session' : 'sessions'}, ` +
    `compared with ${detail.defaultBranch}`
  );
}

/** Minimal state stand-in (loading / empty) for the surface frame. */
function ReviewState({ label }: { label: string }) {
  return (
    <div className="gmp-root gmp-changes-root">
      <div className="gmp-changes-body">
        <p className="gmp-diff-state mono">{label}</p>
      </div>
    </div>
  );
}

/** Actionable error state — a fetch failed; offer a retry instead of an endless spinner. */
function ReviewError({
  label,
  detail,
  onRetry,
}: {
  label: string;
  detail?: string;
  onRetry: () => void;
}) {
  return (
    <div className="gmp-root gmp-changes-root">
      <div className="gmp-changes-body gmp-error-body" role="alert">
        <p className="gmp-diff-state gmp-diff-error mono">{label}</p>
        {detail && <p className="gmp-diff-state mono [overflow-wrap:anywhere]"><ServerText>{detail}</ServerText></p>}
        <button type="button" className="btn btn-secondary btn-sm" onClick={onRetry}>
          retry
        </button>
      </div>
    </div>
  );
}
