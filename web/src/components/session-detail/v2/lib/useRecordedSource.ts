'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { TurnContentState, type PositionedReadTransport, type SegmentDirectoryVM, type SegmentVM, type TranscriptInitialPosition } from '@peasant-labs/fairtrade/ui';
import { TranscriptSegmentPartitionKind, zPositionedWindow, type UnverifiedPullRequestSource } from '@peasant-labs/schema';

interface SourceRequest {
  source: UnverifiedPullRequestSource;
  requestKey: string;
  /** The place of the row, as the server names it. Asked for when no loaded row shows the call. */
  place?: number;
}

/**
 * The row that shows a recorded call. The source counts the turns as they were
 * recorded, and the viewer counts the rows of the page.
 */
function rowOf(segments: readonly SegmentVM[], source: UnverifiedPullRequestSource): number | undefined {
  return segments.flatMap((segment) => segment.turns).find((turn) => {
    const call = turn.recordedIndex === source.turnIndex ? turn.toolCalls?.[source.toolCallIndex] : undefined;
    return call !== undefined && (source.toolCallId === undefined || call.id === source.toolCallId);
  })?.index;
}

/**
 * Goes to a recorded call in a transcript that is read part by part. When the
 * part with the call isn't loaded it is read first, and until then the reader
 * stays where they are.
 */
export function useRecordedSource({ transport, segments, directory, onLoadPosition, onNotFound }: {
  transport: PositionedReadTransport;
  segments: readonly SegmentVM[];
  /** The list of parts. It can arrive after the first turns. */
  directory: SegmentDirectoryVM | null | undefined;
  /** Reads the part that holds a place. When that fails the viewer says so, and its "try again" finishes the way there. */
  onLoadPosition: ((position: number) => void | Promise<unknown>) | undefined;
  /** No row shows the call, or the server didn't say where it is. */
  onNotFound: () => void;
}) {
  const [request, setRequest] = useState<SourceRequest | null>(null);
  // Kept once found: the part can be dropped again while the reader reads on elsewhere.
  const [position, setPosition] = useState<TranscriptInitialPosition | null>(null);

  const sequence = useRef(0);
  const select = useCallback((source: UnverifiedPullRequestSource) => {
    sequence.current += 1;
    setRequest({ source, requestKey: `source:${sequence.current}` });
  }, []);
  /** The reader moved on, so a part that arrives later doesn't take them along. */
  const drop = useCallback(() => setRequest(null), []);
  const clear = useCallback(() => {
    setRequest(null);
    setPosition(null);
  }, []);

  const row = useMemo(() => (request ? rowOf(segments, request.source) : undefined), [request, segments]);
  useEffect(() => {
    if (!request || row === undefined) return;
    setPosition({ kind: 'tool-call', ...request.source, turnIndex: row, requestKey: request.requestKey });
    setRequest(null);
  }, [request, row]);

  const unplaced = request && row === undefined && request.place === undefined ? request : null;
  useEffect(() => {
    if (!unplaced) return undefined;
    const reading = new AbortController();
    const target = { partition: { kind: TranscriptSegmentPartitionKind.Main }, turn: unplaced.source.turnIndex };
    transport.window(target, reading.signal)
      .then((answer) => (answer.status === 200 ? zPositionedWindow.parse(answer.body).requestedPosition : undefined))
      .catch(() => undefined)
      .then((place) => {
        if (reading.signal.aborted) return;
        setRequest(place === undefined ? null : { ...unplaced, place });
        if (place === undefined) onNotFound();
      });
    return () => reading.abort();
  }, [unplaced, transport, onNotFound]);

  const place = row === undefined ? request?.place : undefined;
  const placeLoaded = place !== undefined && segments.some((segment) => segment.turns.some((turn) => (
    turn.position === place && turn.contentState !== TurnContentState.Loading
  )));
  const parts = directory?.segments ?? [];
  const placeListed = place !== undefined && parts.some((part) => (
    (part.sourceFirstPosition ?? Infinity) <= place && place <= (part.sourceLastPosition ?? -1)
  ));
  const allListed = parts.length > 0 && parts.length >= (directory?.totalSegments ?? Infinity);
  useEffect(() => {
    if (place !== undefined && placeListed && !placeLoaded) void onLoadPosition?.(place);
  }, [place, placeListed, placeLoaded, onLoadPosition]);

  // The part is here and the call isn't in it: waiting on would take the reader away at some later read.
  const missing = place !== undefined && (placeLoaded || (allListed && !placeListed));
  useEffect(() => {
    if (!missing) return;
    setRequest(null);
    onNotFound();
  }, [missing, onNotFound]);

  return { position, select, drop, clear };
}
