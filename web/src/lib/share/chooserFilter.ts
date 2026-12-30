import { closed } from '@peasant-labs/fairtrade/closed-value';
import { displayProject } from '@/lib/quality/utils';
import { sessionTitle } from './sessionLabel';
import type { PublishStateLabelProps } from '@/lib/ft-ui';
import type { ShareHierarchyProject, ShareSession, ShareStatus } from './types';

type LabelState = PublishStateLabelProps['state'];

/** The publish state a row's label shows, or null for a status that is not one. */
const LABEL_STATES: Readonly<Record<ShareStatus, LabelState | null>> = {
  new: 'not-published',
  updated: 'new-turns',
  shared: 'published',
  held: null,
  error: null,
  pushing: null,
};

export function chooserPublishState(status: ShareStatus): LabelState | null {
  return LABEL_STATES[status];
}

/**
 * What the publish chooser lists: a search over the sessions it already holds
 * and one status filter. It narrows the list on screen and decides nothing:
 * which sessions may be offered at all is the server's answer.
 */

/** The publish-state filters of the chooser, each with the row state it lists; null lists every session. */
export const ChooserStatus = Object.freeze({
  All: closed('all', 'all', { lists: null }),
  NotPublished: closed('not-published', 'not published', { lists: LABEL_STATES.new }),
  NeedsUpdate: closed('needs-update', 'needs update', { lists: LABEL_STATES.updated }),
  Published: closed('published', 'published', { lists: LABEL_STATES.shared }),
} as const);
export type ChooserStatus = (typeof ChooserStatus)[keyof typeof ChooserStatus];

export const ALL_CHOOSER_STATUSES = Object.freeze([
  ChooserStatus.All,
  ChooserStatus.NotPublished,
  ChooserStatus.NeedsUpdate,
  ChooserStatus.Published,
] as const);

type MissingChooserStatus = Exclude<ChooserStatus, (typeof ALL_CHOOSER_STATUSES)[number]>;
const _allChooserStatuses: MissingChooserStatus extends never ? true : never = true;

export function parseChooserStatus(raw: unknown): ChooserStatus {
  return ALL_CHOOSER_STATUSES.find((member) => member.wire === raw) ?? ChooserStatus.All;
}

function matchesStatus(session: ShareSession, status: ChooserStatus): boolean {
  return status.lists === null || chooserPublishState(session.shareStatus) === status.lists;
}

/** The sessions the search and the status filter list, in their given order. `projectName` is what the list calls a project. */
export function filterChooserSessions<T extends ShareSession>(sessions: readonly T[], query: string, status: ChooserStatus, projectName: (project: string) => string): T[] {
  const needle = query.trim().toLowerCase();
  return sessions.filter((session) => matchesStatus(session, status) && (needle === ''
    || [sessionTitle(session), session.preview, session.id, displayProject(session.projectName), projectName(session.projectName), session.provider]
      .some((text) => text.toLowerCase().includes(needle))));
}

/** One location and one branch say nothing the project row does not, so they get no rows of their own. */
export function isSingleBranchProject(project: ShareHierarchyProject): boolean {
  return project.locations.length === 1 && project.locations[0].branches.length === 1;
}
