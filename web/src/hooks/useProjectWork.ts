'use client';

import { useCallback, useEffect, useState } from 'react';
import type { MetricsPrompt } from '@peasant-labs/fairtrade/analytics';
import { fetchProjectTasks, fetchReviewChanges } from '@/lib/api/map';
import { committedSessions, metricsPrompts } from '@/lib/adapters/metrics';
import type { ProjectHash } from '@/lib/navigation/projectRoutes';

/** The server answers with a project's latest prompts, and with no more than this many. */
export const PROJECT_PROMPTS_LIMIT = 500;

export interface ProjectWork {
  /** The project's prompts and the files each one edited; undefined until they are read. */
  prompts?: MetricsPrompt[];
  /** `prompts` are only the project's latest ones. */
  promptsCut: boolean;
  /** Which sessions are linked to a commit; undefined until it is known. */
  committed?: ReadonlyMap<string, boolean>;
  /** The prompts could not be read. */
  failed: boolean;
}

const NOTHING_READ: ProjectWork = { promptsCut: false, failed: false };

/**
 * What a project's own metrics page adds to the session list: the files its
 * prompts edited and which sessions are linked to a commit. The two reads are
 * independent, and neither holds up the rest of the page. Without the commits
 * the page leaves that total out; without the prompts it says so and offers to
 * read them again. A null project reads nothing.
 */
export function useProjectWork(projectHash: ProjectHash | null): ProjectWork & { retry: () => void } {
  const [work, setWork] = useState<ProjectWork>(NOTHING_READ);
  const [attempt, setAttempt] = useState(0);
  const retry = useCallback(() => setAttempt((count) => count + 1), []);

  useEffect(() => {
    setWork(NOTHING_READ);
    if (!projectHash) return undefined;
    let current = true;
    const add = (read: Partial<ProjectWork>) => { if (current) setWork((before) => ({ ...before, ...read })); };
    fetchProjectTasks(projectHash)
      .then((payload) => add({ prompts: metricsPrompts(payload), promptsCut: payload.tasks.length >= PROJECT_PROMPTS_LIMIT }))
      .catch(() => add({ failed: true }));
    fetchReviewChanges(projectHash)
      .then((payload) => add({ committed: committedSessions(payload) }))
      .catch(() => undefined);
    return () => { current = false; };
  }, [projectHash, attempt]);

  return { ...work, retry };
}
