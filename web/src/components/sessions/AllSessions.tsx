'use client';

import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';
import { useMemo, useState } from 'react';
import Link from 'next/link';
import { SearchIcon } from 'lucide-react';
import {
  ColumnAlign,
  Input,
  ProviderName,
  TranscriptLibraryTable,
  type TranscriptLibraryColumn,
} from '@/lib/ft-ui';
import { closed } from '@peasant-labs/fairtrade/closed-value';
import { formatTokens, hasTokenCount, NotRecorded } from '@/lib/sessions/columns';
import { harnessName } from '@/lib/harnessName';
import { displayProject, projectNameParts } from '@/lib/quality/utils';
import { parseProjectHash, transcriptHref } from '@/lib/navigation/projectRoutes';
import { conditionalFeedbackMaskProps, feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { ArtifactIdentityLine } from '@/lib/identity/ArtifactIdentityLine';
import { ArtifactIdentityRole, formatArtifactIdentity, listedOwner } from '@/lib/identity/artifactIdentity';
import type { SessionSummary } from '@/types/messages';

/**
 * All Sessions — the flat, cross-project session list under the project picker
 * on `/`, restoring the pre-release archive's Projects page shape (a projects
 * list, then every ingested session beneath it).
 *
 * The caller supplies the complete scope for search. The table mounts at most
 * 100 matching rows; the search affordance reaches rows beyond that limit.
 *
 * Columns are session · project · harness · turns · tokens. The session column
 * is the row identity, so the shared table always shows it.
 *
 * Two columns the archive showed are deliberately ABSENT:
 *   - "Source" / "Status". Those were never real data — the archive's own
 *     columns.tsx defaulted them (`row.source ?? 'imported'`,
 *     `row.status ?? 'local'`), so every row rendered the same constant. The
 *     current SessionSummary carries no such field either, so rendering them
 *     would be three columns of decoration that read as live state.
 *
 * And one column is deliberately RENAMED:
 *   - "Turns", not "user turns". The column prints the session's conversation
 *     turns (`displayedTurnCount`): user and assistant text or image entries
 *     together. There is no user-only count in the pipeline, and turns do not
 *     reliably alternate, so it cannot be derived by halving. System and tool
 *     rows are not counted; `turnCount` counts those too and is not shown.
 */

const AllSessionColumn = Object.freeze({
  Session: closed('session', 'session'),
  Project: closed('project', 'project'),
  Harness: closed('harness', 'harness'),
  Turns: closed('turns', 'turns'),
  Tokens: closed('tokens', 'tokens'),
} as const);
type AllSessionColumn = (typeof AllSessionColumn)[keyof typeof AllSessionColumn];

/** One grouping member: a complete list renders as one ungrouped body. */
const AllSessionGroupBy = Object.freeze({
  None: closed('none', 'none'),
} as const);
type AllSessionGroupBy = (typeof AllSessionGroupBy)[keyof typeof AllSessionGroupBy];

/** Bound DOM work without truncating the input searched by this adapter. */
const MAX_RENDERED_SESSIONS = 100;

function sessionDate(iso: string): string {
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return '—';
  return new Date(ms).toLocaleString(undefined, {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  });
}

/** Short, stable handle for a session id — enough to recognise, short enough
 *  to sit beside a title without dominating the cell. */
function shortId(id: string): string {
  return id.length > 8 ? id.slice(0, 8) : id;
}

const NO_TITLES: ReadonlyMap<string, string> = new Map();

/** The session's own words: its stored title, else its first message. Empty when it has neither. */
function sessionName(session: SessionSummary, titles: ReadonlyMap<string, string>): string {
  return titles.get(session.id) || (session.preview?.trim() ?? '');
}

function SessionCell({ session, name }: { session: SessionSummary; name: string }) {
  const projectHash = parseProjectHash(session.projectHash);
  const project = session.project ? displayProject(session.project) : '—';
  const primary = name || shortId(session.id);
  const owner = listedOwner(session.owner);
  const ownerText = formatArtifactIdentity(ArtifactIdentityRole.Owner, owner);
  const tokens = hasTokenCount(session.totalTokens) ? `, ${session.totalTokens.toLocaleString()} tokens` : '';
  const label = `${primary}, ${harnessName(session.harness)}, ${displayedTurnCount(session)} turns${tokens}${session.project ? `, ${project}` : ''}${ownerText ? `, ${ownerText}` : ''}`;

  const body = (
    <>
      <span className="block min-w-[12rem]">
        <span
          className={`line-clamp-2 text-base text-ink [overflow-wrap:anywhere] ${name ? '' : 'font-mono'}`}
          title={name || session.id}
          {...conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, Boolean(name))}
        >
          {primary}
        </span>
        <span className="block text-[length:var(--fs-label)] text-ink-3">{sessionDate(session.startTime)}</span>
        <ArtifactIdentityLine
          role={ArtifactIdentityRole.Owner}
          identity={owner}
          className="block text-[length:var(--fs-label)] text-ink-3 [overflow-wrap:anywhere]"
          maskProps={feedbackMaskProps(MaskCategory.TranscriptContent)}
        />
      </span>
    </>
  );

  // A session with no project hash has no viewer route to open — render the
  // same row as static text rather than a link that would 404.
  if (!projectHash) {
    return (
      // role="group" so the aria-label is actually exposed: a label on a bare
      // <div> with no role is dropped by assistive tech, which would have made
      // the "not openable" explanation silent.
      <div role="group" className="py-1" aria-label={`${label} (no project recorded, not openable)`}>
        {body}
      </div>
    );
  }

  return (
    <Link
      href={transcriptHref(projectHash, session.id)}
      aria-label={`Open session ${label}`}
      className="block py-1 hover:bg-surface-hover transition-colors focus-mono cursor-pointer"
    >
      {body}
    </Link>
  );
}

export function AllSessions({
  sessions,
  title = 'all sessions',
  titleShown = true,
  titles = NO_TITLES,
  onSearch,
}: {
  sessions: SessionSummary[];
  /** Heading, so a project-scoped view can name the project it is showing. */
  title?: string;
  /** False where the page already shows the title: the heading is then for screen readers only. */
  titleShown?: boolean;
  /** Stored titles by session id. A session without one is named by its first message. */
  titles?: ReadonlyMap<string, string>;
  /** Called when the reader searches, so the caller can read the titles it left out until then. */
  onSearch?: () => void;
}) {
  const [query, setQuery] = useState('');

  // Newest first: the most recent work is what you are usually looking for.
  const ordered = useMemo(
    () => [...sessions].sort((a, b) => Date.parse(b.startTime) - Date.parse(a.startTime)),
    [sessions],
  );

  // Match the fields the row SHOWS: the short id the cell renders (not the full
  // id, which would match on characters the user cannot see), the session's name,
  // the harness, and both the raw and displayed project name. The first message
  // matches too where a title stands in its place: its words are what a person
  // remembers, and a title must not make a session harder to find.
  const visible = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return ordered;
    return ordered.filter(
      (s) =>
        sessionName(s, titles).toLowerCase().includes(q) ||
        (s.preview ?? '').toLowerCase().includes(q) ||
        shortId(s.id).toLowerCase().includes(q) ||
        s.harness.toLowerCase().includes(q) ||
        (s.project ?? '').toLowerCase().includes(q) ||
        (s.project ? displayProject(s.project).toLowerCase().includes(q) : false),
    );
  }, [ordered, query, titles]);

  const columns = useMemo<TranscriptLibraryColumn<SessionSummary, AllSessionColumn>[]>(() => [
    {
      id: AllSessionColumn.Session,
      label: 'session',
      align: ColumnAlign.Start,
      render: (session) => <SessionCell session={session} name={sessionName(session, titles)} />,
    },
    {
      id: AllSessionColumn.Project,
      label: 'project',
      align: ColumnAlign.Start,
      render: (session) => (
        <span
          className="line-clamp-2 min-w-[11rem] max-w-[12rem] text-[length:var(--fs-label)] text-ink-3 [overflow-wrap:anywhere]"
          title={session.project ?? undefined}
          {...conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, Boolean(session.project))}
        >
          {session.project ? projectNameParts(session.project).withOwner : <NotRecorded />}
        </span>
      ),
    },
    {
      id: AllSessionColumn.Harness,
      label: 'harness',
      align: ColumnAlign.Start,
      render: (session) => (
        <span className="whitespace-nowrap text-[length:var(--fs-label)] text-ink-2">
          <ProviderName harness={session.harness} />
        </span>
      ),
    },
    {
      id: AllSessionColumn.Turns,
      label: 'turns',
      align: ColumnAlign.End,
      numeric: true,
      render: (session) => displayedTurnCount(session).toLocaleString(),
    },
    {
      id: AllSessionColumn.Tokens,
      label: 'tokens',
      align: ColumnAlign.End,
      numeric: true,
      render: (session) => (hasTokenCount(session.totalTokens) ? formatTokens(session.totalTokens) : <NotRecorded />),
    },
  ], [titles]);

  if (ordered.length === 0) return null;

  return (
    // `w-full max-w-none mx-0 px-0` neutralizes fairtrade's BARE ELEMENT rule
    // `section { max-width: var(--maxw); margin: 0 auto; padding: 0 var(--gutter) }`
    // (base.css), which is meant for its own single-column presentation page.
    // Two things happen to an app <section> without this: it is capped at
    // --maxw (1040px), and — because a cross-axis `margin: auto` CANCELS
    // `align-items: stretch` — it stops filling its flex-column parent and
    // shrinks to its content, then centres. That is why this table rendered
    // narrower AND inset than the project picker beside it, despite sharing a
    // container. fairtrade turns the rule off inside its own shells (.iu,
    // .cmg-page, .gan-root); peasant's home page is in none of them. The rule
    // lives in @layer base, so these utilities (@layer utilities) win.
    <section
      // The table's caption repeats the heading, so it stays for screen readers only.
      className="flex flex-col gap-2 w-full max-w-none mx-0 px-0 [&_.tbl-caption]:sr-only"
      data-tour="all-sessions"
    >
      <h2 className={titleShown ? 'font-[family-name:var(--font-display)] text-lg font-semibold text-ink' : 'sr-only'}>
        {title}
      </h2>

      {/* Filter row: search on the left, live count on the right. The count
          reflects the FILTERED set so it doubles as the result readout while
          typing. */}
      <div className="flex items-center justify-between gap-4">
        <div className="w-full max-w-sm">
          <Input
            type="search"
            iconLeft={SearchIcon}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              onSearch?.();
            }}
            aria-label="search sessions"
            placeholder="search sessions…"
          />
        </div>
        <span aria-live="polite" className="shrink-0 font-mono text-xs text-ink-3 tabular-nums">
          {visible.length.toLocaleString()} session{visible.length !== 1 ? 's' : ''}
          {query.trim() && ordered.length !== visible.length
            ? ` of ${ordered.length.toLocaleString()}`
            : ''}
        </span>
      </div>

      {visible.length > MAX_RENDERED_SESSIONS && (
        <p role="status" className="text-xs text-ink-3">
          showing the newest {MAX_RENDERED_SESSIONS} of {visible.length.toLocaleString()} matching sessions; search to narrow the list.
        </p>
      )}

      {visible.length === 0 ? (
        <p className="border border-rule bg-surface px-5 py-6 text-center text-[13px] text-ink-3">
          no sessions match &ldquo;{query.trim()}&rdquo;.
        </p>
      ) : (
        <TranscriptLibraryTable<SessionSummary, AllSessionGroupBy, AllSessionColumn>
          caption={title}
          rows={visible.slice(0, MAX_RENDERED_SESSIONS)}
          rowKey={(session) => session.id}
          columns={columns}
          groupBy={AllSessionGroupBy.None}
          groupByOptions={[AllSessionGroupBy.None]}
          groupKeys={() => []}
          groupLabel={(id) => id}
          nextGroupKeys={null}
          continuedGroupKeys={null}
          page={null}
          viewState={null}
        />
      )}
    </section>
  );
}
