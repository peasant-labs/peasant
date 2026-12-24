'use client';

import { lazy, Suspense, useEffect, type ComponentProps } from 'react';
import { WholeDocumentStatus, type WholeDocument } from '@peasant-labs/fairtrade/ui';
import { Button, FeedbackPanel, Skeleton } from '@/lib/ft-ui';

export const READ_AGAIN = 'try again';

const LazyTrajectoryGraph = lazy(() => import('./LazyTrajectoryGraph'));

/**
 * The flow graph of a session. The page keeps its loaded turns without their
 * tool calls, so opening the graph asks for the whole session and draws the
 * loaded turns until it is there, or when it can't be read.
 */
export default function FlowGraph({ wholeDocument, allTurnsLoaded, ...graph }: ComponentProps<typeof LazyTrajectoryGraph> & {
  /** Absent when the turns on the page already have their tool calls. */
  wholeDocument?: WholeDocument;
  /** With turns missing, the viewer itself says that the rest could not be read. */
  allTurnsLoaded: boolean;
}) {
  const status = wholeDocument?.status;
  const load = wholeDocument?.load;
  useEffect(() => {
    if (status === WholeDocumentStatus.Idle) load?.();
  }, [status, load]);
  return (
    <>
      {allTurnsLoaded && status === WholeDocumentStatus.Failed && (
        <div role="status">
          <FeedbackPanel variant="error" title="could not read the tool calls">
            This draws the turns without them.
            {' '}
            <Button variant="secondary" size="sm" onClick={load}>{READ_AGAIN}</Button>
          </FeedbackPanel>
        </div>
      )}
      <Suspense fallback={<Skeleton className="h-[min(72vh,760px)] min-h-[480px]" />}>
        {/* The engine redraws only when the number of turns changes, and the whole
            session can have as many turns as the page: a new key draws it again. */}
        <LazyTrajectoryGraph key={status === WholeDocumentStatus.Ready ? 'whole' : 'loaded'} {...graph} />
      </Suspense>
    </>
  );
}
