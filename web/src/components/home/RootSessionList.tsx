'use client';
import { LocalPublicationState as SchemaLocalPublicationState, LocalSyncPublicationFilter as SchemaLocalSyncPublicationFilter } from '@peasant-labs/schema';

import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';
import { useMemo } from 'react';
import type { useHomeSessions } from '@/hooks/useHomeSessions';
import { SkeletonList } from '@/lib/skeleton';
import { IngestTeach } from '@/components/IngestTeach';
import { Zap } from 'lucide-react';
import {
  Button,
  ColumnAlign,
  groupKeysFor,
  PublishStateLabel,
  NO_DATA_ATTRIBUTES,
  TranscriptLibraryTable,
  type TranscriptLibraryColumn,
} from '@/lib/ft-ui';
import { sessionName } from '@/lib/sessionName';
import type { PageSize } from '@peasant-labs/schema';
import {
  ALL_HOME_GROUP_BYS,
  HomeColumn,
  HomeGroupBy,
  type HomeSavedView,
} from './homeColumns';
import { usePublicationAudience } from '@/hooks/usePublicationAudience';
import {
  automaticGroups,
  hasNewTurns,
  rowPublishState,
  PUBLISH_FILTER_LABELS,
  type PublishFilter,
  type RootSessionRow,
} from '@/lib/home/publishState';
import { familyRowId, figureColumns, SessionFamily, SessionTitle } from '@/components/sessions/sessionRow';
import { useTopOnPage } from '@/hooks/useTopOnPage';
import { displayProject } from '@/lib/quality/utils';
import { groupLabelOf, isGroupIn, qualifiedGroupId } from '@/lib/table/groupIds';
import { conditionalFeedbackMaskProps, feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { ArtifactIdentityLine } from '@/lib/identity/ArtifactIdentityLine';
import { ArtifactIdentityRole, formatArtifactIdentity, listedOwner } from '@/lib/identity/artifactIdentity';

const EMPTY_FILTER_COPY: Readonly<Record<PublishFilter, string>> = {
  all: 'no session to list here.',
  'not-published': 'every session here is published.',
  published: 'nothing here is published yet.',
  auto: 'no session here publishes automatically.',
};

type SessionListRow = RootSessionRow & { id: string; depth: number; groupKey: string };

const FIGURES = figureColumns<SessionListRow>(({ sync }) => ({
  turns: displayedTurnCount(sync),
  minutes: Number(sync.durationMs) / 60_000,
  startTime: sync.startTime,
  tokens: sync.totalTokens,
}));

const NO_CHILDREN: ReadonlyMap<string, readonly RootSessionRow[]> = new Map();

export interface RootSessionListProps {
  rows: readonly RootSessionRow[];
  childGroups?: ReadonlyMap<string, readonly RootSessionRow[]>;
  /** sessionId -> generated title supplied with the bounded page. */
  titles: ReadonlyMap<string, string>;
  /** sessionId -> first prompt, for sessions without a generated title. */
  previews: ReadonlyMap<string, string>;
  home: ReturnType<typeof useHomeSessions>;
  /** The publish-state filter the page set; it picks the empty copy. */
  filter: PublishFilter;
  /** The one-based page the URL carries. */
  page: number;
  /** The page size the URL carries. */
  pageSize: PageSize;
  /** The one saved view: URL grouping plus device columns and open groups. */
  viewState: HomeSavedView;
  /** The server's total for the current scope. */
  total: number;
  /** The groups the reader closed. The host owns the device storage. */
  onCollapsedChange: (collapsed: readonly string[]) => void;
  onPageChange: (page: number) => void;
  onPageSizeChange: (size: PageSize) => void;
  loading?: boolean;
}

/**
 * The root page's session list: one shared table row per session with its
 * publish state, paged by the server's offset page.
 *
 * The table owns the group headers, the continuation rows, and the numbered
 * pager. This host supplies the rows, the column renderers, the bare project
 * keys, and the page; home's view menu owns the grouping and the columns. The URL carries the page; the
 * server sends the total, so the pager numbers the whole scope instead of the
 * pages read so far. A request past the last page comes back clamped, and the
 * host rewrites the URL to the page the server served.
 */
export function RootSessionList({
  rows,
  childGroups = NO_CHILDREN,
  titles,
  previews,
  home,
  filter,
  page,
  pageSize,
  total,
  viewState,
  onCollapsedChange,
  onPageChange,
  onPageSizeChange,
  loading,
}: RootSessionListProps) {
  const expandedGroups = home.expanded;
  const reading = home.loading;
  const last = Math.max(1, Math.ceil(total / pageSize));
  const current = Math.min(Math.max(1, page), last);
  const visible = rows;
  const top = useTopOnPage<HTMLElement>(current);

  const grouped = viewState.groupBy === HomeGroupBy.Project;
  // A status worth saying sits beside the title, unless its own column says every one.
  const statusColumn = viewState.visibleColumns.includes(HomeColumn.State);

  /**
   * A row's grouping key. A child row follows its parent's group even when the
   * child was recorded under another project: the family is one unit and the
   * table must not separate a subagent from the session that spawned it.
   */
  const projectKeyOf = (row: RootSessionRow) => row.sync.projectHash || row.sync.projectName || 'unknown';

  // Depth-first within one project: every child follows its parent. The table
  // stable-partitions by group key, so a page ordered A1, B1, A2 renders A1, A2
  // under project A and B1 under project B. No project row is emitted here: the
  // shared table owns every group header and continuation row.
  const renderRows = useMemo(() => {
    const out: SessionListRow[] = [];
    const visited = new Set<string>();
    const walk = (row: RootSessionRow, depth: number, groupKey: string) => {
      if (visited.has(row.sync.id)) return;
      visited.add(row.sync.id);
      out.push({ ...row, id: row.sync.id, depth, groupKey });
      if (!expandedGroups.has(row.sync.id)) return;
      for (const child of childGroups.get(row.sync.id) ?? []) walk(child, depth + 1, groupKey);
    };
    for (const row of visible) walk(row, 0, projectKeyOf(row));
    return out;
  }, [visible, childGroups, expandedGroups]);

  const publishedOnScreen = useMemo(
    () => renderRows.filter((row) => row.publication.state === SchemaLocalPublicationState.Published).map((row) => row.id),
    [renderRows],
  );
  const audience = usePublicationAudience(publishedOnScreen, rows);
  const childCounts = useMemo(() => {
    const all = [...(home.rootPage?.items ?? []), ...[...home.children.values()].flatMap(group => group.pages.flatMap(page => page.items))];
    return new Map(all.map(row => [row.sync.id, row.childCount]));
  }, [home.rootPage, home.children]);

  // The label map covers the page, its continuation, and the previous page so a
  // continued group and a next-page group resolve the same project name. The
  // key is the qualified id the table passes to `groupLabel`.
  const projectLabels = useMemo(() => {
    const labels = new Map<string, string>();
    const remember = (row: RootSessionRow) => {
      const key = qualifiedGroupId(HomeGroupBy.Project, projectKeyOf(row));
      if (!labels.has(key)) labels.set(key, displayProject(row.sync.projectName));
    };
    for (const row of visible) remember(row);
    for (const row of home.rootPage?.nextItems ?? []) remember(row);
    for (const row of home.previousPage?.items ?? []) remember(row);
    return labels;
  }, [visible, home.rootPage, home.previousPage]);

  const automatic = useMemo(
    () => (grouped ? automaticGroups(renderRows, (row) => qualifiedGroupId(HomeGroupBy.Project, row.groupKey)) : new Set<string>()),
    [grouped, renderRows],
  );

  const groupIsAutomatic = (row: SessionListRow) => automatic.has(qualifiedGroupId(HomeGroupBy.Project, row.groupKey));
  const stateOf = (row: SessionListRow) => {
    const state = rowPublishState(row, groupIsAutomatic(row));
    const published = row.publication.state === SchemaLocalPublicationState.Published;
    const { readers = 0, waiting = 0 } = (published && audience.get(row.id)) || {};
    // Nobody in a collective reads it until one of them approves. New turns come
    // first: they are the reader's to send, as the transcript's publish bar says.
    if (!hasNewTurns(row) && readers === 0 && waiting > 0) return <PublishStateLabel state="waits-approval" />;
    // No approved collective is not an audience to count: "published, 0
    // collectives" read as hidden. The label then names the state alone, as
    // the transcript's publish bar does.
    return <PublishStateLabel state={state} collectives={readers || undefined} />;
  };

  /**
   * What a row says besides its line: the recorded teammate and owner, another
   * project than its group's, and its subagents. Most rows have none of it.
   */
  const moreOf = (row: SessionListRow) => {
    const { teammate } = row.sync;
    const owner = listedOwner(row.sync.owner);
    // A subagent may run in another project than the group it is listed under.
    const elsewhere = grouped && projectKeyOf(row) !== row.groupKey;
    const childCount = childCounts.get(row.id) ?? 0;
    if (!teammate && formatArtifactIdentity(ArtifactIdentityRole.Owner, owner) === null && !elsewhere && childCount === 0) return null;
    const children = childGroups.get(row.id) ?? [];
    const group = home.children.get(row.id);
    const expanded = expandedGroups.has(row.id);
    return (
      <div className="home-session-more">
        {teammate && (
          <span className="home-session-note" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
            teammate {teammate.name}, {teammate.team}
          </span>
        )}
        <ArtifactIdentityLine role={ArtifactIdentityRole.Owner} identity={owner} className="home-session-note" maskProps={feedbackMaskProps(MaskCategory.TranscriptContent)} />
        {elsewhere && <span className="home-session-note">in <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{displayProject(row.sync.projectName)}</span></span>}
        {childCount > 0 && <SessionFamily id={`home-children-${row.id}`} data-session-group={row.id} word="subagents" count={childCount} rows={children.map(child => child.sync.id)} expanded={expanded} onToggle={() => home.toggle(row.id)}>
          <div className="flex items-center gap-2" role="status">
            {group?.loading && 'loading subagents…'}
            {group?.error != null && <Button variant="secondary" size="sm" onClick={() => home.retryChild(row.id)}>retry subagents</Button>}
            {(group?.pages.at(-1)?.nextItems.length ?? 0) > 0 && <Button variant="secondary" size="sm" disabled={group?.loading} onClick={() => home.more(row.id)}>load more subagents</Button>}
          </div>
        </SessionFamily>}
      </div>
    );
  };

  const columns = useMemo<TranscriptLibraryColumn<SessionListRow, HomeColumn>[]>(() => [
    {
      id: HomeColumn.Session,
      label: 'session',
      align: ColumnAlign.Start,
      render: (row) => {
        // Not published is the ordinary state, so it goes unsaid.
        const ordinary = row.publication.state === SchemaLocalPublicationState.Unpublished && (!row.publication.autoPublish || groupIsAutomatic(row));
        const child = row.depth > 0;
        return (
          <SessionTitle
            id={row.id}
            harness={row.sync.harness}
            projectHash={row.sync.projectHash}
            name={sessionName(titles.get(row.id), previews.get(row.id))}
            status={statusColumn || ordinary ? null : stateOf(row)}
            domId={child ? familyRowId(row.id) : undefined}
            data-session-id={child ? undefined : row.id}
            data-session-group-child={child ? row.id : undefined}
          />
        );
      },
    },
    {
      id: HomeColumn.Project,
      label: 'project',
      align: ColumnAlign.Start,
      render: (row) => (
        <span className="libt-name" {...conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, Boolean(row.sync.projectName))}>
          {displayProject(row.sync.projectName)}
        </span>
      ),
    },
    FIGURES.Turns,
    FIGURES.Duration,
    FIGURES.When,
    {
      id: HomeColumn.State,
      label: 'status',
      align: ColumnAlign.Start,
      render: (row) => stateOf(row),
    },
    FIGURES.Tokens,
  ], [titles, previews, audience, automatic, statusColumn]);

  // The group header already names the project, so its column shows only when
  // nothing groups the rows.
  const shownColumns = useMemo(
    () => grouped ? columns.filter((column) => column.id !== HomeColumn.Project) : columns,
    [columns, grouped],
  );
  const groupKeys = (row: SessionListRow) => grouped ? [row.groupKey] : [];
  const nextGroupKeys = grouped && home.rootPage
    ? groupKeysFor(home.rootPage.nextItems, row => [projectKeyOf(row)])
    : null;
  const continuedGroupKeys = grouped && home.previousPage
    ? groupKeysFor(home.previousPage.items, row => [projectKeyOf(row)])
    : null;

  return (
    <section ref={top} aria-label="sessions" aria-busy={reading || undefined} className="home-list" data-root-session-list="true">
      {loading && visible.length === 0 ? <SkeletonList rows={6} label="Loading your sessions" /> : visible.length === 0 && filter === SchemaLocalSyncPublicationFilter.All && total === 0 ? (
        // Nothing indexed at all: say so, and link to the docs that explain indexing.
        <IngestTeach />
      ) : visible.length === 0 ? (
        <p className="home-empty">{current > 1 ? 'no sessions on this page.' : EMPTY_FILTER_COPY[filter]}</p>
      ) : (
        <TranscriptLibraryTable<SessionListRow, HomeGroupBy, HomeColumn>
          caption="sessions on this computer"
          rows={renderRows}
          rowKey={(row) => row.id}
          columns={shownColumns}
          groupBy={viewState.groupBy}
          groupByOptions={ALL_HOME_GROUP_BYS}
          groupKeys={groupKeys}
          groupLabel={(id) => groupLabelOf(id, viewState.groupBy, projectLabels)}
          groupHeaderProps={(groupId) =>
            isGroupIn(groupId, HomeGroupBy.Project)
              ? feedbackMaskProps(MaskCategory.TranscriptContent)
              : NO_DATA_ATTRIBUTES
          }
          groupNote={(groupId) => (automatic.has(groupId) ? <><Zap aria-hidden="true" /> {PUBLISH_FILTER_LABELS.auto}</> : null)}
          nextGroupKeys={nextGroupKeys}
          continuedGroupKeys={continuedGroupKeys}
          page={{ index: home.rootPage?.page ?? current, size: home.rootPage?.perPage ?? pageSize, total: home.rootPage?.total ?? total }}
          viewState={viewState}
          onViewStateChange={(next) => onCollapsedChange(next.collapsed)}
          oneLine
          tools={false}
          rowDepth={(row) => row.depth}
          rowMore={moreOf}
          onPageChange={onPageChange}
          onPageSizeChange={onPageSizeChange}
        />
      )}
    </section>
  );
}
