'use client';

import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  cleanSessionTitle,
  noteLinks,
  NOTE_TYPE_ID,
  NoteReader,
  NoteTargetKind,
  notesFromAnnotations,
  type NoteDraft,
  type NoteTarget,
  type TranscriptNote,
  type TranscriptNotes,
} from '@peasant-labs/fairtrade/ui';
import { AnnotationAxis, AnnotatorKind, type AnnotationSummary } from '@peasant-labs/schema';
import { useChannel } from '@/contexts/WebSocketContext';
import {
  deleteAnnotation,
  saveTurnLabel,
  type SessionAnnotationRow,
} from '@/lib/api/annotations';
import { fetchGroupedSearchMatches } from '@/lib/api/grouped';
import { fetchSessionSummaries, type SessionSummary } from '@/lib/api/session-summaries';
import { parseProjectHash, transcriptHref, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { displayProject } from '@/lib/quality/utils';
import { subscribe, type AnnotationsPayload } from '@/types/messages';
import { TurnParam } from './scopeTurns';

const TARGET_LIMIT = 6;
/** The shortest query the transcript search answers. */
const SEARCH_MIN_CHARS = 2;
const TITLE_LENGTH = 80;

/** A person at this computer wrote it. Every one of them is the reader. */
const writtenHere = (row: AnnotationSummary) => row.annotatorKind === AnnotatorKind.Human;

/** A link writes this name into the note, so the mark of a shortened first message stays out of it. */
function sessionTitle(session: SessionSummary): string {
  return cleanSessionTitle(session.preview ?? '').replace(/…$/, '').slice(0, TITLE_LENGTH) || `session ${session.id.slice(0, 8)}`;
}

function hrefOf(session: SessionSummary, turn?: number): string | null {
  const projectHash = parseProjectHash(session.projectHash);
  return projectHash ? transcriptHref(projectHash, session.id, { turn }) : null;
}

/** The turn of this session a link goes to, or null for a link to anywhere else. */
function linkedTurn(href: string, sessionPath: string): number | null {
  const [path, query = ''] = href.split('#')[0].split('?');
  if (path !== sessionPath) return null;
  const turn = Number(new URLSearchParams(query).get(TurnParam) ?? Number.NaN);
  return Number.isInteger(turn) ? turn : null;
}

/** Links to notes in other sessions need where each session is and what it is called. */
async function noteTargets(rows: readonly AnnotationSummary[]): Promise<Map<string, NoteTarget>> {
  const ids = [...new Set(rows.flatMap((row) => row.targetSessionId ?? []))];
  const sessions = new Map((ids.length > 0 ? await fetchSessionSummaries(ids) : []).map((session) => [session.id, session]));
  const targets = new Map<string, NoteTarget>();
  for (const row of rows) {
    const session = sessions.get(row.targetSessionId ?? '');
    const href = session && hrefOf(session, row.targetEntryIndex ?? undefined);
    if (session && href) targets.set(row.id, { id: `note-${row.id}`, kind: NoteTargetKind.Note, title: row.value.slice(0, TITLE_LENGTH), detail: sessionTitle(session), href });
  }
  return targets;
}

/** The sessions whose recorded text matches, best match first, each named once. */
async function matchingSessions(query: string, sessionId: string): Promise<NoteTarget[]> {
  const matches = (await fetchGroupedSearchMatches(query, TARGET_LIMIT * 2)).filter((match) => match.sessionId !== sessionId);
  const first = new Map(matches.map((match) => [match.sessionId, match]).reverse() as [string, (typeof matches)[number]][]);
  const ids = [...new Set(matches.map((match) => match.sessionId))].slice(0, TARGET_LIMIT);
  if (ids.length === 0) return [];
  return (await fetchSessionSummaries(ids)).flatMap((session) => {
    const href = hrefOf(session, first.get(session.id)?.entryIndex);
    return href ? [{ id: `session-${session.id}`, kind: NoteTargetKind.Session, title: sessionTitle(session), detail: displayProject(session.project ?? ''), href }] : [];
  });
}

/**
 * Which notes in other sessions link to a turn one of these notes covers. The
 * links are in the notes' own text, so nothing is stored for them.
 */
function useLinkedFrom({ items, elsewhere, sessionPath }: {
  items: TranscriptNote[];
  elsewhere: readonly AnnotationSummary[];
  sessionPath: string;
}): Record<string, NoteTarget[]> {
  const linking = useMemo(() => elsewhere.flatMap((row) => {
    const turns = noteLinks(row.value).flatMap((href) => linkedTurn(href, sessionPath) ?? []);
    return turns.length > 0 ? [{ row, turns }] : [];
  }), [elsewhere, sessionPath]);
  const [targets, setTargets] = useState<ReadonlyMap<string, NoteTarget>>(new Map());
  useEffect(() => {
    if (linking.length === 0) return undefined;
    let current = true;
    noteTargets(linking.map(({ row }) => row))
      .then((found) => { if (current) setTargets(found); })
      .catch(() => undefined);
    return () => { current = false; };
  }, [linking]);
  return useMemo(() => Object.fromEntries(items.flatMap((note) => {
    const from = linking
      .filter(({ turns }) => turns.some((turn) => turn >= note.turnIndex && turn <= note.endTurnIndex))
      .flatMap(({ row }) => targets.get(row.id) ?? []);
    return from.length > 0 ? [[note.id, from]] : [];
  })), [items, linking, targets]);
}

export interface SessionNotesOptions {
  sessionId: string;
  projectHash: ProjectHash;
  /** This session's annotations, as served. */
  annotations: readonly SessionAnnotationRow[];
  /** Reads them again; resolves once the page holds the answer. */
  reload: () => Promise<void>;
}

/**
 * The reader's notes on this session. A note is stored on this computer and
 * nothing sends it anywhere, so "only you" is the one choice it has.
 */
export function useSessionNotes({ sessionId, projectHash, annotations, reload }: SessionNotesOptions): TranscriptNotes {
  const { data: everywhere, refresh } = useChannel<AnnotationsPayload>(subscribe.annotations(AnnotationAxis.Type, NOTE_TYPE_ID));
  const elsewhere = useMemo(
    () => (everywhere?.annotations ?? []).filter((row) => row.targetSessionId && row.targetSessionId !== sessionId),
    [everywhere?.annotations, sessionId],
  );
  const items = useMemo(
    () => notesFromAnnotations(annotations, { reader: NoteReader.OnlyYou, mine: writtenHere }),
    [annotations],
  );

  const settle = useCallback(async () => {
    refresh();
    await reload();
  }, [refresh, reload]);

  /* The store has no edit. A changed note is written first and the old one removed after, so no
     failure in between can lose the text; the leftover copy is taken back when the removal fails. */
  const save = useCallback(async (draft: NoteDraft) => {
    const id = await saveTurnLabel({
      sessionId, typeId: NOTE_TYPE_ID, value: draft.text, entryIndex: draft.turnIndex, lastEntryIndex: draft.endTurnIndex,
    });
    if (draft.id) {
      try {
        await deleteAnnotation(draft.id);
      } catch (error) {
        await deleteAnnotation(id).catch(() => undefined);
        throw error;
      }
    }
    await settle();
  }, [sessionId, settle]);

  const remove = useCallback(async (id: string) => {
    await deleteAnnotation(id);
    await settle();
  }, [settle]);

  const search = useCallback(async (query: string) => {
    const wanted = query.trim();
    if (wanted.length < SEARCH_MIN_CHARS) return [];
    const notes = elsewhere.filter((row) => row.value.toLowerCase().includes(wanted.toLowerCase())).slice(0, TARGET_LIMIT);
    const [inNotes, inSessions] = await Promise.all([noteTargets(notes), matchingSessions(wanted, sessionId)]);
    return [...inNotes.values(), ...inSessions].slice(0, TARGET_LIMIT);
  }, [elsewhere, sessionId]);

  const linkedFrom = useLinkedFrom({ items, elsewhere, sessionPath: transcriptHref(projectHash, sessionId) });
  const turnHref = useCallback((turn: number) => transcriptHref(projectHash, sessionId, { turn }), [projectHash, sessionId]);

  return useMemo(
    () => ({ items, save, remove, search, linkedFrom, turnHref }),
    [items, save, remove, search, linkedFrom, turnHref],
  );
}
