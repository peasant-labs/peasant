'use client';

import { useEffect, useMemo, useState } from 'react';
import { HarnessList } from '@/components/HarnessList';
import { Button, FeedbackPanel, Skeleton } from '@/lib/ft-ui';
import { FieldControl } from '@/components/kickstart/ChoiceStep';
import { ConflictPane } from '@/components/kickstart/ConflictPane';
import { StaleNotice } from '@/components/kickstart/StaleNotice';
import { ScanNotice, ScanProgress, useFinishedScans } from '@/components/kickstart/SelectionStep';
import { fetchSyncIngestStatus } from '@/lib/kickstart/client';
import { formatCount } from '@/lib/setup/format';
import { SETUP_COPY } from '@/lib/setup/copy';
import { sessionRows, type ForestNode } from '@/lib/setup/forest';
import { FIRST_SESSIONS_RAIL_STEP, FIRST_SESSIONS_STEP, SAVED_STEPS } from '@/lib/setup/steps';
import { kickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartField } from '@/lib/kickstart/model';
import { useKickstartSession } from '@/lib/kickstart/useKickstartSession';
import { useNewProjectsBox } from '@/lib/setup/useNewProjectsBox';
import { useSelectedIds } from '@/lib/kickstart/useSelectedIds';
import { KickstartCloseReason, KickstartScanState, KickstartScope, SyncIngestStatusState } from '@/lib/kickstart/values';
import { selectedIds, treeField } from '@/lib/kickstart/view';
import { Importing } from './Importing';
import { SetupDone } from './SetupDone';
import { FirstSessionsList } from './FirstSessionsList';
import { SetupPicture } from './SetupPicture';
import { SetupShell, type SetupAction, type SetupRail } from './SetupShell';
import { ServerText } from '@/components/ServerText';

const NO_ROWS: readonly ForestNode[] = [];
const NO_IDS: readonly string[] = [];
const TITLE = 'import sessions';

const SAVED_IDS: ReadonlySet<string> = new Set(SAVED_STEPS.map((step) => step.id));
const ALL_IDS: ReadonlySet<string> = new Set([...SAVED_IDS, FIRST_SESSIONS_STEP]);
const RAIL_STEPS = [...SAVED_STEPS, FIRST_SESSIONS_RAIL_STEP];
/** Setup is over once an import was started or skipped: no step is reopened from the rail. */
const CLOSED_RAIL_STEPS = RAIL_STEPS.map((step) => ({ ...step, locked: true }));

/** The selected ids of the served answer, or none while there is no answer to read. */
function chosenOf(field: KickstartField | undefined): { ids: readonly string[]; error: string | null } {
  if (field === undefined) return { ids: NO_IDS, error: null };
  try {
    return { ids: selectedIds(field), error: null };
  } catch (failure) {
    return { ids: NO_IDS, error: failure instanceof Error ? failure.message : String(failure) };
  }
}

/**
 * The optional step after setup is saved: choose the first sessions, watch them
 * come in, and the finish. It is a session of its own on the server, the one the
 * selection page edits, so a reload or a second tab joins it, and saving it is
 * what starts the import. A page opened while an import runs shows that import.
 */
export function FirstSessions({
  notes,
  onBack,
  onExit,
  onFinish,
}: {
  /** What the save of the three steps had to say, if anything. */
  notes: readonly string[];
  onBack: () => void;
  onExit: () => void;
  onFinish: () => void;
}) {
  const api = useKickstartSession(KickstartScope.Selection);
  const { session, tree, scan, ending, followImport } = api;
  const copy = kickstartCopy(KickstartScope.Selection);
  // This list is the last step of setup, so what expired is setup.
  const away = kickstartCopy(KickstartScope.Full).expired;
  const [skipped, setSkipped] = useState(false);
  const [finished, setFinished] = useState(false);
  const finishedScans = useFinishedScans(scan);
  const box = useNewProjectsBox(api);

  const nodes: readonly ForestNode[] = tree === null ? NO_ROWS : tree.nodes;
  const field = useMemo(() => session?.stops.map(treeField).find((found) => found !== undefined), [session]);
  const { ids: served, error: chosenError } = useMemo(() => chosenOf(field), [field]);
  const { ids: chosen, select } = useSelectedIds(served, api.selectIds);
  const total = useMemo(() => sessionRows(nodes).length, [nodes]);
  const scanned = scan !== null && scan.state === KickstartScanState.Done;

  useEffect(() => {
    let current = true;
    fetchSyncIngestStatus().then(
      (status) => {
        // Only to join one: an end read here is about an import from before this page.
        if (current && status.state === SyncIngestStatusState.Running) followImport(status);
      },
      () => {
        // Unknown: the list is shown, and an import that runs is named when one is started.
      },
    );
    return () => {
      current = false;
    };
  }, [followImport]);

  const committed = ending?.committed ?? null;
  const ingest = api.ingest ?? committed?.ingest ?? null;
  const choosing = ingest === null && !skipped;
  const rail = (completed: ReadonlySet<string>): SetupRail => ({
    steps: choosing ? RAIL_STEPS : CLOSED_RAIL_STEPS,
    current: FIRST_SESSIONS_STEP,
    completed,
    reachable: SAVED_IDS,
    onJump: onBack,
  });

  if (skipped || finished) {
    return (
      <SetupDone
        rail={{ ...rail(finished ? ALL_IDS : SAVED_IDS), current: null }}
        ingest={ingest}
        chosen={chosen.length}
        onExit={onExit}
        onFinish={onFinish}
      />
    );
  }
  if (ingest !== null) {
    return (
      <Importing
        rail={rail(SAVED_IDS)}
        ingest={ingest}
        notes={committed?.diagnostics ?? NO_IDS}
        error={api.importError}
        importAgain={() => void api.importNow()}
        onStatus={followImport}
        onExit={onExit}
        onFinish={() => setFinished(true)}
      />
    );
  }

  const skip = () => setSkipped(true);
  const expired = ending !== null && ending.reason === KickstartCloseReason.Expired;
  const failure = expired || api.openError !== null;
  // The forest is read again when a scan ends: until it is here, nothing is known to be missing.
  const empty = !failure && scanned && tree !== null && !api.treeLoading && total === 0;
  const listing = !failure && !empty && tree !== null && total > 0;
  const primary: SetupAction = listing
    ? { label: chosen.length > 0 ? `import ${formatCount(chosen.length)}` : 'import', run: () => void api.commit(), disabled: chosen.length === 0 || api.pending > 0 || !box.ready, busy: api.committing }
    : { label: 'skip for now', run: skip };

  const conflicts = session === null ? [] : session.conflicts.length > 0 ? session.conflicts : api.refusal;
  const problems = [api.commitError, api.answerError].filter((problem): problem is Error => problem !== null);

  return (
    <SetupShell
      title={TITLE}
      rail={rail(SAVED_IDS)}
      onExit={onExit}
      onBack={onBack}
      primary={primary}
      footLine={listing ? SETUP_COPY.leftOut : undefined}
      footField={listing && box.ready && box.field !== null ? <FieldControl field={box.field} answer={(key, value) => void api.answer(key, value)} /> : undefined}
      footNote={listing && chosen.length > 0 ? <span className="setup-foot-note" role="status">{formatCount(chosen.length)} chosen</span> : undefined}
      footEnd={
        listing ? (
          <Button variant="secondary" className="setup-btn" onClick={skip}>
            skip for now
          </Button>
        ) : undefined
      }
    >
      {notes.length > 0 && (
        <ul className="setup-notes" aria-label="notes from the save">
          {notes.map((note, index) => (
            <li key={`${index}:${note}`}><ServerText>{note}</ServerText></li>
          ))}
        </ul>
      )}
      {problems.map((problem) => (
        <p key={problem.message} className="ks-refusal" role="alert">
          <ServerText>{problem.message}</ServerText>
        </p>
      ))}
      {failure ? (
        <FeedbackPanel variant={expired ? 'empty' : 'error'} title={expired ? away.title : copy.openFailed} className={expired ? 'ks-expired' : undefined}>
          <span>{expired ? away.body : <ServerText>{api.openError?.message}</ServerText>}</span>
          <Button variant="secondary" size="sm" onClick={() => void api.reopen()}>
            {expired ? copy.expired.reopen : 'try again'}
          </Button>
        </FeedbackPanel>
      ) : empty ? (
        <NothingFound rescan={() => void api.rescan()} />
      ) : (
        <>
          {session !== null && conflicts.length > 0 && (
            <ConflictPane copy={copy} session={session} rows={conflicts} resolve={(key, resolution) => void api.resolve(key, resolution)} />
          )}
          {session !== null && <StaleNotice session={session} overwritten={api.overwritten} dismiss={api.dismissOverwritten} />}
          {listing && <p className="setup-sub">{SETUP_COPY.importLead}</p>}
          <ScanProgress api={api} />
          <ScanNotice scan={scan} />
          {api.treeError !== null && (
            <FeedbackPanel variant="error" title="the sessions could not be listed">
              <ServerText>{api.treeError.message}</ServerText>
              <Button variant="secondary" size="sm" onClick={() => void api.reloadTree()}>
                try again
              </Button>
            </FeedbackPanel>
          )}
          {chosenError !== null && (
            <FeedbackPanel variant="error" title="the selection cannot be shown">
              <ServerText>{chosenError}</ServerText>
            </FeedbackPanel>
          )}
          {!listing && api.treeError === null && scan?.state !== KickstartScanState.Error && <Skeleton label="listing your sessions" lines={4} />}
          {listing && (
            <FirstSessionsList nodes={nodes} chosen={chosen} onSelectionChange={select} sessionId={session?.id ?? null} scanGeneration={finishedScans} />
          )}
        </>
      )}
    </SetupShell>
  );
}

/** A finished scan that found nothing: what would change that, and the way to look again. */
function NothingFound({ rescan }: { rescan: () => void }) {
  return (
    <div className="setup-hero">
      <div className="setup-hero-text">
        <h2 className="setup-h-step">{SETUP_COPY.noSessionsTitle}</h2>
        <p className="setup-lede">{SETUP_COPY.noSessionsBody}</p>
        <HarnessList />
        <Button variant="secondary" className="setup-btn" onClick={rescan}>
          scan again
        </Button>
      </div>
      <SetupPicture picture="empty" />
    </div>
  );
}
