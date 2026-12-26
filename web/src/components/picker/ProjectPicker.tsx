"use client";

import { useMemo } from "react";
import type { ReactNode } from "react";
import Link from "next/link";
import { ALL_HOME_GROUP_BYS, HomeGroupBy } from "@/components/home/homeColumns";
import { NOT_RECORDED } from "@/components/sessions/sessionRow";
import { closed } from "@peasant-labs/fairtrade/closed-value";
import { projectFolder, projectNames } from "@/lib/quality/projectNames";
import { Skeleton } from "@/lib/skeleton";
import { ColumnAlign, TranscriptLibraryTable, type TranscriptLibraryColumn } from "@/lib/ft-ui";
import type { DecodedProjectSummariesPayload } from '@/lib/api/map';
import type { SessionSummary } from "@/types/messages";
import { formatRelative } from "@/app/review/[[...segments]]/format";
import {
  UNASSIGNED_PROJECT,
  resolveProjectHash,
} from "@/app/review/[[...segments]]/sessions";
import { mapHref, parseProjectHash, reviewHref, sessionsHref } from "@/lib/navigation/projectRoutes";
import { conditionalFeedbackMaskProps, feedbackMaskProps } from "@/lib/feedback/masking";
import { MaskCategory } from "@/lib/feedback/types";
import "@/app/home.css";
import "./projectPicker.css";

/**
 * The ONE project picker, shared by Home (`/`) and the Map picker (`/map`).
 * Before this, the two surfaces drew the same projects with different columns,
 * headers, sorting and filter thresholds. Now both
 * render identical rows — only the row's destination route differs.
 */

/** A bare home directory (e.g. /Users/sampleuser) isn't really a project. */
export function isHomeFolder(name: string): boolean {
  return name === "~" || /^[/\\](Users|home)[/\\][^/\\]+[/\\]?$/.test(name);
}

export interface PickerRow {
  /** The project as it was recorded. `projectNames` says what a list calls it. */
  name: string;
  /** Opaque projectHash for the REST calls; null when unresolvable. */
  hash: string | null;
  sessions: number;
  /** null = stat unavailable (summaries still loading or failed). */
  recordedFiles: number | null;
  totalFiles: number | null;
  lastWorkMs: number | null;
  openChanges: number | null;
}

/** Canonical row order: most-recently-worked first, then by session count —
 *  the active project (the one you're in) floats to the top on both surfaces. */
function byRecency(a: PickerRow, b: PickerRow): number {
  return (b.lastWorkMs ?? 0) - (a.lastWorkMs ?? 0) || b.sessions - a.sessions;
}

/** Picker rows from the summary endpoint (full stats). Only reads `projects`
 * (never `selection`), so callers that don't have selection-state handy can
 * pass just that field. */
export function rowsFromSummaries(payload: Pick<DecodedProjectSummariesPayload, 'projects'>): PickerRow[] {
  return payload.projects
    .map((p) => ({
      name: p.project,
      hash: p.projectHash,
      sessions: p.sessions,
      recordedFiles: p.recordedFiles,
      totalFiles: p.totalFiles,
      lastWorkMs: p.lastWorkMs ?? null,
      openChanges: p.openChanges,
    }))
    .sort(byRecency);
}

/**
 * Fallback rows from the sessions WS channel while the summary fetch is in
 * flight or failed: session counts and last-work are real (derived from the
 * channel); recorded coverage and open changes are unavailable (—).
 */
export function rowsFromSessions(sessions: SessionSummary[]): PickerRow[] {
  const byName = new Map<string, { sessions: number; lastWorkMs: number | null }>();
  for (const s of sessions) {
    const name = s.project ?? UNASSIGNED_PROJECT;
    const parsed = Date.parse(s.startTime);
    const startMs = Number.isNaN(parsed) ? null : parsed;
    const existing = byName.get(name);
    if (!existing) {
      byName.set(name, { sessions: 1, lastWorkMs: startMs });
    } else {
      existing.sessions++;
      if (startMs !== null && (existing.lastWorkMs === null || startMs > existing.lastWorkMs)) {
        existing.lastWorkMs = startMs;
      }
    }
  }
  return Array.from(byName.entries())
    .map(([name, agg]) => ({
      name,
      hash: resolveProjectHash(sessions, name),
      sessions: agg.sessions,
      recordedFiles: null,
      totalFiles: null,
      lastWorkMs: agg.lastWorkMs,
      openChanges: null,
    }))
    .sort(byRecency);
}

const DEST = {
  changes: {
    href: reviewHref,
    aria: (label: string) => `Open the changes of ${label}`,
  },
  sessions: {
    href: sessionsHref,
    aria: (label: string) => `Open the sessions of ${label}`,
  },
  map: {
    href: mapHref,
    aria: (label: string) => `Open the map of ${label}`,
  },
} as const;

function coverageAccessibleName(row: PickerRow): string {
  return row.recordedFiles !== null && row.totalFiles !== null && row.totalFiles > 0
    ? `${row.recordedFiles} of ${row.totalFiles} ${row.totalFiles === 1 ? "file" : "files"} from sessions`
    : "file counts unavailable";
}

/** The columns of the project list. */
const ProjectColumn = Object.freeze({
  Project: closed("project", "project"),
  Sessions: closed("sessions", "sessions"),
  Files: closed("files", "files from sessions"),
  Branches: closed("branches", "unmerged branches"),
  When: closed("when", "last worked"),
} as const);
type ProjectColumn = (typeof ProjectColumn)[keyof typeof ProjectColumn];

/** The amber bar under a count: the same share, at a glance. */
function CoverageBar({ recorded, total }: { recorded: number; total: number }) {
  return (
    <span className="block h-1 w-16 border border-rule bg-surface-hover overflow-hidden" aria-hidden>
      <span className="block h-full bg-amber" style={{ width: `${Math.min(100, Math.round((recorded / total) * 100))}%` }} />
    </span>
  );
}

const hasCoverage = (row: PickerRow) => row.recordedFiles !== null && row.totalFiles !== null && row.totalFiles > 0;
const rowKeyOf = (row: PickerRow) => row.hash ?? row.name;

/** A project's name, and its folder where the name comes from one. */
function ProjectName({ row, name, destination }: { row: PickerRow; name: string; destination: keyof typeof DEST }) {
  const home = isHomeFolder(row.name);
  const shown = home ? "Home folder" : name;
  const projectHash = parseProjectHash(row.hash);
  const folder = projectFolder(row.name);
  const mask = conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, !home);
  const coverageId = `coverage-${rowKeyOf(row).replace(/[^a-z0-9]+/gi, "-")}`;
  return (
    <div className="picker-name">
      {projectHash ? (
        <Link href={DEST[destination].href(projectHash)} aria-label={DEST[destination].aria(shown)} aria-describedby={coverageId} className="home-session-title focus-mono" {...mask}>
          {shown}
        </Link>
      ) : <span className="home-session-title" {...mask}>{shown}</span>}
      <span id={coverageId} className="sr-only">{coverageAccessibleName(row)}</span>
      {projectHash === null ? <span className="home-session-note">project identity unavailable</span>
        : home ? <span className="home-session-note">work not tied to a project</span>
        : folder && <span className="home-session-note" title={folder} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{folder}</span>}
    </div>
  );
}

export function ProjectPicker({
  rows,
  destination,
  query = "",
  statsPending = false,
}: {
  rows: PickerRow[];
  /** Where a project opens. */
  destination: keyof typeof DEST;
  /** What the page's search box holds. */
  query?: string;
  /** The files and the branches are still being read: their cells shimmer
   *  instead of saying "—". */
  statsPending?: boolean;
}) {
  const words = query.trim();
  const nameOf = useMemo(() => projectNames(rows.map(({ name }) => name)), [rows]);

  // A search reads the name and the recorded path, so "peasant" finds a
  // project whose row shows only its last folder.
  const visible = useMemo(() => {
    const wanted = words.toLowerCase();
    if (!wanted) return rows;
    return rows.filter(({ name }) => [name, nameOf(name)].some((text) => text.toLowerCase().includes(wanted)));
  }, [rows, words, nameOf]);

  const columns = useMemo<TranscriptLibraryColumn<PickerRow, ProjectColumn>[]>(() => {
    const figure = (id: ProjectColumn, unit: (row: PickerRow) => string | null, render: (row: PickerRow) => ReactNode): TranscriptLibraryColumn<PickerRow, ProjectColumn> =>
      ({ id, label: id.label, align: ColumnAlign.End, numeric: true, unit, render });
    return [
      {
        id: ProjectColumn.Project,
        label: ProjectColumn.Project.label,
        align: ColumnAlign.Start,
        render: (row) => <ProjectName row={row} name={nameOf(row.name)} destination={destination} />,
      },
      figure(ProjectColumn.Sessions, ({ sessions }) => (sessions === 1 ? "session" : "sessions"), ({ sessions }) => sessions.toLocaleString("en-US")),
      figure(ProjectColumn.Files, (row) => (hasCoverage(row) ? "files" : null), (row) => {
        if (!hasCoverage(row)) return statsPending ? <Skeleton className="ml-auto h-3 w-12" /> : NOT_RECORDED;
        return (
          <span className="inline-flex flex-col items-end gap-1" title="files that were edited in an indexed session, out of all files in the project">
            {`${row.recordedFiles!.toLocaleString("en-US")} of ${row.totalFiles!.toLocaleString("en-US")}`}
            <CoverageBar recorded={row.recordedFiles!} total={row.totalFiles!} />
          </span>
        );
      }),
      figure(ProjectColumn.Branches, ({ openChanges }) => (openChanges ? "unmerged" : null), ({ openChanges }) => {
        if (openChanges === null) return statsPending ? <Skeleton className="ml-auto h-3 w-6" /> : NOT_RECORDED;
        return <span title="branches that are not merged into the project's main branch yet">{openChanges.toLocaleString("en-US")}</span>;
      }),
      figure(ProjectColumn.When, ({ lastWorkMs }) => (lastWorkMs === null ? null : ""), ({ lastWorkMs }) => (lastWorkMs === null ? NOT_RECORDED : formatRelative(lastWorkMs))),
    ];
  }, [nameOf, destination, statsPending]);

  return (
    <div className="home-list" data-tour="project-picker">
      {words && <p className="home-session-note tabular-nums" role="status">{visible.length.toLocaleString("en-US")} {visible.length === 1 ? "project" : "projects"} of {rows.length.toLocaleString("en-US")}</p>}
      {visible.length === 0 ? (
        <p className="home-empty">no projects match &ldquo;{words}&rdquo;.</p>
      ) : (
        <TranscriptLibraryTable<PickerRow, HomeGroupBy, ProjectColumn>
          caption="projects"
          rows={visible}
          // Two projects can share a recorded folder, so the hash is the key.
          rowKey={rowKeyOf}
          columns={columns}
          groupBy={HomeGroupBy.None}
          groupByOptions={ALL_HOME_GROUP_BYS}
          groupKeys={() => []}
          groupLabel={() => ""}
          nextGroupKeys={null}
          continuedGroupKeys={null}
          page={null}
          viewState={{ groupBy: HomeGroupBy.None, visibleColumns: columns.map(({ id }) => id), collapsed: [] }}
          onViewStateChange={() => {}}
          oneLine
          tools={false}
        />
      )}
    </div>
  );
}
