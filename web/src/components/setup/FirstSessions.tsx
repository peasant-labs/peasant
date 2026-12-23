'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Button, FeedbackPanel, ProviderIcon, Skeleton } from '@/lib/ft-ui';
import { ConflictPane } from '@/components/kickstart/ConflictPane';
import { ScanNotice, ScanProgress, useFinishedScans } from '@/components/kickstart/SelectionStep';
import { formatCount } from '@/lib/setup/format';
import { SETUP_COPY } from '@/lib/setup/copy';
import { selectableIds, sessionRows, type ForestNode } from '@/lib/setup/forest';
import { harnessName, SETUP_HARNESSES } from '@/lib/setup/harnesses';
import { FIRST_SESSIONS_STEP, SAVED_STEPS } from '@/lib/setup/steps';
import { kickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartField } from '@/lib/kickstart/model';
import { useKickstartSession } from '@/lib/kickstart/useKickstartSession';
import { KickstartCloseReason, KickstartIngestState, KickstartScanState, KickstartScope } from '@/lib/kickstart/values';
import { selectedIds, treeField } from '@/lib/kickstart/view';
import { Importing } from './Importing';
import { SetupDone } from './SetupDone';
import { FirstSessionsList } from './FirstSessionsList';
import { SetupPicture } from './SetupPicture';
import { SetupShell, type SetupAction, type SetupRail } from './SetupShell';

const NO_ROWS: readonly ForestNode[] = [];
const NO_IDS: readonly string[] = [];
const TITLE = 'first sessions';

const SAVED_IDS: ReadonlySet<string> = new Set(SAVED_STEPS.map((step) => step.id));
const ALL_IDS: ReadonlySet<string> = new Set([...SAVED_IDS, FIRST_SESSIONS_STEP]);
const RAIL_STEPS = [...SAVED_STEPS, { id: FIRST_SESSIONS_STEP, label: 'first sessions (optional)' }];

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
 * what starts the import.
 */
export function FirstSessions({
  startEmpty,
  notes,
  onBack,
  onExit,
  onFinish,
}: {
  /** The first save on this computer: nothing is chosen until the person chooses. */
  startEmpty: boolean;
  /** What the save of the three steps had to say, if anything. */
  notes: readonly string[];
  onBack: () => void;
  onExit: () => void;
  onFinish: () => void;
}) {
  const api = useKickstartSession(KickstartScope.Selection);
  const { session, tree, scan, ending } = api;
  const copy = kickstartCopy(KickstartScope.Selection);
  const [skipped, setSkipped] = useState(false);
  const [finished, setFinished] = useState(false);
  const finishedScans = useFinishedScans(scan);

  const nodes: readonly ForestNode[] = tree === null ? NO_ROWS : tree.nodes;
  const field = useMemo(() => session?.stops.map(treeField).find((found) => found !== undefined), [session]);
  const { ids: chosen, error: chosenError } = useMemo(() => chosenOf(field), [field]);
  const total = useMemo(() => sessionRows(nodes).length, [nodes]);
  const scanned = scan !== null && scan.state === KickstartScanState.Done;

  // With no saved choice the server starts from every session. On a first setup
  // that default is cleared once, before the list is drawn, so what is imported
  // is what the person ticked. A choice already made in this session is kept.
  const [cleared, setCleared] = useState(!startEmpty);
  const clearing = useRef(false);
  const { selectIds } = api;
  useEffect(() => {
    if (cleared || clearing.current || !scanned || tree === null || field === undefined) return;
    const every = selectableIds(tree.nodes);
    const held = new Set(chosen);
    if (every.length === 0 || !every.every((id) => held.has(id))) {
      setCleared(true);
      return;
    }
    clearing.current = true;
    // A refusal is shown by the page; the list is drawn either way.
    void selectIds([]).then(() => setCleared(true));
  }, [chosen, cleared, field, scanned, selectIds, tree]);

  const onSelectionChange = useCallback((ids: readonly string[]) => void selectIds(ids), [selectIds]);

  const committed = ending?.committed ?? null;
  const rail = (completed: ReadonlySet<string>): SetupRail => ({
    steps: RAIL_STEPS,
    current: FIRST_SESSIONS_STEP,
    completed,
    reachable: committed === null && !skipped ? SAVED_IDS : new Set(),
    onJump: onBack,
  });

  if (skipped || finished) {
    const ingest = api.ingest ?? committed?.ingest ?? null;
    return (
      <SetupDone
        rail={{ ...rail(finished ? ALL_IDS : SAVED_IDS), current: null }}
        imported={ingest === null ? 0 : ingest.new + ingest.updated}
        onExit={onExit}
        onFinish={onFinish}
      />
    );
  }
  if (committed !== null) {
    return (
      <Importing
        rail={rail(SAVED_IDS)}
        ingest={api.ingest ?? committed.ingest}
        notes={committed.diagnostics}
        error={api.importError}
        importAgain={() => void api.importNow()}
        onExit={onExit}
        onFinish={() => setFinished(true)}
      />
    );
  }

  const skip = () => setSkipped(true);
  const expired = ending !== null && ending.reason === KickstartCloseReason.Expired;
  const failure = expired || api.openError !== null;
  const empty = !failure && scanned && tree !== null && total === 0;
  const listing = !failure && !empty && tree !== null && cleared && total > 0;
  const primary: SetupAction = listing
    ? { label: chosen.length > 0 ? `import ${formatCount(chosen.length)}` : 'import', run: () => void api.commit(), disabled: chosen.length === 0 || api.pending > 0, busy: api.committing }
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
            <li key={`${index}:${note}`}>{note}</li>
          ))}
        </ul>
      )}
      {problems.map((problem) => (
        <p key={problem.message} className="ks-refusal" role="alert">
          {problem.message}
        </p>
      ))}
      {failure ? (
        <FeedbackPanel variant={expired ? 'empty' : 'error'} title={expired ? copy.expired.title : copy.openFailed}>
          <span>{expired ? copy.expired.body : api.openError?.message}</span>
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
          <ScanProgress api={api} />
          <ScanNotice scan={scan} />
          {api.treeError !== null && (
            <FeedbackPanel variant="error" title="the sessions could not be listed">
              <span>{api.treeError.message}</span>
              <Button variant="secondary" size="sm" onClick={() => void api.reloadTree()}>
                try again
              </Button>
            </FeedbackPanel>
          )}
          {chosenError !== null && (
            <FeedbackPanel variant="error" title="the selection cannot be shown">
              <span>{chosenError}</span>
            </FeedbackPanel>
          )}
          {!listing && api.treeError === null && scan?.state !== KickstartScanState.Error && <Skeleton label="listing your sessions" lines={4} />}
          {listing && (
            <FirstSessionsList nodes={nodes} chosen={chosen} onSelectionChange={onSelectionChange} sessionId={session?.id ?? null} scanGeneration={finishedScans} />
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
        <ul className="setup-harnesses">
          {SETUP_HARNESSES.map((harness) => (
            <li key={harness}>
              <ProviderIcon harness={harness} accent /> {harnessName(harness)}
            </li>
          ))}
        </ul>
        <Button variant="secondary" className="setup-btn" onClick={rescan}>
          scan again
        </Button>
      </div>
      <SetupPicture picture="empty" />
    </div>
  );
}
