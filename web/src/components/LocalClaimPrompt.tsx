'use client';

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { LocalOwnerPromptState, type LocalOwnerStatus } from '@peasant-labs/schema';
import { closed } from '@peasant-labs/fairtrade/closed-value';
import { Button, FeedbackPanel } from '@/lib/ft-ui';
import { claimLocalArtifacts, declineLocalOwnerPrompt } from '@/lib/api/localOwner';
import { useLocalOwnerStatus } from '@/hooks/useLocalOwnerStatus';
import { ServerText } from '@/components/ServerText';

/** The primary action's copy, shared by the prompt and the settings row: it
 * claims what is still unclaimed, not what other accounts already own. */
export const LOCAL_CLAIM_PRIMARY_LABEL = 'claim what\'s unclaimed';
/** The decline control's copy, shared by the prompt and the settings row. */
export const LOCAL_CLAIM_DECLINE_LABEL = 'not now';
/** The prompt card's test id, shared with the shell gates. */
export const LOCAL_CLAIM_PROMPT_TESTID = 'local-claim-prompt';

// The decision in flight. A closed set next to its owner: a renamed or removed
// member breaks this file at compile time instead of stranding a literal.
const Pending = Object.freeze({
  None: closed('none', 'nothing in flight'),
  Claim: closed('claim', 'claiming'),
  Decline: closed('decline', 'recording not now'),
} as const);
type Pending = (typeof Pending)[keyof typeof Pending];

/**
 * The one-time web claim prompt, shown while the server computes the prompt as
 * due: a signed-in account and no recorded decision for this local owner plus
 * account scope. The server owns the state, so the prompt appears exactly once
 * per data directory and account — a claim (here, in settings, or on the CLI)
 * or a decline records the decision and the prompt never shows again for that
 * scope. Signed out the prompt is not_applicable and stays silent; the
 * settings account section keeps the claim control for later.
 *
 * The card renders in the shell's notice area at the top of the page column
 * and writes its measured height to --app-notice-height while it shows (the
 * mechanism the local offline notice uses), so the shell's full-height pages
 * budget for it and the app stays within its viewport. On a phone the card
 * presents compactly and the budget under it stays usable. It stands down
 * while the local app is unreachable: the offline notice owns the stopped-app
 * story (PageNotices), so the two notices never stack and the published
 * height always has one measuring owner.
 */
export function LocalClaimPrompt({ offline }: { offline: boolean }) {
  const { status: readStatus, read } = useLocalOwnerStatus();
  // The offline notice owns the stopped-app story: while the local app is
  // unreachable the prompt stands down, so the two page notices never show at
  // once and --app-notice-height keeps one measuring owner. PageNotices reads
  // the app's health once and hands it to both notices.
  // The decision's own answer, until the next read confirms it from the server.
  const [settled, setSettled] = useState<LocalOwnerStatus | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [pending, setPending] = useState<Pending>(Pending.None);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);

  const status = settled ?? readStatus;
  const due = !offline && status !== null && status.prompt.state === LocalOwnerPromptState.Due;

  // Publish the card's height for the full-height pages under it, exactly as
  // LocalOfflineNotice does. The two notices never show at once: the offline
  // notice needs the app stopped, and the prompt stands down while it is.
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (!due) return;
    const element = ref.current;
    if (!element) return;
    const root = document.documentElement;
    const publish = () => root.style.setProperty('--app-notice-height', `${element.getBoundingClientRect().height}px`);
    publish();
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(publish);
    observer?.observe(element);
    window.addEventListener('resize', publish);
    return () => {
      observer?.disconnect();
      window.removeEventListener('resize', publish);
      root.style.removeProperty('--app-notice-height');
    };
  }, [due]);

  const decide = useCallback(async (decision: Exclude<Pending, typeof Pending.None>) => {
    setPending(decision);
    setError(null);
    try {
      const next = decision === Pending.Decline ? await declineLocalOwnerPrompt() : (await claimLocalArtifacts(false)).status;
      if (alive.current) {
        setSettled(next);
        setPending(Pending.None);
      }
      // Every other reader of the shared status (the settings row, when the
      // prompt is answered on the settings page) reads the recorded decision
      // too, instead of showing the due prompt's counts until a reload.
      read(true);
    } catch (failure) {
      if (alive.current) {
        setPending(Pending.None);
        setError(failure instanceof Error ? failure.message : String(failure));
      }
    }
  }, [read]);

  // The prompt is the server's decision, not this component's: only a due
  // prompt renders, and any settled state removes it on the next read. It
  // also stands down while the app is offline, the same condition that stops
  // it publishing its height, so it never stacks above the offline notice.
  if (!due || status === null) return null;

  return (
    <div role="status" data-testid={LOCAL_CLAIM_PROMPT_TESTID} className="local-claim-card" ref={ref}>
      <FeedbackPanel title="claim your local sessions and annotations?">
        {claimSummary(status.ownership)}
      </FeedbackPanel>
      <div className="local-claim-actions">
        <Button variant="primary" size="sm" onClick={() => { void decide(Pending.Claim); }} disabled={pending !== Pending.None} loading={pending === Pending.Claim}>
          {LOCAL_CLAIM_PRIMARY_LABEL}
        </Button>
        <Button variant="secondary" size="sm" onClick={() => { void decide(Pending.Decline); }} disabled={pending !== Pending.None} loading={pending === Pending.Decline}>
          {LOCAL_CLAIM_DECLINE_LABEL}
        </Button>
      </div>
      {error && <p role="alert" className="local-claim-error"><ServerText>{error}</ServerText></p>}
    </div>
  );
}

/** What claiming does here, in one short paragraph under the question. The card
 * budgets the working page under it, so each thing is said once. Claiming names
 * the signed-in account as the owner of what has none; it publishes nothing. */
function claimSummary({ sessions, annotations }: LocalOwnerStatus['ownership']): string {
  const parts: string[] = [];
  if (sessions.unclaimed > 0) parts.push(`${sessions.unclaimed} session${sessions.unclaimed === 1 ? '' : 's'}`);
  if (annotations.unclaimed > 0) parts.push(`${annotations.unclaimed} annotation${annotations.unclaimed === 1 ? '' : 's'}`);
  if (parts.length === 0) {
    const none = sessions.total + annotations.total === 0 ? 'no sessions are indexed here yet' : 'everything here already has an owner';
    return `${none}, so there is nothing to claim. either answer closes this question for good. nothing is published.`;
  }
  const one = sessions.unclaimed + annotations.unclaimed === 1;
  return `${parts.join(' and ')} here ${one ? 'has' : 'have'} no owner yet. claiming marks ${one ? 'it' : 'them'} as yours, for the account you’re signed in with. nothing is published.`;
}
