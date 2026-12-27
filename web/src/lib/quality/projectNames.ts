import { decodeProjectPath, displayProject, projectNameParts } from '@/lib/quality/utils';

/** The folder a project was recorded in; null for one that is named by its git remote or by a bare name. */
export function projectFolder(project: string): string | null {
  const path = decodeProjectPath(project);
  return displayProject(project) !== project && /[\\/]/.test(path) ? path : null;
}

/** The host nearly every project shares. It is the last thing said about one. */
const onGitHub = (project: string) => /^github\.com:/i.test(project);

/** What a project can be called, the shortest first and what was recorded last. */
function candidates(project: string): readonly string[] {
  const { name, withOwner } = projectNameParts(project);
  // Of two hosts with the same owner and name, the other one says its host first.
  if (withOwner !== name) return onGitHub(project) ? [name, withOwner, withOwner, project] : [name, withOwner, project];
  // A folder grows by the parts before its last one. An encoded path has lost
  // which dashes were slashes, so it has no such parts.
  const parts = decodeProjectPath(project) === project ? project.split(/[\\/]/).filter(Boolean) : [];
  const tails = parts.slice(1).map((_, index) => parts.slice(-(index + 2)).join('/'));
  return [name, ...tails, project];
}

/**
 * A project and a name it was recorded with. One project can have several: its
 * folders on this computer, or its folder in one read and its remote in another.
 */
export type RecordedProject = readonly [key: string, project: string];

/** Keys a session's project by its hash, else by its name. */
export const recordedProject = ({ projectHash, project = '' }: { projectHash?: string | null; project?: string }): RecordedProject => [projectHash || project, project];

/** Gives each project its first candidate, and moves those that read the same to their next one until none do. */
function tellApart(projects: Iterable<RecordedProject>, called: (project: string) => readonly string[]): (project: string) => string {
  const names = new Map<string, { from: readonly string[]; at: number }>();
  const byRecorded = new Map<string, { from: readonly string[]; at: number }>();
  for (const [key, project] of projects) {
    const name = names.get(key) ?? { from: called(project), at: 0 };
    names.set(key, name);
    byRecorded.set(project, name);
  }
  for (;;) {
    const uses = new Map<string, number>();
    for (const { from, at } of names.values()) uses.set(from[at], (uses.get(from[at]) ?? 0) + 1);
    const shared = [...names.values()].filter(({ from, at }) => uses.get(from[at]) !== 1 && at < from.length - 1);
    if (shared.length === 0) break;
    for (const name of shared) name.at += 1;
  }
  return (project) => {
    const name = byRecorded.get(project);
    return name ? name.from[name.at] : called(project)[0];
  };
}

/**
 * What to call each of these projects: the shortest name that no other one
 * has. A repository is its name, then its owner and name, then its host too; a
 * folder is its last part, then as many of the parts before it as it takes.
 */
export const projectNames = (projects: Iterable<RecordedProject>) => tellApart(projects, candidates);

/**
 * The same, for a place about the project itself: its own page and the list of
 * projects. A repository is named with its owner, and with any host but github.com.
 */
export const projectHeadings = (projects: Iterable<RecordedProject>) => tellApart(projects, (project) => {
  const { name, withOwner } = projectNameParts(project);
  return name === withOwner ? candidates(project) : onGitHub(project) ? candidates(project).slice(1) : [project];
});
