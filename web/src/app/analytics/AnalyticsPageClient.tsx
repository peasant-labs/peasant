'use client';

import { useMemo } from 'react';
import Link from 'next/link';
import { SessionMetrics } from '@peasant-labs/fairtrade/analytics';
import { Disconnected, ConnectionStatus } from '@/components/ConnectionState';
import { IngestTeach } from '@/components/IngestTeach';
import { useChannel } from '@/contexts/WebSocketContext';
import { isRetryableConnectionFault } from '@/lib/faults';
import { Button, FeedbackPanel } from '@/lib/ft-ui';
import { metricsSessions } from '@/lib/adapters/metrics';
import { parseProjectHash, sessionsHref } from '@/lib/navigation/projectRoutes';
import { SkeletonList } from '@/lib/skeleton';
import { subscribe, type QualityPayload, type SessionsPayload } from '@/types/messages';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { FaultText } from '@/components/ServerText';

/** A project's own page; a session without a project hash has none, so its row links home. */
function projectHref(projectKey: string): string {
  const hash = parseProjectHash(projectKey);
  return hash ? sessionsHref(hash) : '/';
}

/** The metrics page. Its address stays /analytics, so links people kept still open it. */
export function AnalyticsPageClient() {
  const { data: listed, connected, channelFault, connectionFault, refresh } = useChannel<SessionsPayload>(subscribe.sessions());
  const { data: quality, channelFault: qualityFault } = useChannel<QualityPayload>(subscribe.quality());
  const sessions = useMemo(
    () => metricsSessions(listed?.sessions ?? [], quality?.sessions ?? []),
    [listed?.sessions, quality?.sessions],
  );
  // the quality list only adds one total, so its failure costs that total and nothing else
  const waiting = listed === undefined || (quality === undefined && !qualityFault);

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

  return (
    <div className="asb-page animate-fade-up" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      {channelFault && (
        <div className="mb-3 flex flex-col items-start gap-3">
          <FeedbackPanel variant="error"><FaultText fault={channelFault} /></FeedbackPanel>
          <Button variant="secondary" size="sm" onClick={refresh}>try again</Button>
        </div>
      )}
      {!connected && <ConnectionStatus connected={connected} hasData />}
      <SessionMetrics sessions={sessions} projectHref={projectHref} LinkComponent={Link} empty={<IngestTeach />} />
    </div>
  );
}
