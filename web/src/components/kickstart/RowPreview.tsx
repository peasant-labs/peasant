'use client';

import { lazy, Suspense } from 'react';
import { SelectionNodeKind, Skeleton } from '@/lib/ft-ui';
import { useKickstartPreview } from '@/lib/kickstart/usePreview';
import { ExampleLines } from './PrivacyStep';
import PreviewSlot, { PreviewSlotContent } from './PreviewSlot';

// The transcript viewer is large; it loads the first time a session row is previewed.
const SessionPreview = lazy(() => import('./SessionPreview'));

/**
 * The preview of one row of the server's forest, on the selection page and in
 * setup. A session row is read raw over the socket, in the transcript viewer; a
 * project or branch row keeps the server's typed lines over HTTP. `rowId` stays
 * when its row is gone, so the server's own words say so.
 */
export function RowPreview({ sessionId, rowId, rows, scanGeneration }: {
  /** The setup session previews are read through, or null while there is none. */
  sessionId: string | null;
  rowId: string | null;
  rows: readonly { readonly id: string; readonly kind: string; readonly label: string }[];
  /** How many scans ended here: a session is read again after each. */
  scanGeneration: number;
}) {
  const row = rowId === null ? null : rows.find((node) => node.id === rowId) ?? null;
  const sessionRow = row !== null && row.kind === SelectionNodeKind.Session.wire ? row : null;
  const preview = useKickstartPreview(sessionId, sessionRow === null ? rowId : null);
  return (
    <>
      {sessionRow !== null && sessionId !== null && (
        <Suspense fallback={<PreviewSlot content={PreviewSlotContent.State}><Skeleton label="reading the preview" avatar={false} lines={2} /></PreviewSlot>}>
          <SessionPreview sessionId={sessionId} nodeId={sessionRow.id} label={sessionRow.label} scanGeneration={scanGeneration} />
        </Suspense>
      )}
      {preview.loading && <Skeleton label="reading the preview" avatar={false} lines={2} />}
      {preview.error !== null && <p className="ks-refusal" role="alert">{preview.error.message}</p>}
      {preview.lines !== null && (preview.lines.length === 0
        ? <p className="ks-help">this row has nothing to preview.</p>
        : <ExampleLines lines={preview.lines} label="preview lines" />)}
    </>
  );
}
