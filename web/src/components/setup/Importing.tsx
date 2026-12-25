'use client';

import { Check } from 'lucide-react';
import { Button } from '@/lib/ft-ui';
import type { KickstartIngest, SyncIngestStatus } from '@/lib/kickstart/model';
import { KickstartIngestState } from '@/lib/kickstart/values';
import { SETUP_COPY } from '@/lib/setup/copy';
import { formatCount, formatElapsed, formatTimeLeft } from '@/lib/setup/format';
import { useElapsedSeconds, useImportProgress } from '@/lib/setup/useImportProgress';
import { SetupShell, type SetupRail } from './SetupShell';
import { ServerText } from '@/components/ServerText';

/**
 * The import, with its total under the title. Every number is the
 * server's: how many sessions the run will read is known only once it has found
 * them, so until then the page says it is looking and shows no count.
 */
export function Importing({
  rail,
  ingest,
  notes,
  error,
  importAgain,
  onStatus,
  onExit,
  onFinish,
}: {
  rail: SetupRail;
  ingest: KickstartIngest;
  notes: readonly string[];
  error: Error | null;
  importAgain: () => void;
  /** Told how the import stands, each time the page asks. */
  onStatus: (status: SyncIngestStatus) => void;
  onExit: () => void;
  onFinish: () => void;
}) {
  const running = ingest.state === KickstartIngestState.Running;
  const done = ingest.state === KickstartIngestState.Idle;
  const progress = useImportProgress(running, onStatus);
  const seconds = useElapsedSeconds(running);
  const imported = ingest.new + ingest.updated;
  const percent = done ? 100 : progress === null ? 0 : Math.round((progress.done / progress.total) * 100);

  let count: string = SETUP_COPY.finding;
  if (done && imported === 0) count = SETUP_COPY.nothingNew;
  else if (done) count = `${formatCount(imported)} ${imported === 1 ? 'session' : 'sessions'} imported`;
  else if (progress !== null) count = `${formatCount(progress.done)} of ${formatCount(progress.total)} ${progress.total === 1 ? 'session' : 'sessions'}`;
  else if (!running) count = ingest.state.label;

  let title: string = SETUP_COPY.importing;
  if (done) title = imported === 0 ? SETUP_COPY.importedNothing : SETUP_COPY.imported;
  else if (ingest.state === KickstartIngestState.Failed) title = SETUP_COPY.importStopped;
  // Every session was read and the import still failed. A full bar would say that
  // they all came in.
  const readAll = !running && !done && progress !== null && progress.done >= progress.total;
  const left = running && progress !== null ? formatTimeLeft({ ...progress.pace, left: progress.total - progress.done }) : null;

  return (
    <SetupShell
      title={title}
      rail={rail}
      onExit={onExit}
      footStart={
        <span className="setup-foot-note">
          <Check className="setup-ok" aria-hidden="true" /> setup saved
        </span>
      }
      primary={{ label: 'finish', run: onFinish, disabled: running }}
    >
      <div className="setup-import">
        <div className="setup-import-top">
          <h2 className="setup-h-step">{title}</h2>
          {notes.length > 0 && (
            <ul className="setup-notes" aria-label="notes from the save">
              {notes.map((note, index) => (
                <li key={`${index}:${note}`}><ServerText>{note}</ServerText></li>
              ))}
            </ul>
          )}
          {ingest.note !== null && <p className="setup-sub"><ServerText>{ingest.note}</ServerText></p>}
          {ingest.error !== null && (
            <p className="ks-refusal" role="alert">
              <ServerText>{ingest.error}</ServerText>
            </p>
          )}
          {error !== null && (
            <p className="ks-refusal" role="alert">
              <ServerText>{error.message}</ServerText>
            </p>
          )}
          {!running && !done && (
            <Button variant="secondary" className="setup-btn" onClick={importAgain}>
              try again
            </Button>
          )}
        </div>
        {!readAll && (
          <div className="setup-total">
            <div className="setup-total-line">
              <span className="setup-total-n" role="status">
                {count}
              </span>
              {seconds > 0 && <span className="setup-total-t">{formatElapsed(seconds)}{running ? ' so far' : ''}{left !== null && ` · ${left}`}</span>}
            </div>
            <div
              className="setup-bar"
              role="progressbar"
              aria-label="sessions imported"
              aria-valuemin={0}
              aria-valuemax={progress?.total ?? 100}
              aria-valuenow={done ? (progress?.total ?? 100) : progress?.done}
              data-done={done || undefined}
              data-looking={running && progress === null ? true : undefined}
            >
              <span style={{ transform: `scaleX(${percent / 100})` }} />
            </div>
          </div>
        )}
      </div>
    </SetupShell>
  );
}
