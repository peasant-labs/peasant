'use client';

import { lazy, Suspense, useMemo, useRef, useState } from 'react';
import { Button, FeedbackPanel, Progress, SelectionNodeKind, SelectionTree, Skeleton } from '@/lib/ft-ui';
import type { KickstartField, KickstartScan } from '@/lib/kickstart/model';
import type { KickstartSessionApi } from '@/lib/kickstart/useKickstartSession';
import { useKickstartPreview } from '@/lib/kickstart/usePreview';
import { scanPercent, selectedIds } from '@/lib/kickstart/view';
import { KickstartScanState } from '@/lib/kickstart/values';
import { ExampleLines } from './PrivacyStep';
import PreviewSlot, { PreviewSlotContent } from './PreviewSlot';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { useSelectedIds } from '@/lib/kickstart/useSelectedIds';
import { SETUP_COPY } from '@/lib/setup/copy';
import { ServerText } from '@/components/ServerText';

// The transcript viewer is large; it loads the first time a session row is previewed.
const SessionPreview = lazy(() => import('./SessionPreview'));

/**
 * The selection stop: the server's forest in fairtrade's SelectionTree, the
 * discovery job's progress, and a preview of the row the reader is on.
 *
 * The tree draws each row's `state` and `locked` as the server sent them and
 * is given the server's selected ids as `value`; a toggle sends the ids it
 * reports back as the session's answer. Nothing here derives membership.
 */

const countFormat = new Intl.NumberFormat('en-US');

/** The rows of a forest that has not been read: one array, so the tree is not handed a new list each render. */
const NO_ROWS: readonly never[] = [];
const NO_IDS: readonly string[] = [];

export function ScanProgress({ api }: { api: KickstartSessionApi }) {
  const scan = api.scan;
  if (scan === null) return null;
  if (scan.state === KickstartScanState.Error) {
    return (
      <FeedbackPanel variant="error" title="the scan did not finish">
        <span>{scan.error === null ? 'peasant gave no reason. scan again; if it repeats, check the peasant log.' : <ServerText>{scan.error}</ServerText>}</span>
        <Button variant="secondary" size="sm" onClick={() => void api.rescan()}>
          scan again
        </Button>
      </FeedbackPanel>
    );
  }
  if (scan.state === KickstartScanState.Running || scan.state === KickstartScanState.Idle) {
    const percent = scanPercent(scan);
    return (
      <div className="ks-scan" role="status">
        <Progress
          value={percent ?? 0}
          showPct={percent !== null}
          ariaLabel="scan progress"
          label={scan.phase ?? scan.state.label}
        />
        {scan.total > 0 && (
          <span className="ks-counts">
            <span className="ks-num">{countFormat.format(scan.done)}</span> of <span className="ks-num">{countFormat.format(scan.total)}</span>
          </span>
        )}
      </div>
    );
  }
  return null;
}

/**
 * What a finished scan could not read, in the server's words. It is its own
 * field on the scan, drawn once the scan is done; the progress line's `phase`
 * is only for a scan that is still running and is never read after it ends.
 */
export function ScanNotice({ scan }: { scan: KickstartScan | null }) {
  if (scan === null || scan.state !== KickstartScanState.Done || scan.notice === null) return null;
  return (
    <p className="ks-help" role="status">
      <span className="ks-field-label">note from the scan:</span> <ServerText>{scan.notice}</ServerText>
    </p>
  );
}

/**
 * A number that changes each time a scan finishes after the page drew it. A
 * finished scan closes an open session preview: its rows may have moved.
 */
export function useFinishedScans(scan: KickstartScan | null): number {
  const last = useRef(scan?.state ?? null);
  const [finished, setFinished] = useState(0);
  const state = scan?.state ?? null;
  if (last.current !== state) {
    const done = state === KickstartScanState.Done && last.current !== null;
    last.current = state;
    if (done) setFinished((count) => count + 1);
  }
  return finished;
}

export function SelectionStep({ field, api }: { field: KickstartField; api: KickstartSessionApi }) {
  const { tree, scan, session } = api;
  const [highlighted, setHighlighted] = useState<string | null>(null);
  const finishedScans = useFinishedScans(scan);

  // The rows are the contract's own, validated where they were read; the tree
  // draws their kind and state, so the page names neither.
  const rows = tree === null ? NO_ROWS : tree.nodes;
  // A session row is read raw over the socket, in the transcript viewer; a
  // project or branch row keeps the server's typed lines over HTTP.
  const highlightedRow = highlighted === null ? null : rows.find((node) => node.id === highlighted) ?? null;
  const sessionRow = highlightedRow !== null && highlightedRow.kind === SelectionNodeKind.Session.wire ? highlightedRow : null;
  const preview = useKickstartPreview(session?.id ?? null, sessionRow === null ? highlighted : null);
  const selection = useMemo(() => {
    try {
      return { ids: selectedIds(field), error: null };
    } catch (failure) {
      return { ids: null, error: failure instanceof Error ? failure.message : String(failure) };
    }
  }, [field]);

  const { ids: chosen, select } = useSelectedIds(selection.ids ?? NO_IDS, api.selectIds);
  // Before the scan has ended and its rows are here, an empty list is not known to be all there is.
  const nothingFound = tree !== null && rows.length === 0 && scan !== null && scan.state === KickstartScanState.Done && !api.treeLoading;
  const listing = api.treeError === null && (tree === null || (rows.length === 0 && !nothingFound && scan?.state !== KickstartScanState.Error));
  const sessions = rows.filter((node) => node.kind === SelectionNodeKind.Session.wire).length;

  return (
    <div className="ks-field">
      {field.description !== null && <p className="ks-help">{field.description}</p>}
      <ScanProgress api={api} />
      <ScanNotice scan={scan} />
      {scan !== null && scan.droppedSelections > 0 && (
        <p className="ks-help" role="status">
          <span className="ks-num">{countFormat.format(scan.droppedSelections)}</span> saved{' '}
          {scan.droppedSelections === 1 ? 'choice is' : 'choices are'} no longer on disk
          {scan.droppedLabels.length > 0 && <>: <span {...feedbackMaskProps(MaskCategory.SensitiveInputs)}>{scan.droppedLabels.join(', ')}</span></>}.
        </p>
      )}
      {scan !== null && scan.lockedNodes > 0 && (
        <p className="ks-help" role="status">
          <span className="ks-num">{countFormat.format(scan.lockedNodes)}</span>{' '}
          {scan.lockedNodes === 1 ? 'row is' : 'rows are'} locked because a saved rule is ambiguous. locked rows are shown and cannot be changed here.
        </p>
      )}
      {api.treeError !== null && (
        <FeedbackPanel variant="error" title="the sessions could not be listed">
          <ServerText>{api.treeError.message}</ServerText>
          <Button variant="secondary" size="sm" onClick={() => void api.reloadTree()}>
            try again
          </Button>
        </FeedbackPanel>
      )}
      {selection.error !== null && (
        <FeedbackPanel variant="error" title="the selection cannot be shown">
          <ServerText>{selection.error}</ServerText>
        </FeedbackPanel>
      )}
      {listing && <Skeleton label="listing your sessions" lines={3} />}
      {tree !== null && selection.ids !== null && (rows.length > 0 || nothingFound) && (
        <div className="ks-select">
          {rows.length === 0 ? (
            <FeedbackPanel variant="empty" title={SETUP_COPY.noSessionsTitle}>
              <span>scan again once you&apos;ve used a harness.</span>
            </FeedbackPanel>
          ) : (
            <div className="ks-tree" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
              <SelectionTree nodes={rows} value={chosen} onSelectionChange={select} onPreview={setHighlighted} previewId={highlighted} ariaLabel="sessions to import" />
            </div>
          )}
          <div className="ks-preview" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
            {highlighted === null && (
              <PreviewSlot content={PreviewSlotContent.State}>
                <p className="ks-help">click a title to read the start of it. previewing does not select it. use its checkbox to import it.</p>
              </PreviewSlot>
            )}
            {sessionRow !== null && session !== null && (
              <Suspense fallback={<PreviewSlot content={PreviewSlotContent.State}><Skeleton label="reading the preview" avatar={false} lines={2} /></PreviewSlot>}>
                <SessionPreview sessionId={session.id} nodeId={sessionRow.id} label={sessionRow.label} scanGeneration={finishedScans} />
              </Suspense>
            )}
            {preview.loading && <Skeleton label="reading the preview" avatar={false} lines={2} />}
            {preview.error !== null && <p className="ks-refusal" role="alert">{preview.error.message}</p>}
            {preview.lines !== null && (preview.lines.length === 0
              ? <p className="ks-help">this row has nothing to preview.</p>
              : <ExampleLines lines={preview.lines} label="preview lines" />)}
          </div>
        </div>
      )}
      {tree !== null && rows.length > 0 && (
        <p className="ks-counts">
          <span className="ks-counts-desktop"><span className="ks-num">{countFormat.format(sessions)}</span> {sessions === 1 ? 'session' : 'sessions'} found
          {selection.ids !== null && (
            <>
              , <span className="ks-num">{countFormat.format(selection.ids.length)}</span> chosen
            </>
          )}</span>
          {selection.ids !== null && <span className="ks-counts-mobile"><span className="ks-num">{countFormat.format(selection.ids.length)}</span> {selection.ids.length === 1 ? 'session' : 'sessions'} chosen</span>}
        </p>
      )}
      {(scan === null || scan.state !== KickstartScanState.Error) && (
        <div className="ks-answers">
          <Button variant="ghost" size="sm" onClick={() => void api.rescan()}>
            scan again
          </Button>
        </div>
      )}
      {field.refusal !== null && (
        <p className="ks-refusal" role="alert">
          <ServerText>{field.refusal.error}</ServerText>
        </p>
      )}
    </div>
  );
}
