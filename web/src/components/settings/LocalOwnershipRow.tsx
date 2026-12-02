'use client';

import { useState } from 'react';
import { CircleX, Loader } from 'lucide-react';
import { LocalOwnerPromptState, type LocalOwnerStatus } from '@peasant-labs/schema';
import { Button } from '@/lib/ft-ui';
import { claimLocalArtifacts, declineLocalOwnerPrompt } from '@/lib/api/localOwner';

/**
 * The local ownership control in the settings account section, from
 * GET /api/v1/local-owner. The claim control stays available here after the
 * one-time prompt was declined or completed, so a later sign-in can claim from
 * this row; "not now" is the decline control the prompt offers. A claim here
 * is the same explicit claim `peasant user claim` records: it appends to the
 * claim log and completes the prompt for this account scope.
 */
export function LocalOwnershipRow({ status, readError, onRetry, onChanged }: {
  /** null while the status is being read. */
  status: LocalOwnerStatus | null;
  readError?: string | null;
  onRetry?: () => void;
  onChanged: () => void | Promise<void>;
}) {
  type Pending = 'none' | 'claim' | 'claim-all' | 'decline' | 'failed';
  const [pending, setPending] = useState<Pending>('none');
  const [error, setError] = useState<string | null>(null);

  const act = async (action: 'claim' | 'claim-all' | 'decline') => {
    setPending(action);
    setError(null);
    try {
      if (action === 'decline') {
        await declineLocalOwnerPrompt();
      } else {
        await claimLocalArtifacts(action === 'claim-all');
      }
      setPending('none');
      await onChanged();
    } catch (failure) {
      setPending('failed');
      setError(failure instanceof Error ? failure.message : String(failure));
    }
  };

  const signedIn = status?.prompt.account != null;
  const state = status?.prompt.state;
  const sessions = status?.ownership.sessions;
  const annotations = status?.ownership.annotations;

  const label = 'local ownership';
  const counts = status === null
    ? (readError ? 'the local ownership could not be read.' : 'reading the local ownership of this computer.')
    : `${countSummary(sessions, 'session')} and ${countSummary(annotations, 'annotation')} are recorded here.`;
  const help = status === null
    ? counts
    : [
        counts,
        unclaimedSummary(sessions, annotations),
        stateLine(state),
      ].filter((line) => line !== '').join(' ');

  return (
    <div className={`srow srow-${pending === 'failed' ? 'failed' : 'idle'}`} data-status={pending === 'failed' ? 'failed' : 'idle'} data-local-ownership>
      <span className="srow-text-col">
        <span className="srow-label">{label}</span>
        <span className="srow-help">{help}</span>
        {readError && <span className="srow-error" role="alert">{readError}</span>}
        {pending === 'failed' && error && <span className="srow-error" role="alert">{error}</span>}
      </span>
      {readError && onRetry && <Button variant="secondary" size="sm" onClick={onRetry}>retry</Button>}
      {status !== null && signedIn && (
        <span className="srow-control">
          <Button variant="primary" size="sm" onClick={() => { void act('claim'); }} disabled={pending !== 'none' && pending !== 'failed'} loading={pending === 'claim'}>
            assign all of this to me
          </Button>
          <Button variant="secondary" size="sm" onClick={() => { void act('claim-all'); }} disabled={pending !== 'none' && pending !== 'failed'} loading={pending === 'claim-all'}>
            claim everything
          </Button>
          {state === LocalOwnerPromptState.Due && (
            <Button variant="ghost" size="sm" onClick={() => { void act('decline'); }} disabled={pending !== 'none' && pending !== 'failed'} loading={pending === 'decline'}>
              not now
            </Button>
          )}
          <span className={`srow-status srow-status-${pending === 'failed' ? 'failed' : 'idle'}`} aria-live="polite">
            {pending === 'claim' && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>claiming</span></>}
            {pending === 'claim-all' && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>claiming everything</span></>}
            {pending === 'decline' && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>declining</span></>}
            {pending === 'failed' && <><CircleX className="srow-status-icon" aria-hidden="true" /><span>not recorded</span></>}
          </span>
        </span>
      )}
      {status !== null && !signedIn && <span className="srow-help stg-muted">sign in to claim them for your peasant online account.</span>}
    </div>
  );
}

/** One kind's count as a phrase: "2 sessions". */
function countSummary(counts: { total: number } | undefined, noun: string): string {
  const total = counts?.total ?? 0;
  return `${total} ${noun}${total === 1 ? '' : 's'}`;
}

/** What is still unclaimed, said only when something is. */
function unclaimedSummary(sessions: { total: number; unclaimed: number } | undefined, annotations: { total: number; unclaimed: number } | undefined): string {
  const unclaimed = (sessions?.unclaimed ?? 0) + (annotations?.unclaimed ?? 0);
  if (unclaimed === 0) return '';
  const parts: string[] = [];
  if (sessions?.unclaimed) parts.push(`${sessions.unclaimed} session${sessions.unclaimed === 1 ? '' : 's'}`);
  if (annotations?.unclaimed) parts.push(`${annotations.unclaimed} annotation${annotations.unclaimed === 1 ? '' : 's'}`);
  return `${parts.join(' and ')} still name no owner.`;
}

/** The prompt-state line, in the account's own words. */
function stateLine(state: LocalOwnerPromptState | undefined): string {
  switch (state) {
    case LocalOwnerPromptState.Due:
      return 'claiming records that this computer\'s sessions and annotations are yours.';
    case LocalOwnerPromptState.Declined:
      return 'you said not now; the claim stays available here for later.';
    case LocalOwnerPromptState.Completed:
      return 'you claimed this computer for your account; the claim control stays for later.';
    default:
      return '';
  }
}
