'use client';

import { useMemo, useState, type ReactNode } from 'react';
import { Repeat } from 'lucide-react';
import { LocalPublicationState } from '@peasant-labs/schema';
import type { PageSize } from '@peasant-labs/schema';
import {
  ColumnAlign,
  NO_DATA_ATTRIBUTES,
  ProviderName,
  PublishStateLabel,
  TranscriptLibraryTable,
  TranscriptRowTitle,
  type TranscriptLibraryColumn,
} from '@/lib/ft-ui';
import { ALL_HOME_GROUP_BYS, HomeGroupBy } from '@/components/home/homeColumns';
import { familyRowId, figureColumns, NOT_RECORDED, ProjectName, SessionTitle } from '@/components/sessions/sessionRow';
import { usePublications } from '@/hooks/usePublications';
import { useTopOnPage } from '@/hooks/useTopOnPage';
import type { LocalPublication } from '@/lib/api/publications';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { ArtifactIdentityLine } from '@/lib/identity/ArtifactIdentityLine';
import { ArtifactIdentityRole, formatArtifactIdentity, listedOwner } from '@/lib/identity/artifactIdentity';
import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';
import { ListColumn } from '@/lib/sessions/listColumns';
import type { SessionName } from '@/lib/sessionName';
import { PUBLISH_FILTER_LABELS } from '@/lib/home/publishState';
import { groupLabelOf, isGroupIn } from '@/lib/table/groupIds';
import type { SessionSummary } from '@/types/messages';
import '@/app/home.css';
import './sessionTable.css';

/** One line of the list. */
export interface SessionTableRow {
  /** Unique in the table. A session listed twice, once under its owner, has two keys. */
  readonly key: string;
  readonly depth: number;
  /** The project it is listed under; null for a line no project holds. */
  readonly groupKey: string | null;
  /** Null for a line that is no session: `standIn` then takes the title's place. */
  readonly session: SessionSummary | null;
  readonly standIn?: ReactNode;
  readonly name: SessionName | null;
  /** The turn the row quotes: the title opens the session there. */
  readonly turn?: number;
  /** What belongs to the row but not on its line. */
  readonly more?: ReactNode;
}

export interface SessionTableProps {
  caption: string;
  rows: readonly SessionTableRow[];
  /** Changes when the host read its sessions again; the publish state is then read again too. */
  revision: unknown;
  columns: readonly ListColumn[];
  /** True to list the sessions under their projects. The project column is then left out. */
  grouped?: boolean;
  /** What a project is called: by its group key where the rows are grouped, else by its recorded name. */
  projectName: (project: string) => string;
  /** Group labels by qualified id, for a grouped list. */
  groupLabels?: ReadonlyMap<string, string>;
  nextGroupKeys?: readonly string[] | null;
  continuedGroupKeys?: readonly string[] | null;
  page: { index: number; size: PageSize; total: number };
  onPageChange: (page: number) => void;
  onPageSizeChange: (size: PageSize) => void;
}

const FIGURES = figureColumns<SessionTableRow>(({ session }) => session && {
  turns: displayedTurnCount(session),
  minutes: session.durationMins,
  startTime: session.startTime,
  tokens: session.totalTokens,
});

const startFormat = new Intl.DateTimeFormat(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });

function startedText({ startTime }: SessionSummary): string | null {
  const started = Date.parse(startTime);
  return Number.isNaN(started) ? null : startFormat.format(started);
}

/**
 * The publish state, where there is one worth saying: not published is the
 * ordinary state. Its place is kept free in every row, so nothing moves when
 * the state arrives after the rows, so both states are one short word.
 */
function publishState(publication: LocalPublication | undefined): ReactNode {
  if (publication === undefined) return null;
  if (publication.state === LocalPublicationState.Published) return <PublishStateLabel state="published" />;
  if (!publication.autoPublish) return null;
  return (
    <span className="pub-state pub-state-auto-publish" title={PUBLISH_FILTER_LABELS.auto}>
      <Repeat className="pub-state-icon" aria-hidden="true" />
      <span className="pub-state-text" aria-hidden="true">automatic</span>
      <span className="sr-only">{PUBLISH_FILTER_LABELS.auto}</span>
    </span>
  );
}

/** The recorded owner, when it is not this computer, and what else belongs to the row. */
function moreOf({ session, more }: SessionTableRow): ReactNode {
  const owner = listedOwner(session?.owner);
  const owned = formatArtifactIdentity(ArtifactIdentityRole.Owner, owner) !== null;
  if (!owned && !more) return null;
  return (
    <div className="home-session-more">
      {owned && <ArtifactIdentityLine role={ArtifactIdentityRole.Owner} identity={owner} className="home-session-note" maskProps={feedbackMaskProps(MaskCategory.TranscriptContent)} />}
      {more}
    </div>
  );
}

const NO_LABELS: ReadonlyMap<string, string> = new Map();

/**
 * A page of sessions, one line each, drawn with home's row. The host reads the
 * sessions and owns the page and the columns; the table reads only the publish
 * state: once for the rows it was given, and again when that can have changed.
 */
export function SessionTable({ caption, rows, revision, columns: shown, grouped = false, projectName, groupLabels = NO_LABELS, nextGroupKeys = null, continuedGroupKeys = null, page, onPageChange, onPageSizeChange }: SessionTableProps) {
  const publications = usePublications(useMemo(() => rows.flatMap(({ session }) => session?.id ?? []), [rows]), revision);
  const [collapsed, setCollapsed] = useState<readonly string[]>([]);
  const top = useTopOnPage<HTMLDivElement>(page.index);

  const columns = useMemo<TranscriptLibraryColumn<SessionTableRow, ListColumn>[]>(() => [
    {
      id: ListColumn.Session,
      label: ListColumn.Session.label,
      align: ColumnAlign.Start,
      render: ({ key, depth, session, standIn, name, turn }) => session ? (
        <SessionTitle
          id={session.id}
          harness={session.harness}
          projectHash={session.projectHash}
          name={name}
          turn={turn}
          lateStatus={publishState(publications.get(session.id))}
          domId={depth > 0 ? familyRowId(key) : undefined}
          data-session-id={session.id}
        />
      ) : <TranscriptRowTitle title={standIn} id={depth > 0 ? familyRowId(key) : undefined} />,
    },
    {
      id: ListColumn.Project,
      label: ListColumn.Project.label,
      align: ColumnAlign.Start,
      unit: ({ session }) => (session ? '' : null),
      render: ({ session }) => session && (session.project
        ? <ProjectName className="libt-name" project={session.project} name={projectName(session.project)} />
        : <span className="libt-name">{NOT_RECORDED}</span>),
    },
    FIGURES.Turns,
    FIGURES.Duration,
    FIGURES.When,
    FIGURES.Tokens,
    {
      id: ListColumn.Harness,
      label: ListColumn.Harness.label,
      align: ColumnAlign.Start,
      unit: ({ session }) => (session ? '' : null),
      render: ({ session }) => session && <span className="whitespace-nowrap"><ProviderName harness={session.harness} /></span>,
    },
    {
      id: ListColumn.Inputs,
      label: ListColumn.Inputs.label,
      align: ColumnAlign.End,
      numeric: true,
      unit: ({ session }) => session?.inputSubmissionCount == null ? null : session.inputSubmissionCount === 1 ? 'input submission' : 'input submissions',
      render: ({ session }) => session && (session.inputSubmissionCount?.toLocaleString('en-US') ?? NOT_RECORDED),
    },
    {
      id: ListColumn.Started,
      label: ListColumn.Started.label,
      align: ColumnAlign.End,
      numeric: true,
      unit: ({ session }) => (session && startedText(session) !== null ? '' : null),
      render: ({ session }) => session && (startedText(session) ?? NOT_RECORDED),
    },
  ], [publications, projectName]);

  const groupBy = grouped ? HomeGroupBy.Project : HomeGroupBy.None;
  return (
    <div ref={top} className="home-list session-table">
      <TranscriptLibraryTable<SessionTableRow, HomeGroupBy, ListColumn>
        caption={caption}
        rows={rows}
        rowKey={({ key }) => key}
        columns={grouped ? columns.filter(({ id }) => id !== ListColumn.Project) : columns}
        groupBy={groupBy}
        groupByOptions={ALL_HOME_GROUP_BYS}
        groupKeys={({ groupKey }) => (grouped && groupKey !== null ? [groupKey] : [])}
        groupLabel={(id) => groupLabelOf(id, groupBy, groupLabels)}
        groupHeaderProps={(id) => (isGroupIn(id, HomeGroupBy.Project) ? feedbackMaskProps(MaskCategory.TranscriptContent) : NO_DATA_ATTRIBUTES)}
        nextGroupKeys={grouped ? nextGroupKeys : null}
        continuedGroupKeys={grouped ? continuedGroupKeys : null}
        page={page}
        viewState={{ groupBy, visibleColumns: shown, collapsed }}
        onViewStateChange={(next) => setCollapsed(next.collapsed)}
        oneLine
        tools={false}
        rowDepth={({ depth }) => depth}
        rowMore={moreOf}
        onPageChange={onPageChange}
        onPageSizeChange={onPageSizeChange}
      />
    </div>
  );
}
