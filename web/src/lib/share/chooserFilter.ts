import { closed } from '@peasant-labs/fairtrade/closed-value';
import { displayProject } from '@/lib/quality/utils';
import { sessionPreviewTitle } from './sessionLabel';
import type { ShareHierarchyProject, ShareSession, ShareStatus } from './types';

/**
 * What the publish chooser lists: a search over the sessions it already holds
 * and one status filter. It narrows the list on screen and decides nothing:
 * which sessions may be offered at all is the server's answer.
 */

/** The publish-state filters of the chooser. */
export const ChooserStatus = Object.freeze({
  All: closed('all', 'all'),
  NotPublished: closed('not-published', 'not published'),
  NeedsUpdate: closed('needs-update', 'needs update'),
  Published: closed('published', 'published'),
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

/** The publish state a row's label shows, or null for a status that is not one. */
export function chooserPublishState(status: ShareStatus): 'not-published' | 'new-turns' | 'published' | null {
  switch (status) {
    case 'new': return 'not-published';
    case 'updated': return 'new-turns';
    case 'shared': return 'published';
    case 'held':
    case 'error':
    case 'pushing':
      return null;
  }
}

/** The publish state each filter lists; null lists every session. */
const FILTER_STATES: Readonly<Record<ChooserStatus['wire'], ReturnType<typeof chooserPublishState>>> = {
  all: null,
  'not-published': 'not-published',
  'needs-update': 'new-turns',
  published: 'published',
};

function matchesStatus(session: ShareSession, status: ChooserStatus): boolean {
  const state = FILTER_STATES[status.wire];
  return state === null || chooserPublishState(session.shareStatus) === state;
}

/** The sessions the search and the status filter list, in their given order. */
export function filterChooserSessions<T extends ShareSession>(sessions: readonly T[], query: string, status: ChooserStatus): T[] {
  const needle = query.trim().toLowerCase();
  return sessions.filter((session) => matchesStatus(session, status) && (needle === ''
    || [sessionPreviewTitle(session.preview, session.id), session.preview, session.id, displayProject(session.projectName), session.provider]
      .some((text) => text.toLowerCase().includes(needle))));
}

/** One location and one branch say nothing the project row does not, so they get no rows of their own. */
export function isSingleBranchProject(project: ShareHierarchyProject): boolean {
  return project.locations.length === 1 && project.locations[0].branches.length === 1;
}
