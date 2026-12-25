'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  WholeDocumentStatus,
  type TranscriptViewModel,
  type WholeDocument,
} from '@peasant-labs/fairtrade/ui';
import type { SessionDetailReadPayload, TurnDetail } from '@peasant-labs/schema';
import { readWholeSession } from './downloadSessionJson';

/** The stored session as its one lossless read answers it. */
export interface WholeSession {
  detail: SessionDetailReadPayload;
  turns: TurnDetail[];
  viewModel: TranscriptViewModel;
}

export interface WholeSessionOptions {
  sessionId: string;
  /** Names the version of the session on the page. A change drops what was read. */
  representation: string;
  /** How many turns the segment directory counts; undefined until it has answered. */
  totalTurns: number | undefined;
  /** Cooks the stored payload into the model the viewer reads. */
  cook: (detail: SessionDetailReadPayload, turns: TurnDetail[]) => TranscriptViewModel;
}

type Reading =
  | { status: typeof WholeDocumentStatus.Loading | typeof WholeDocumentStatus.Failed; key: string }
  | { status: typeof WholeDocumentStatus.Ready; key: string; whole: WholeSession };

/**
 * The positioned page's one read of the whole session, for the overview, the
 * graphs, a search of every turn, and a copy. The reader's own action asks for
 * it; the transcript itself never does. The read belongs to one version of one session: a change of
 * either, or leaving the page, aborts it and drops its answer.
 *
 * The store revision moves whenever any session is indexed, so it is not compared.
 * What has to hold is that the turns line up with the loaded rows, so an answer
 * with another number of turns than the directory counts is refused.
 */
export function useWholeSession({ sessionId, representation, totalTurns, cook }: WholeSessionOptions): {
  wholeDocument: WholeDocument;
  whole: WholeSession | null;
  /** Starts the read, or joins the one under way or done. Rejects when the session can't be read whole. */
  readWhole: () => Promise<WholeSession>;
  /** The read under way or done, or null: it never starts one. */
  heldWhole: () => Promise<WholeSession> | null;
} {
  const key = `${sessionId}\u0000${representation}`;
  const [reading, setReading] = useState<Reading | null>(null);
  const only = useRef<{ controller: AbortController; answer: Promise<WholeSession> } | null>(null);
  const latest = useRef({ key, totalTurns, cook });
  useEffect(() => {
    latest.current = { key, totalTurns, cook };
  });

  useEffect(() => () => {
    only.current?.controller.abort();
    only.current = null;
  }, [key]);

  const readWhole = useCallback((): Promise<WholeSession> => {
    if (only.current) return only.current.answer;
    const controller = new AbortController();
    const isCurrent = () => only.current?.controller === controller;
    setReading({ status: WholeDocumentStatus.Loading, key });
    const answer = readWholeSession(
      { sessionId },
      { signal: controller.signal, isCurrent: () => latest.current.key === key },
    ).then((read) => {
      if (read.status === 'aborted') throw new Error('the page moved on before the session was read');
      const detail = read.payload as SessionDetailReadPayload;
      const turns = detail.turns ?? [];
      const counted = latest.current.totalTurns;
      if (counted !== undefined && counted !== turns.length) throw new Error('the session changed while it was read');
      const whole = { detail, turns, viewModel: latest.current.cook(detail, turns) };
      if (isCurrent()) setReading({ status: WholeDocumentStatus.Ready, key, whole });
      return whole;
    }).catch((error: unknown) => {
      if (isCurrent()) {
        only.current = null; // a later request reads again
        setReading({ status: WholeDocumentStatus.Failed, key });
      }
      throw error;
    });
    only.current = { controller, answer };
    return answer;
  }, [key, sessionId]);

  const heldWhole = useCallback(() => only.current?.answer ?? null, []);

  const load = useCallback(() => {
    readWhole().catch(() => undefined); // the status says it failed
  }, [readWhole]);

  const current = reading?.key === key ? reading : null;
  const whole = current && 'whole' in current ? current.whole : null;
  const status = current?.status ?? WholeDocumentStatus.Idle;
  const wholeDocument = useMemo<WholeDocument>(
    () => ({ status, viewModel: whole?.viewModel ?? null, load }),
    [status, whole, load],
  );
  return { wholeDocument, whole, readWhole, heldWhole };
}
