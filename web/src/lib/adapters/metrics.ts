import type { MetricsPrompt, MetricsSession } from '@peasant-labs/fairtrade/analytics';
import type { QualitySession, SessionSummary } from '@/types/messages';
import type { DecodedProjectTasksPayload, DecodedReviewListPayload } from '@/lib/api/map';
import { displayProject, projectNameParts } from '@/lib/quality/utils';
import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';

const projectKeyOf = (session: SessionSummary): string => session.projectHash ?? session.project ?? '';

/**
 * The shortest name that still tells each project apart: `widget`, or
 * `acme/widget` when another project is also called `widget`, or the whole
 * label when even that repeats.
 */
export function projectLabels(sessions: readonly SessionSummary[]): ReadonlyMap<string, string> {
  const projects = new Map(sessions.map((session) => [projectKeyOf(session), session.project ?? '']));
  const labels = new Map<string, string>();
  let unnamed = [...projects];
  for (const nameOf of [
    (project: string) => projectNameParts(project).name,
    (project: string) => projectNameParts(project).withOwner,
  ]) {
    const uses = new Map<string, number>();
    for (const [, project] of unnamed) uses.set(nameOf(project), (uses.get(nameOf(project)) ?? 0) + 1);
    unnamed = unnamed.filter(([key, project]) => {
      if (uses.get(nameOf(project)) !== 1) return true;
      labels.set(key, nameOf(project));
      return false;
    });
  }
  for (const [key, project] of unnamed) labels.set(key, displayProject(project));
  return labels;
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
