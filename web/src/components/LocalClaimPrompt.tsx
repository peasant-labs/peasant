'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { LocalOwnerPromptState, type LocalOwnerStatus } from '@peasant-labs/schema';
import { Button, FeedbackPanel } from '@/lib/ft-ui';
import { claimLocalArtifacts, declineLocalOwnerPrompt, fetchLocalOwnerStatus } from '@/lib/api/localOwner';

/**
 * The one-time web claim prompt, shown while the server computes the prompt as
 * due: a signed-in account and no recorded decision for this local owner plus
 * account scope. The server owns the state, so the prompt appears exactly once
 * per data directory and account — a claim (here, in settings, or on the CLI)
 * or a decline records the decision and the prompt never shows again for that
 * scope. Signed out the prompt is not_applicable and stays silent; the
 * settings account section keeps the claim control for later.
 */
export function LocalClaimPrompt() {
  const [status, setStatus] = useState<LocalOwnerStatus | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [pending, setPending] = useState<'none' | 'claim' | 'decline'>('none');
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);

  const read = useCallback(async () => {
    try {
      const read_ = await fetchLocalOwnerStatus();
      if (alive.current) {
        setStatus(read_);
        setError(null);
      }
    } catch (failure) {
      // A prompt that cannot be read is never invented: the control stays in
      // settings, and the next page load reads again.
      if (alive.current) setError(failure instanceof Error ? failure.message : String(failure));
    }
  }, []);

  useEffect(() => { void read(); }, [read]);

  const decide = async (decision: 'claim' | 'decline') => {
    setPending(decision);
    setError(null);
    try {
      const next = decision === 'decline' ? await declineLocalOwnerPrompt() : (await claimLocalArtifacts(false)).status;
      if (alive.current) {
        setStatus(next);
        setPending('none');
      }
    } catch (failure) {
      if (alive.current) {
        setPending('none');
        setError(failure instanceof Error ? failure.message : String(failure));
      }
    }
  };

  // The prompt is the server's decision, not this component's: only a due
  // prompt renders, and any settled state removes it on the next read.
  if (status === null || status.prompt.state !== LocalOwnerPromptState.Due) return null;
  const unclaimedSessions = status.ownership.sessions.unclaimed;
  const unclaimedAnnotations = status.ownership.annotations.unclaimed;

  return (
    <div role="status" data-testid="local-claim-prompt">
      <FeedbackPanel title="claim your local sessions and annotations?">
        {unclaimedSummary(unclaimedSessions, unclaimedAnnotations)} Your peasant online account is signed in on this
        computer; claiming records that what this computer recorded is yours.
      </FeedbackPanel>
      <div className="local-claim-actions">
        <Button variant="primary" size="sm" onClick={() => { void decide('claim'); }} disabled={pending !== 'none'} loading={pending === 'claim'}>
          assign all of this to me
        </Button>
        <Button variant="secondary" size="sm" onClick={() => { void decide('decline'); }} disabled={pending !== 'none'} loading={pending === 'decline'}>
          not now
        </Button>
      </div>
      {error && <p role="alert" className="local-claim-error">{error}</p>}
    </div>
  );
}

/** The unclaimed artifacts, as the prompt's one opening sentence. */
function unclaimedSummary(sessions: number, annotations: number): string {
  const parts: string[] = [];
  if (sessions > 0) parts.push(`${sessions} session${sessions === 1 ? '' : 's'}`);
  if (annotations > 0) parts.push(`${annotations} annotation${annotations === 1 ? '' : 's'}`);
  if (parts.length === 0) return 'Nothing is recorded here yet; claiming still records the decision for this account.';
  return `${parts.join(' and ')} here still name${parts.length === 1 && (sessions === 1 || annotations === 1) ? 's' : ''} no owner.`;
}
