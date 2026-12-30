'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { PositionedReadTransport, SegmentVM, TranscriptInitialPosition } from '@peasant-labs/fairtrade/ui';
import { TranscriptSegmentPartitionKind, zPositionedWindow, type UnverifiedPullRequestSource } from '@peasant-labs/schema';

interface SourceRequest {
  source: UnverifiedPullRequestSource;
  requestKey: string;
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
export function useRecordedSource({ transport, segments, directoryRead, onLoadPosition, onNotFound }: {
  transport: PositionedReadTransport;
  segments: readonly SegmentVM[];
  /** The list of parts is here, so a place can be turned into a part. */
  directoryRead: boolean;
  /** Reads the part that holds a place. When that fails the viewer says so and offers to try again. */
  onLoadPosition: ((position: number) => void | Promise<unknown>) | undefined;
  /** The server names no place for the call, or didn't answer. */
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

  const unloaded = directoryRead && row === undefined ? request : null;
  useEffect(() => {
    if (!unloaded) return undefined;
    const reading = new AbortController();
    const target = { partition: { kind: TranscriptSegmentPartitionKind.Main }, turn: unloaded.source.turnIndex };
    transport.window(target, reading.signal)
      .then((answer) => (answer.status === 200 ? zPositionedWindow.parse(answer.body).requestedPosition : undefined))
      .catch(() => undefined)
      .then((place) => {
        if (reading.signal.aborted) return;
        if (place !== undefined) {
          void onLoadPosition?.(place);
          return;
        }
        setRequest(null);
        onNotFound();
      });
    return () => reading.abort();
  }, [unloaded, transport, onLoadPosition, onNotFound]);

  return { position, select, clear };
}
