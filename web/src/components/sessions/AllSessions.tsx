'use client';

import { useMemo, useState } from 'react';
import { PageSize } from '@peasant-labs/schema';
import { IngestTeach } from '@/components/IngestTeach';
import { SessionTable, type SessionTableRow } from '@/components/sessions/SessionTable';
import { displayProject } from '@/lib/quality/utils';
import { sessionName } from '@/lib/sessionName';
import type { ListColumn } from '@/lib/sessions/listColumns';
import type { SessionSummary } from '@/types/messages';

const NO_TITLES: ReadonlyMap<string, string> = new Map();

/** "1 session", "1,204 sessions". */
export function sessionCount(count: number): string {
  return `${count.toLocaleString('en-US')} ${count === 1 ? 'session' : 'sessions'}`;
}

/**
 * Every session as one flat list, newest first. The caller holds the complete
 * set, so a search and the pages are worked out here, not read.
 */
export function AllSessions({ sessions, title, columns, query = '', titles = NO_TITLES, projectName = displayProject }: {
  sessions: readonly SessionSummary[];
  /** The heading, for screen readers: the page shows what the list is. */
  title: string;
  columns: readonly ListColumn[];
  query?: string;
  /** Stored titles by session id. A session without one is named by its first message. */
  titles?: ReadonlyMap<string, string>;
  /** What the page calls a project, from the name it was recorded with. */
  projectName?: (project: string) => string;
}) {
  const words = query.trim();
  const ordered = useMemo(
    () => [...sessions].sort((a, b) => Date.parse(b.startTime) - Date.parse(a.startTime)),
    [sessions],
  );
  // A search reads what the row can show, and the first message where a title
  // stands in its place: its words are what a person remembers.
  const found = useMemo(() => {
    const wanted = words.toLowerCase();
    if (!wanted) return ordered;
    return ordered.filter(({ id, preview, harness, project = '' }) =>
      [titles.get(id), preview, id.slice(0, 8), harness, project, projectName(project)].some((text) => text?.toLowerCase().includes(wanted)));
  }, [ordered, words, titles, projectName]);

  const [size, setSize] = useState<PageSize>(PageSize.P25);
  // Another search starts at its first page.
  const [turned, setTurned] = useState({ words, page: 1 });
  const page = Math.min(turned.words === words ? turned.page : 1, Math.max(1, Math.ceil(found.length / size)));
  const rows = useMemo<SessionTableRow[]>(() => found.slice((page - 1) * size, page * size).map((session) => ({
    key: session.id,
    depth: 0,
    groupKey: null,
    session,
    name: sessionName(titles.get(session.id), session.preview),
  })), [found, page, size, titles]);

  if (ordered.length === 0) return <IngestTeach />;
  return (
    <div className="home-board" data-tour="all-sessions">
      <p className="session-count" role="status">{words ? `${sessionCount(found.length)} of ${ordered.length.toLocaleString('en-US')}` : sessionCount(ordered.length)}</p>
      {found.length === 0 ? <p className="home-empty">no sessions match &ldquo;{words}&rdquo;.</p> : (
        <SessionTable
          caption={title}
          rows={rows}
          columns={columns}
          projectName={projectName}
          page={{ index: page, size, total: found.length }}
          onPageChange={(next) => setTurned({ words, page: next })}
          onPageSizeChange={(next) => { setSize(next); setTurned({ words, page: 1 }); }}
        />
      )}
    </div>
  );
}
