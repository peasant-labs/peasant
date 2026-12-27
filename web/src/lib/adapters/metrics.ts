import type { MetricsPrompt, MetricsSession } from '@peasant-labs/fairtrade/analytics';
import type { QualitySession, SessionSummary } from '@/types/messages';
import type { DecodedProjectTasksPayload, DecodedReviewListPayload } from '@/lib/api/map';
import { projectNames, recordedProject } from '@/lib/quality/projectNames';
import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';

const projectKeyOf = (session: SessionSummary): string => session.projectHash ?? session.project ?? '';

/** What the page calls each project, by its key. */
export function projectLabels(sessions: readonly SessionSummary[]): ReadonlyMap<string, string> {
  const nameOf = projectNames(sessions.map(recordedProject));
  return new Map(sessions.map((session) => [projectKeyOf(session), nameOf(session.project ?? '')]));
}

/**
 * The sessions the metrics page counts. The session list says when each one
 * started and in which harness; the quality list adds the tokens it wrote. A
 * session the quality list does not hold keeps no output tokens. The page adds
 * up the others and says how many sessions that total covers.
 *
 * `committed` says which sessions are linked to a commit. Only a project's own
 * read knows that, so the page for every project passes none and shows no such
 * total. It says whether, not how many, and the total asks for no more.
 */
export function metricsSessions(
  sessions: readonly SessionSummary[],
  quality: readonly Pick<QualitySession, 'id' | 'outputTokens'>[],
  committed?: ReadonlyMap<string, boolean>,
): MetricsSession[] {
  const written = new Map(quality.map((row) => [row.id, row.outputTokens]));
  const labels = projectLabels(sessions);
  return sessions.map((session) => {
    const projectKey = projectKeyOf(session);
    const linked = committed?.get(session.id);
    return {
      id: session.id,
      startTime: session.startTime,
      harness: session.harness,
      projectKey,
      projectLabel: labels.get(projectKey) ?? '',
      durationMins: session.durationMins,
      totalTokens: session.totalTokens,
      outputTokens: written.get(session.id),
      turnCount: displayedTurnCount(session),
      toolCallCount: session.toolCallCount,
      commitCount: linked === undefined ? undefined : Number(linked),
    };
  });
}

/** A project's prompts and the files each one edited. */
export function metricsPrompts(payload: Pick<DecodedProjectTasksPayload, 'tasks'>): MetricsPrompt[] {
  return payload.tasks.map(({ sessionId, editedFiles }) => ({ sessionId, editedFiles }));
}

/** Which of a project's sessions are linked to a commit. */
export function committedSessions(payload: Pick<DecodedReviewListPayload, 'sessions'>): ReadonlyMap<string, boolean> {
  return new Map(payload.sessions.map((session) => [session.sessionId, session.hasCommitBinding]));
}
