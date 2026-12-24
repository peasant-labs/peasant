'use client';

import { useState } from 'react';
import { CircleX, Loader } from 'lucide-react';
import { LocalOwnerPromptState, type LocalOwnerStatus } from '@peasant-labs/schema';
import { closed } from '@peasant-labs/fairtrade/closed-value';
import { Button } from '@/lib/ft-ui';
import { claimLocalArtifacts, declineLocalOwnerPrompt } from '@/lib/api/localOwner';
import { LOCAL_CLAIM_DECLINE_LABEL, LOCAL_CLAIM_PRIMARY_LABEL } from '@/components/LocalClaimPrompt';

/** The row's own controls' copy: the everything-claim is this row's second
 * action, and the row leads with its own label. */
export const LOCAL_CLAIM_ALL_LABEL = 'claim everything';
export const LOCAL_OWNERSHIP_LABEL = 'local ownership';
/** What a signed-out reader sees instead of the claim controls. */
export const LOCAL_OWNERSHIP_SIGN_IN_HINT = 'sign in to claim them for your peasant online account.';
/** The read-failure line and the retry control, defined once for the row and
 * its tests. */
export const LOCAL_OWNERSHIP_READ_FAILED_COPY = 'the local ownership could not be read.';
export const LOCAL_OWNERSHIP_RETRY_LABEL = 'retry';
/** The prompt-state line, in the account's own words, keyed by the contract's
 * prompt states. */
export const LOCAL_OWNERSHIP_STATE_COPY = Object.freeze({
  [LocalOwnerPromptState.Due]: 'claiming records that this computer\'s sessions and annotations are yours.',
  [LocalOwnerPromptState.Declined]: 'you said not now; the claim stays available here for later.',
  [LocalOwnerPromptState.Completed]: 'you claimed this computer for your account; the claim control stays for later.',
} as const);

// The decision in flight. A closed set next to its owner: a renamed or removed
// member breaks this file at compile time instead of stranding a literal.
const PendingAction = Object.freeze({
  None: closed('none', 'nothing in flight'),
  Claim: closed('claim', 'claiming'),
  ClaimAll: closed('claim-all', 'claiming everything'),
  Decline: closed('decline', 'declining'),
  Failed: closed('failed', 'not recorded'),
} as const);
type PendingAction = (typeof PendingAction)[keyof typeof PendingAction];

/**
 * The local ownership control in the settings account section, from
 * GET /api/v1/local-owner. The claim and decline controls stay available here
 * after the one-time prompt was declined or completed, so a later sign-in can
 * claim from this row and "not now" can be recorded again at any time; while
 * the prompt is due they are the prompt's own two actions. A claim here is the
 * same explicit claim `peasant user claim` records: it appends to the claim
 * log and completes the prompt for this account scope. A decline records
 * "not now" and writes no claim entry; declining an already-declined prompt
 * changes nothing.
 */
export function LocalOwnershipRow({ status, readError, onRetry, onChanged }: {
  /** null while the status is being read. */
  status: LocalOwnerStatus | null;
  readError?: string | null;
  onRetry?: () => void;
  onChanged: () => void | Promise<void>;
}) {
  const [pending, setPending] = useState<PendingAction>(PendingAction.None);
  const [error, setError] = useState<string | null>(null);

  const act = async (action: Exclude<PendingAction, typeof PendingAction.None | typeof PendingAction.Failed>) => {
    setPending(action);
    setError(null);
    try {
      if (action === PendingAction.Decline) {
        await declineLocalOwnerPrompt();
      } else {
        await claimLocalArtifacts(action === PendingAction.ClaimAll);
      }
      setPending(PendingAction.None);
      await onChanged();
    } catch (failure) {
      setPending(PendingAction.Failed);
      setError(failure instanceof Error ? failure.message : String(failure));
    }
  };

  const signedIn = status?.prompt.account != null;
  const state = status?.prompt.state;
  const sessions = status?.ownership.sessions;
  const annotations = status?.ownership.annotations;
  const failed = pending === PendingAction.Failed;
  const busy = pending !== PendingAction.None && !failed;

  const counts = status === null
    ? (readError ? LOCAL_OWNERSHIP_READ_FAILED_COPY : 'reading the local ownership of this computer.')
    : `${countSummary(sessions, 'session')} indexed and ${countSummary(annotations, 'annotation')} saved here.`;
  const help = status === null
    ? counts
    : [
        counts,
        unclaimedSummary(sessions, annotations),
        stateLine(state),
      ].filter((line) => line !== '').join(' ');

  return (
    <div className={`srow srow-${failed ? PendingAction.Failed.wire : 'idle'}`} data-status={failed ? PendingAction.Failed.wire : 'idle'} data-local-ownership>
      <span className="srow-text-col">
        <span className="srow-label">{LOCAL_OWNERSHIP_LABEL}</span>
        <span className="srow-help">{help}</span>
        {readError && <span className="srow-error" role="alert">{readError}</span>}
        {failed && error && <span className="srow-error" role="alert">{error}</span>}
      </span>
      {readError && onRetry && <Button variant="secondary" size="sm" onClick={onRetry}>{LOCAL_OWNERSHIP_RETRY_LABEL}</Button>}
      {status !== null && signedIn && (
        <span className="srow-control">
          <Button variant="primary" size="sm" onClick={() => { void act(PendingAction.Claim); }} disabled={busy} loading={pending === PendingAction.Claim}>
            {LOCAL_CLAIM_PRIMARY_LABEL}
          </Button>
          <Button variant="secondary" size="sm" onClick={() => { void act(PendingAction.ClaimAll); }} disabled={busy} loading={pending === PendingAction.ClaimAll}>
            {LOCAL_CLAIM_ALL_LABEL}
          </Button>
          {/* The decline control stays available once the prompt is settled:
              it records "not now" again and appends nothing. */}
          <Button variant="ghost" size="sm" onClick={() => { void act(PendingAction.Decline); }} disabled={busy} loading={pending === PendingAction.Decline}>
            {LOCAL_CLAIM_DECLINE_LABEL}
          </Button>
          <span className={`srow-status srow-status-${failed ? PendingAction.Failed.wire : 'idle'}`} aria-live="polite">
            {pending === PendingAction.Claim && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>{PendingAction.Claim.label}</span></>}
            {pending === PendingAction.ClaimAll && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>{PendingAction.ClaimAll.label}</span></>}
            {pending === PendingAction.Decline && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>{PendingAction.Decline.label}</span></>}
            {failed && <><CircleX className="srow-status-icon" aria-hidden="true" /><span>{PendingAction.Failed.label}</span></>}
          </span>
        </span>
      )}
      {status !== null && !signedIn && <span className="srow-help stg-muted">{LOCAL_OWNERSHIP_SIGN_IN_HINT}</span>}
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
  if (state === undefined || !(state in LOCAL_OWNERSHIP_STATE_COPY)) return '';
  return LOCAL_OWNERSHIP_STATE_COPY[state as keyof typeof LOCAL_OWNERSHIP_STATE_COPY];
}
