import { LocalPublicationState as SchemaLocalPublicationState, LocalSyncPublicationFilter as SchemaLocalSyncPublicationFilter, SyncStatus as SchemaSyncStatus } from '@peasant-labs/schema';
/**
 * The root page's session rows and their publish state, computed from the
 * sync summary and the publication each Home row carries. Nothing here
 * re-derives a server rule. Each function compares fields the server returned:
 *
 * - Published or not: the publication `state`.
 * - Auto: the publication `autoPublish` flag.
 * - New turns: a published session whose sync status is `updated`, meaning the
 *   server recorded turns after its last publish.
 */

import type { LocalPublication } from '@/lib/api/publications';
import type { LocalSyncSummary } from '@peasant-labs/schema';
import { AllLocalSyncPublicationFilters, isLocalSyncPublicationFilter, type LocalSyncPublicationFilter } from '@peasant-labs/schema';

/** The filters over the list, in the order the page shows them. */
export const PUBLISH_FILTERS = AllLocalSyncPublicationFilters;
export type PublishFilter = LocalSyncPublicationFilter;

/** The lowercase chrome label of each filter. */
export const PUBLISH_FILTER_LABELS: Readonly<Record<PublishFilter, string>> = {
  all: 'all',
  'not-published': 'not published',
  published: 'published',
  auto: 'automatic publishing on',
};

export function isPublishFilter(value: string): value is PublishFilter {
  return isLocalSyncPublicationFilter(value);
}

/** The fairtrade publish state label a row shows. */
export type RowPublishState = 'not-published' | 'published' | 'new-turns' | 'auto-publish';

/** One session the root list may show: its sync row and its publication row. */
export interface RootSessionRow {
  sync: LocalSyncSummary;
  publication: LocalPublication;
}

export function matchesPublishFilter(row: RootSessionRow, filter: PublishFilter): boolean {
  switch (filter) {
    case SchemaLocalSyncPublicationFilter.All:
      return true;
    case SchemaLocalSyncPublicationFilter.NotPublished:
      return row.publication.state === SchemaLocalPublicationState.Unpublished;
    case SchemaLocalSyncPublicationFilter.Published:
      return row.publication.state === SchemaLocalPublicationState.Published;
    case SchemaLocalSyncPublicationFilter.Auto:
      return row.publication.autoPublish;
  }
}

/** How many rows each filter lists. */
export function publishFilterCounts(rows: readonly RootSessionRow[]): Record<PublishFilter, number> {
  const counts: Record<PublishFilter, number> = { all: 0, 'not-published': 0, published: 0, auto: 0 };
  for (const row of rows) {
    for (const filter of PUBLISH_FILTERS) {
      if (matchesPublishFilter(row, filter)) counts[filter] += 1;
    }
  }
  return counts;
}

/** Whether a published session has turns its published copy does not. */
export function hasNewTurns(row: RootSessionRow): boolean {
  return row.publication.state === SchemaLocalPublicationState.Published && row.sync.syncStatus === SchemaSyncStatus.Updated;
}

/**
 * The state a row's label shows. A published session says so first, because
 * who can read it is the fact that matters; a session that is not published
 * yet but will be on the next push says automatic publishing is on, unless the
 * header of its group already says it for every session in it.
 */
export function rowPublishState(row: RootSessionRow, groupSaysAutomatic = false): RowPublishState {
  if (row.publication.state === SchemaLocalPublicationState.Published) {
    return hasNewTurns(row) ? 'new-turns' : 'published';
  }
  return row.publication.autoPublish && !groupSaysAutomatic ? 'auto-publish' : 'not-published';
}

/**
 * The groups whose every session publishes on its own. The header says so once
 * and its rows stop repeating it. A group where only some sessions do gets no
 * note, and those rows say it themselves.
 */
export function automaticGroups<Row extends RootSessionRow>(rows: readonly Row[], groupKeyOf: (row: Row) => string): ReadonlySet<string> {
  const automatic = new Map<string, boolean>();
  for (const row of rows) {
    const key = groupKeyOf(row);
    automatic.set(key, row.publication.autoPublish && automatic.get(key) !== false);
  }
  return new Set([...automatic].filter(([, every]) => every).map(([key]) => key));
}
