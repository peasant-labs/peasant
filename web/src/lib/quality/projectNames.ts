import { decodeProjectPath, displayProject } from '@/lib/quality/utils';

/** The folder a project was recorded in; null for one that is named by its git remote or by a bare name. */
export function projectFolder(project: string): string | null {
  const path = decodeProjectPath(project);
  return displayProject(project) !== project && /[\\/]/.test(path) ? path : null;
}

/** A folder's last `count` parts. An encoded path has lost which dashes were slashes, so it has none to give. */
function folderTail(project: string, count: number): string {
  const parts = decodeProjectPath(project) === project ? project.split(/[\\/]/).filter(Boolean) : [];
  return parts.length >= count ? parts.slice(-count).join('/') : project;
}

/** Home's name for a project, without the host nearly every one shares. Any other host stays. */
const shortName = (project: string) => displayProject(project).replace(/^github\.com:/i, '');

function uses(names: Iterable<string>): ReadonlyMap<string, number> {
  const counts = new Map<string, number>();
  for (const name of names) counts.set(name, (counts.get(name) ?? 0) + 1);
  return counts;
}

/**
 * What to call each project of a list, so that no two read the same. A project
 * keeps the name home gives it, less github.com. Folders that share their last part are told
 * apart by the parts before it, as few as it takes, else by the whole path.
 */
export function projectNames(projects: Iterable<string>): (project: string) => string {
  const names = new Map([...new Set(projects)].map((project) => [project, shortName(project)]));
  for (let count = 2; ; count += 1) {
    const taken = uses(names.values());
    const shared = [...names].filter(([project, name]) => taken.get(name) !== 1 && name !== project);
    if (shared.length === 0) break;
    for (const [project] of shared) names.set(project, folderTail(project, count));
  }
  return (project) => names.get(project) ?? shortName(project);
}
