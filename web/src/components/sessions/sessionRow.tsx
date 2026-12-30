'use client';

import type { HTMLAttributes, ReactNode } from 'react';
import Link from 'next/link';
import { ColumnAlign, SessionGroupDisclosure, TranscriptRowTitle, type TranscriptLibraryColumn } from '@/lib/ft-ui';
import { HomeColumn } from '@/components/home/homeColumns';
import { formatRelative } from '@/app/review/[[...segments]]/format';
import { formatMinutes } from '@/lib/home/rootStats';
import { hasTokenCount } from '@/lib/sessions/columns';
import { parseProjectHash, transcriptHref } from '@/lib/navigation/projectRoutes';
import type { SessionName } from '@/lib/sessionName';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

/** The one session row: home and every other list of sessions draw their rows from these parts. */

/** What a screen reader hears after a title that is only a first prompt or an id. */
export const UNTITLED_NOTE = ', untitled';

/** A figure the session does not have. */
export const NOT_RECORDED = '—';

const tokenFormat = new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 });

/** The title's words: the stored title, else the first message in quotes, else the short id. */
export function titleWords(id: string, name: SessionName | null): string {
  if (name === null) return id.length > 8 ? id.slice(0, 8) : id;
  return name.stored ? name.text : `“${name.text}”`;
}

type SessionTitleProps = {
  id: string;
  harness: string;
  projectHash: string | null | undefined;
  name: SessionName | null;
  /** The turn the row quotes, which its title then opens. Without one the title opens the top. */
  turn?: number;
  /** A state worth saying. The ordinary one goes unsaid. */
  status?: ReactNode;
  /** A state that arrives after the row. It follows the title's last word, in a place the row keeps free. */
  lateStatus?: ReactNode;
} & Omit<HTMLAttributes<HTMLDivElement>, 'title' | 'id'> & { domId?: string; [data: `data-${string}`]: string | undefined };

/** The first cell of a session row: the harness's mark, the title that opens the session, its state. */
export function SessionTitle({ id, harness, projectHash, name, turn, status, lateStatus, domId, ...rest }: SessionTitleProps) {
  const hash = parseProjectHash(projectHash);
  const text = titleWords(id, name);
  // Two lines at most, and a button for the rest. The link is one element, so it carries its own note.
  const words = <>{text}{!name?.stored && <span className="sr-only">{UNTITLED_NOTE}</span>}</>;
  const title = hash ? (
    <Link href={transcriptHref(hash, id, { turn })} className="home-session-title focus-mono" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      {words}
    </Link>
  ) : (
    <span className="home-session-title" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{words}</span>
  );
  const line = lateStatus === undefined ? title : <span className="session-line">{title}{lateStatus && <span className="session-state">{lateStatus}</span>}</span>;
  return <TranscriptRowTitle harness={harness} title={line} titleText={text} status={status} id={domId} {...rest} />;
}

/** A project by its short name. The name it was recorded with is what a screen reader hears, and what hovering shows. */
export function ProjectName({ project, name, className }: { project: string; name: string; className?: string }) {
  const mask = feedbackMaskProps(MaskCategory.TranscriptContent);
  if (name === project) return <span className={className} {...mask}>{name}</span>;
  return (
    <span className={className} title={project} {...mask}>
      <span aria-hidden="true">{name}</span>
      <span className="sr-only">{project}</span>
    </span>
  );
}

/** The figures of one session, as a row reads them. */
export interface SessionFigures {
  readonly turns: number;
  readonly minutes: number;
  readonly startTime: string;
  readonly tokens: number;
}

/** A session under a minute says so; one without a duration has none to say. */
function durationText(minutes: number): string | null {
  if (!(minutes > 0)) return null;
  return minutes < 1 ? 'under 1m' : formatMinutes(minutes);
}

function whenText(startTime: string): string | null {
  const started = Date.parse(startTime);
  return Number.isNaN(started) ? null : formatRelative(started);
}

/** Counts read "512"; tokens read "1.2k". */
const tokensText = (tokens: number) => (hasTokenCount(tokens) ? tokenFormat.format(tokens).toLowerCase() : null);

/** The figure columns. `figures` answers null for a row that is no session, and its cells then stay empty. */
export function figureColumns<Row>(figures: (row: Row) => SessionFigures | null) {
  type Figure = { [Name in 'Turns' | 'Duration' | 'When' | 'Tokens']: TranscriptLibraryColumn<Row, (typeof HomeColumn)[Name]> };
  const column = <Id extends HomeColumn>(id: Id, text: (of: SessionFigures) => string | null, unit: (of: SessionFigures) => string): TranscriptLibraryColumn<Row, Id> => ({
    id,
    label: id.label,
    align: ColumnAlign.End,
    numeric: true,
    unit: (row) => {
      const of = figures(row);
      return of === null || text(of) === null ? null : unit(of);
    },
    render: (row) => {
      const of = figures(row);
      return of === null ? null : text(of) ?? NOT_RECORDED;
    },
  });
  return {
    Turns: column(HomeColumn.Turns, (of) => of.turns.toLocaleString('en-US'), (of) => (of.turns === 1 ? 'turn' : 'turns')),
    Duration: column(HomeColumn.Duration, (of) => durationText(of.minutes), () => ''),
    When: column(HomeColumn.When, (of) => whenText(of.startTime), () => ''),
    Tokens: column(HomeColumn.Tokens, (of) => tokensText(of.tokens), () => 'tokens'),
  } satisfies Figure;
}

/** The DOM id a row under another row carries, which the family's button names. */
export const familyRowId = (key: string) => `session-group-rows:${key}`;

/**
 * The sessions a session started, folded under its row. They are the rows that
 * follow it; `children` says how their read is going.
 */
export function SessionFamily({ id, word, count, rows, expanded, onToggle, children, ...rest }: {
  /** Unique on the page: it names the element the button opens. */
  id: string;
  word: string;
  count: number;
  /** The keys of the rows on screen that belong to this family. */
  rows: readonly string[];
  expanded: boolean;
  onToggle: () => void;
  children?: ReactNode;
  [data: `data-${string}`]: string;
}) {
  const label = <>{word} <span className="tabular-nums">{count.toLocaleString('en-US')}</span></>;
  return (
    // One item of the stack: the revealed part is often empty, and a gap before nothing shows.
    <div>
      <div className="home-session-family" {...rest}>
        <SessionGroupDisclosure label={label} collapsedLabel={label} expanded={expanded} onToggle={onToggle} rowsID={id} bare />
      </div>
      <div id={id} aria-owns={expanded ? rows.map(familyRowId).join(' ') || undefined : undefined}>
        {expanded && children}
      </div>
    </div>
  );
}
