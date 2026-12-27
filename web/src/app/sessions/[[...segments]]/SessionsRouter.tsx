'use client';

import { useCallback, useEffect, useMemo, useState } from 'react';
import { usePathname, useRouter } from 'next/navigation';
import { useChannel } from '@/contexts/WebSocketContext';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { AllSessions } from '@/components/sessions/AllSessions';
import { GroupedLocalVariant } from '@/lib/api/grouped';
import { GroupedSessionsSection, SessionTotalsLine, type SessionTotals } from '@/components/sessions/GroupedSessionsSection';
import { SkeletonList } from '@/lib/skeleton';
import { Layers } from 'lucide-react';
import { Button, ViewMenu } from '@/lib/ft-ui';
import { SearchField } from '@/components/SearchField';
import { useListColumns } from '@/components/sessions/useListColumns';
import { ListColumn } from '@/lib/sessions/listColumns';
import { isRetryableConnectionFault } from '@/lib/faults';
import { IngestTeach } from '@/components/IngestTeach';
import { projectHeadings, recordedProject } from '@/lib/quality/projectNames';
import { parseProjectHash } from '@/lib/navigation/projectRoutes';
import type { SessionsPayload, SessionSummary } from '@/types/messages';
import { FaultText } from '@/components/ServerText';
import '@/app/home.css';

/**
 * `/sessions/{projectHash}` — every ingested session for one project.
 *
 * This is where a project row on the Home picker leads. It renders the SAME
 * server-grouped list Home renders, scoped to this project: the project hash
 * rides the grouped REST route so the server applies the project predicate to
 * the ordinary rows, the counts and every issued helper-member scope. Sorting
 * and grouping are therefore server-driven and cannot disagree with the counts,
 * and a saved helper expands from an originating scope that already excludes
 * other projects.
 *
 * `/projects/{project}` redirects here once the project is known to exist.
 *
 * The project is read from the PATH, not a query string — `useSearchParams`
 * would force a Suspense boundary under `output: 'export'` (see the /review
 * page), and there is nothing to gain from a query here.
 *
 * The WebSocket sessions channel is NOT the list source: it supplies the
 * project display name for the heading and an invalidation signal, so a live
 * update refetches the grouped REST read instead of re-deriving the list on the
 * client. The flat route stays untouched for its existing consumers.
 */

const CHANNELS: ['sessions'] = ['sessions'];

/** `/sessions/{hash}` → hash, or null when absent/malformed. */
export function parseSessionsRoute(pathname: string): string | null {
  const segments = pathname.split('/').filter(Boolean);
  if (segments[0] !== 'sessions' || segments.length < 2) return null;
  try {
    return decodeURIComponent(segments[1]);
  } catch {
    // decodeURIComponent throws URIError on a stray/short escape ("/sessions/%").
    // A hand-typed or truncated URL must not take the render down; treat it as
    // no project, which routes Home like any other unusable identity.
    return null;
  }
}

export function SessionsRouter() {
  const pathname = usePathname();
  const router = useRouter();
  const [mounted, setMounted] = useState(false);
  // A server that does not yet apply the grouped project filter refuses the
  // scoped read (see assertGroupedProjectScope). Rather than show a broken
  // route, fall back to the flat project list, which is exactly what this
  // route served before the grouped mount. Once the scoped read succeeds, the
  // grouped list is the only body.
  const [groupedScopeUnavailable, setGroupedScopeUnavailable] = useState(false);
  const handleScopeUnavailable = useCallback(() => setGroupedScopeUnavailable(true), []);
  const [totals, setTotals] = useState<SessionTotals | null>(null);
  const [query, setQuery] = useState('');
  const lists = useListColumns();
  // The page is about one project, so no row names it.
  const columns = lists.columns.filter((column) => column !== ListColumn.Project);
  const { data, channelFault, connectionFault, refresh } = useChannel<SessionsPayload>(CHANNELS);

  useEffect(() => {
    setMounted(true);
  }, []);

  const raw = parseSessionsRoute(pathname);
  const projectHash = raw ? parseProjectHash(raw) : null;

  // A bare /sessions (or a malformed identity) has no project to show. Send the
  // reader Home rather than rendering an empty frame they cannot act on.
  useEffect(() => {
    if (!mounted) return;
    if (!projectHash) router.replace('/');
  }, [mounted, projectHash, router]);

  const all: SessionSummary[] = useMemo(() => data?.sessions ?? [], [data]);
  const scoped = useMemo(
    () => (projectHash ? all.filter((s) => s.projectHash === projectHash) : []),
    [all, projectHash],
  );

  // The payload carries the project NAME per session, so the heading can name
  // the project without a second request. With no sessions to read a name from
  // it falls back to a SHORT hash — an unabbreviated 64-character hash as an
  // <h1> wraps across lines and reads as breakage, while the short form still
  // identifies the project well enough to act on.
  const projectName = scoped[0]?.project ?? null;
  const label = useMemo(
    () => (projectName ? projectHeadings(all.map(recordedProject))(projectName) : (raw ? raw.slice(0, 8) : 'project')),
    [all, projectName, raw],
  );
  // No rows, no columns to choose.
  const empty = groupedScopeUnavailable ? scoped.length === 0 : totals !== null && totals.ordinarySessionTotal + totals.helperThreadTotal === 0;

  if (!mounted || (!projectHash && !raw)) {
    return (
      <div className="asb-page">
        <SkeletonList rows={5} label="Loading sessions" />
      </div>
    );
  }

  if (!projectHash) {
    return (
      <div className="asb-page">
        <p role="alert" className="text-base leading-relaxed text-danger">
          this project link is broken, so nothing was opened. taking you home…
        </p>
      </div>
    );
  }

  return (
    <div className="asb-page animate-fade-up">
      <Breadcrumbs items={[{ label: 'sessions', href: '/' }, { label }]} />

      <h1 className="iu-page-title iu-page-title-content page-title">
        {label}
      </h1>

      {channelFault && (
        <div className="flex flex-col items-start gap-3">
          <p role="alert" className="text-base leading-relaxed text-danger">
            Couldn&rsquo;t load sessions: <FaultText fault={channelFault} />
          </p>
          <Button variant="secondary" size="sm" onClick={refresh}>try again</Button>
        </div>
      )}

      {/* No payload yet — skeleton regardless of socket state. Gating this on
          `!connected` too left a CONNECTED-but-still-loading gap where none of
          the three branches rendered and the page went blank under the heading.
          A provider-wide connection fault does not render here: the app-level
          banner carries it, and this page keeps its skeleton. */}
      {!channelFault && data === undefined && <SkeletonList rows={5} label="Loading sessions" />}
      {!channelFault && data === undefined && isRetryableConnectionFault(connectionFault) && (
        <div className="mt-3">
          <Button variant="secondary" size="sm" onClick={refresh}>try again</Button>
        </div>
      )}

      {/* The project-scoped grouped list. It renders exactly the server's items
          and counts for THIS project; when the project has no sessions the
          section shows the ingest teaching state. A project scope the
          server did not apply is refused (see assertGroupedProjectScope) rather
          than showing another project's sessions, and this route then falls
          back to the flat project list. */}
      {data !== undefined && (
        <div className="home-board">
          <div className="home-toolbar">
            {groupedScopeUnavailable
              ? <SearchField label="search sessions" placeholder="search sessions" value={query} onChange={setQuery} />
              : <SessionTotalsLine totals={totals} />}
            {!empty && <div className="home-toolbar-menus">
              <ViewMenu alignEnd iconOnPhone icon={Layers}>{lists.choices(true)}</ViewMenu>
            </div>}
          </div>
          {!groupedScopeUnavailable ? (
            <GroupedSessionsSection
              variant={GroupedLocalVariant.Sessions}
              projectHash={projectHash}
              invalidationKey={data}
              label="sessions"
              columns={columns}
              onTotals={setTotals}
              onScopeUnavailable={handleScopeUnavailable}
              emptyState={<IngestTeach headline="no sessions indexed for this project yet" />}
            />
          ) : scoped.length > 0 ? (
            // A server that cannot scope the grouped read: the same rows, from
            // the sessions channel, without their helper threads.
            <AllSessions sessions={scoped} title="sessions" columns={columns} query={query} />
          ) : (
            <IngestTeach headline="no sessions indexed for this project yet" />
          )}
        </div>
      )}
    </div>
  );
}
