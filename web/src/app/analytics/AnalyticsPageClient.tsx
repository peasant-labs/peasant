'use client';

import { useEffect, useMemo } from 'react';
import Link from 'next/link';
import { usePathname, useRouter } from 'next/navigation';
import { ArrowRight } from 'lucide-react';
import { NoMetricsYet, SessionMetrics } from '@peasant-labs/fairtrade/analytics';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { Disconnected, ConnectionStatus } from '@/components/ConnectionState';
import { DocsLink } from '@/components/DocsLink';
import { HarnessList } from '@/components/HarnessList';
import { IngestTeach } from '@/components/IngestTeach';
import { useChannel } from '@/contexts/WebSocketContext';
import { useProjectWork } from '@/hooks/useProjectWork';
import { isRetryableConnectionFault } from '@/lib/faults';
import { Button, FeedbackPanel } from '@/lib/ft-ui';
import { metricsSessions } from '@/lib/adapters/metrics';
import { SELECTION_ROUTE } from '@/lib/kickstart/entry';
import { METRICS_ROUTE, metricsHref, parseMetricsRoute, parseProjectHash, ProjectRouteKind, sessionsHref } from '@/lib/navigation/projectRoutes';
import { SkeletonList } from '@/lib/skeleton';
import { subscribe, type QualityPayload, type SessionsPayload } from '@/types/messages';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { FaultText } from '@/components/ServerText';

/** A project's own metrics; a session without a project hash has none, so its row links home. */
function projectHref(projectKey: string): string {
  const hash = parseProjectHash(projectKey);
  return hash ? metricsHref(hash) : '/';
}

/**
 * The metrics page, for every project at `/analytics` and for one at
 * `/analytics/{projectHash}`. The address stays /analytics, so links people kept
 * still open it.
 */
export function AnalyticsPageClient() {
  const router = useRouter();
  const route = parseMetricsRoute(usePathname());
  const projectHash = route.kind === ProjectRouteKind.Canonical ? route.projectHash : null;
  const unreadable = projectHash === null && route.kind !== ProjectRouteKind.Missing;
  const { data: listed, connected, channelFault, connectionFault, refresh } = useChannel<SessionsPayload>(subscribe.sessions());
  const { data: quality, channelFault: qualityFault } = useChannel<QualityPayload>(subscribe.quality());
  const { prompts, promptsCut, committed, failed: promptsFailed, retry } = useProjectWork(projectHash);
  const sessions = useMemo(
    () => metricsSessions(listed?.sessions ?? [], quality?.sessions ?? [], committed),
    [listed?.sessions, quality?.sessions, committed],
  );
  // the quality list only adds one total, so its failure costs that total and nothing else
  const waiting = listed === undefined || (quality === undefined && !qualityFault);

  // An address that names no project hash has no project to show, so it opens every project's page.
  useEffect(() => {
    if (unreadable) router.replace(METRICS_ROUTE);
  }, [unreadable, router]);

  // Nothing has arrived yet. A stopped app is the offline notice's story. This
  // channel's own topic error is a data failure the page states, with a retry.
  // A frame failure on a live socket is the app-level banner's story, and the
  // page can still ask this channel to read again. Once data HAS arrived, a
  // later disconnect shows a quiet stale-data strip instead.
  if (waiting) {
    const failed = connected && channelFault;
    return (
      <div className="asb-page">
        <h1 className="iu-page-title">metrics</h1>
        {!connected && <Disconnected />}
        {failed && <FeedbackPanel variant="error"><FaultText fault={channelFault} /></FeedbackPanel>}
        {connected && !failed && <SkeletonList rows={5} label="Loading metrics" />}
        {connected && (failed || isRetryableConnectionFault(connectionFault)) && (
          <div className="mt-3">
            <Button variant="secondary" size="sm" onClick={refresh}>try again</Button>
          </div>
        )}
      </div>
    );
  }

  const known = projectHash ? sessions.find((session) => session.projectKey === projectHash) : undefined;
  const label = projectHash ? known?.projectLabel || projectHash.slice(0, 8) : null;

  return (
    <div className="asb-page animate-fade-up" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      {channelFault && (
        <div className="mb-3 flex flex-col items-start gap-3">
          <FeedbackPanel variant="error"><FaultText fault={channelFault} /></FeedbackPanel>
          <Button variant="secondary" size="sm" onClick={refresh}>try again</Button>
        </div>
      )}
      {!connected && <ConnectionStatus connected={connected} hasData />}
      {projectHash && label ? (
        <>
          <SessionMetrics
            sessions={sessions}
            projectKey={projectHash}
            title={label}
            titleIsContent
            breadcrumb={<Breadcrumbs items={[{ label: 'metrics', href: METRICS_ROUTE }, { label }]} />}
            actions={<Link className="btn btn-secondary" href={sessionsHref(projectHash)}>sessions <ArrowRight size={14} aria-hidden="true" /></Link>}
            prompts={prompts}
            promptsCut={promptsCut}
            empty={<IngestTeach headline="no sessions indexed for this project yet" />}
          />
          {/* the server refuses this read for a project it does not know, and the empty page already says that */}
          {known && promptsFailed && (
            <div className="mt-6 flex flex-col items-start gap-3">
              <FeedbackPanel variant="error">the files edited in this project could not be read.</FeedbackPanel>
              <Button variant="secondary" size="sm" onClick={retry}>try again</Button>
            </div>
          )}
        </>
      ) : (
        <SessionMetrics
          sessions={sessions}
          projectHref={projectHref}
          onProjectOpen={(projectKey) => router.push(projectHref(projectKey))}
          LinkComponent={Link}
          empty={(
            <NoMetricsYet
              actions={(
                <>
                  <div className="metrics-harnesses"><HarnessList /></div>
                  <Link className="btn btn-primary" href={SELECTION_ROUTE}>index your sessions</Link>
                  <DocsLink topic="record" size="md">how indexing works</DocsLink>
                </>
              )}
            >
              Your metrics start with the first session indexed on this computer, from any of these harnesses. In Claude Code, the peasant plugin&rsquo;s <code>/peasant</code> indexes the session you are in.
            </NoMetricsYet>
          )}
        />
      )}
    </div>
  );
}
