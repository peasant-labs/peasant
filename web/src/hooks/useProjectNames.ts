import { useMemo, useRef } from 'react';
import { projectNames, type RecordedProject } from '@/lib/quality/projectNames';

const idOf = (recorded: RecordedProject) => recorded.join('\0');

/**
 * `projectNames` for a list that is read page by page. It remembers the
 * projects of the pages before, so a project on a later page never takes the
 * name another one had on an earlier page.
 */
export function useProjectNames(projects: readonly RecordedProject[]): (project: string) => string {
  const seen = useRef<ReadonlyMap<string, RecordedProject>>(new Map());
  const fresh = projects.filter((recorded) => !seen.current.has(idOf(recorded)));
  if (fresh.length > 0) seen.current = new Map([...seen.current, ...fresh.map((recorded) => [idOf(recorded), recorded] as const)]);
  const all = seen.current;
  return useMemo(() => projectNames(all.values()), [all]);
}
