import type { MetricsSession } from '@peasant-labs/fairtrade/analytics';
import type { QualitySession, SessionSummary } from '@/types/messages';
import { displayProject } from '@/lib/quality/utils';
import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';

/**
 * The sessions the metrics page counts. The session list says when each one
 * started and in which harness; the quality list adds the tokens it wrote. A
 * session the quality list does not hold keeps no output tokens, and the page
 * then leaves that total out rather than undercount it.
 *
 * Which sessions made a commit is on neither list, so `commitCount` stays unset.
 */
export function metricsSessions(
  sessions: readonly SessionSummary[],
  quality: readonly Pick<QualitySession, 'id' | 'outputTokens'>[],
): MetricsSession[] {
  const written = new Map(quality.map((row) => [row.id, row.outputTokens]));
  return sessions.map((session) => ({
    id: session.id,
    startTime: session.startTime,
    harness: session.harness,
    projectKey: session.projectHash ?? session.project ?? '',
    projectLabel: displayProject(session.project ?? ''),
    durationMins: session.durationMins,
    totalTokens: session.totalTokens,
    outputTokens: written.get(session.id),
    turnCount: displayedTurnCount(session),
    toolCallCount: session.toolCallCount,
  }));
}
