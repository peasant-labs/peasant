'use client';

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { Button, FeedbackPanel, groupKeysFor } from '@/lib/ft-ui';
import { SkeletonList } from '@/lib/skeleton';
import { PageSize } from '@peasant-labs/schema';
import { HomeGroupBy } from '@/components/home/homeColumns';
import { IngestTeach } from '@/components/IngestTeach';
import { sessionCount } from '@/components/sessions/AllSessions';
import { FoundLine } from '@/components/sessions/FoundLine';
import { SessionTable } from '@/components/sessions/SessionTable';
import { useHelperGroups } from '@/components/sessions/useHelperGroups';
import { recordedProject, type RecordedProject } from '@/lib/quality/projectNames';
import { useProjectNames } from '@/hooks/useProjectNames';
import { qualifiedGroupId } from '@/lib/table/groupIds';
import {
  assertGroupedProjectScope,
  fetchGroupedLocalSearch,
  fetchGroupedLocalSessions,
  GroupedLocalVariant,
  isGroupedProjectScopeError,
  type LocalSessionListPayload,
} from '@/lib/api/grouped';
import { groupedRows, itemProjectKeys } from './GroupedSessionRows';
import type { ListColumn } from '@/lib/sessions/listColumns';
import { INITIAL_LIST_GENERATION, nextListGeneration } from '@/lib/sessions/listGeneration';
import { discoveryErrorMessage } from '@/lib/selectionGuidance';
import { helperThreadCount } from '@/lib/sessions/helperThreadWords';
import { ServerText } from '@/components/ServerText';

export interface GroupedSessionsSectionProps {
  /** The originating route: the session list or the full-text search. */
  variant: GroupedLocalVariant;
  /** Search query; required for the search variant. */
  query?: string;
  /**
   * Scope the sessions variant to one project. The project hash is sent as the
   * grouped route's `project` filter, so the server scopes the candidates,
   * the counts and every issued member scope; the section refuses a response
   * that still carries another project's rows rather than rendering a
   * cross-project list under a project heading. Ignored by the search variant.
   */
  projectHash?: string;
  /**
   * Any value that changes when the WebSocket sessions channel delivers an
   * update. The grouped list is a REST read; an existing WS update invalidates
   * it and refetches, so the list never drifts from the live session set.
   */
  invalidationKey?: unknown;
  /** The list's name for screen readers: the page shows what it is. */
  label: string;
  columns: readonly ListColumn[];
  /** The projects the page knows besides those of this list, so that no two are called the same. */
  projects?: readonly RecordedProject[];
  /** Shown when the route returns no items. A search says so itself. */
  emptyState?: ReactNode;
  /** Called with the counts of each answer, for a page that shows them. */
  onTotals?: (totals: SessionTotals) => void;
  /**
   * Called when a project-scoped read is refused because the server did not
   * apply the grouped project filter. The section then renders NOTHING so the
   * host can fall back to a project list it can trust; without this callback
   * the refusal is shown as an error instead.
   */
  onScopeUnavailable?: () => void;
}

/** How many sessions and helper threads the whole scope holds. */
export type SessionTotals = Pick<LocalSessionListPayload, 'ordinarySessionTotal' | 'helperThreadTotal'>;

/** "36 sessions, 3 helper threads". */
function totalsText({ ordinarySessionTotal, helperThreadTotal }: SessionTotals): string {
  return [sessionCount(ordinarySessionTotal), ...(helperThreadTotal > 0 ? [helperThreadCount(helperThreadTotal)] : [])].join(', ');
}

/** What a grouped list holds, beside its view menu. A list without rows says so in their place. */
export function SessionTotalsLine({ totals }: { totals: SessionTotals | null }) {
  const some = totals !== null && totals.ordinarySessionTotal + totals.helperThreadTotal > 0;
  return <p className="session-count" role="status">{some && totalsText(totals)}</p>;
}

const NO_PROJECTS: readonly RecordedProject[] = [];

export const GroupedSessionsLabels = Object.freeze({
  Found: 'search results',
  LoadFailed: 'the sessions could not be loaded',
  TryAgain: 'try again',
} as const);

/**
 * Fetch and mount one grouped local list/search surface.
 *
 * It renders exactly the route's items: sessions with their helper threads
 * folded under them, and a line for threads whose own session is not in the
 * result. An expired member scope refreshes THIS list, never a broader one.
 * The rows are the shared session list's; this adapter keeps the fetch, the
 * project-scope assertion, and the error path.
 */
export function GroupedSessionsSection({
  variant,
  query,
  projectHash,
  invalidationKey,
  label,
  columns,
  projects = NO_PROJECTS,
  emptyState = <IngestTeach />,
  onTotals,
  onScopeUnavailable,
}: GroupedSessionsSectionProps) {
  const [payload, setPayload] = useState<LocalSessionListPayload | null>(null);
  // The search `payload` answers: the old results stay until the next ones are here.
  const [answered, setAnswered] = useState('');
  // Every committed read advances the generation, so each helper group's
  // loaded members belong to the read that rendered the group.
  const [listGeneration, setListGeneration] = useState(INITIAL_LIST_GENERATION);
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(true);
  const [scopeUnavailable, setScopeUnavailable] = useState(false);
  const [reload, setReload] = useState(0);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState<PageSize>(PageSize.P25);
  // The pages this tab already read, so a continuing group can name the keys
  // that began on the previous page. A cold jump holds no previous page.
  const pages = useRef(new Map<number, LocalSessionListPayload>());

  const refresh = useCallback(() => setReload((value) => value + 1), []);

  // A new route, query, project, or live set starts at page one.
  useEffect(() => {
    setPage(1);
  }, [variant, query, projectHash, invalidationKey]);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(null);
    const request =
      variant === GroupedLocalVariant.Search
        ? fetchGroupedLocalSearch(query ?? '', 20, { page, perPage: pageSize })
        : fetchGroupedLocalSessions({ projectHash }, { page, perPage: pageSize });
    request
      .then((next) => {
        if (cancelled) return;
        if (variant === GroupedLocalVariant.Sessions && projectHash) {
          assertGroupedProjectScope(next, projectHash);
        }
        pages.current.set(next.page, next);
        setPayload(next);
        setAnswered(query ?? '');
        setListGeneration(nextListGeneration);
        setLoading(false);
      })
      .catch((cause: unknown) => {
        if (cancelled) return;
        if (variant === GroupedLocalVariant.Sessions && projectHash && onScopeUnavailable && isGroupedProjectScopeError(cause)) {
          setPayload(null);
          setError(null);
          setScopeUnavailable(true);
          setLoading(false);
          onScopeUnavailable?.();
          return;
        }
        setPayload(null);
        setError(cause);
        setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [variant, query, projectHash, invalidationKey, reload, page, pageSize, onScopeUnavailable]);

  const told = useRef(onTotals);
  told.current = onTotals;
  useEffect(() => { if (payload !== null) told.current?.(payload); }, [payload]);

  // A new scope invalidates every page this section held.
  useEffect(() => {
    pages.current.clear();
  }, [variant, query, projectHash]);

  const previous = payload === null ? null : pages.current.get(payload.page - 1) ?? null;

  // The label map covers this page, its continuation, and the previous page so a
  // continued group and a next-page group resolve the same project name.
  const listed = useMemo(() => [...payload?.items ?? [], ...payload?.nextItems ?? [], ...previous?.items ?? []]
    .flatMap(({ transcript }) => transcript?.session ?? []), [payload, previous]);
  const projectName = useProjectNames([...projects, ...listed.map(recordedProject)]);
  const groupLabels = useMemo(() => {
    const labels = new Map<string, string>();
    for (const { projectHash: hash = '', project = '' } of listed) {
      const key = qualifiedGroupId(HomeGroupBy.Project, hash);
      if (!labels.has(key)) labels.set(key, projectName(project));
    }
    return labels;
  }, [listed, projectName]);

  const groups = useHelperGroups(listGeneration);
  const rows = useMemo(() => groupedRows(payload?.items ?? [], groups, refresh, answered), [payload, groups, refresh, answered]);

  if (scopeUnavailable) return null;

  if (loading && payload === null) {
    return <SkeletonList rows={4} label="Loading grouped sessions" />;
  }

  if (error !== null) {
    return (
      <div className="flex flex-col items-start gap-3">
        <FeedbackPanel variant="error" title={GroupedSessionsLabels.LoadFailed} className="w-full">
          <span className="[overflow-wrap:anywhere]"><ServerText>{discoveryErrorMessage(error)}</ServerText></span>
        </FeedbackPanel>
        <Button variant="secondary" size="sm" onClick={refresh}>{GroupedSessionsLabels.TryAgain}</Button>
      </div>
    );
  }

  if (payload === null) return null;

  const words = query?.trim() ?? '';
  const searching = variant === GroupedLocalVariant.Search;
  return (
    <div className="home-board" data-grouped-sessions-section="true">
      {searching && <FoundLine words={words} found={rows.length === 0 ? null : `${totalsText(payload)} found`} />}
      {rows.length === 0 ? !searching && emptyState : (
        <SessionTable
          caption={label}
          rows={rows}
          revision={listGeneration}
          columns={columns}
          grouped={!projectHash}
          projectName={projectName}
          groupLabels={groupLabels}
          nextGroupKeys={payload.nextItems.length > 0 ? groupKeysFor(payload.nextItems, itemProjectKeys) : null}
          continuedGroupKeys={previous ? groupKeysFor(previous.items, itemProjectKeys) : null}
          page={{ index: payload.page, size: payload.perPage, total: payload.total }}
          onPageChange={setPage}
          onPageSizeChange={(size) => { setPageSize(size); setPage(1); }}
        />
      )}
    </div>
  );
}
