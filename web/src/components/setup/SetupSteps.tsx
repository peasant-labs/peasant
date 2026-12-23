'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import { StaleNotice } from '@/components/kickstart/StaleNotice';
import { fetchVillageAuth } from '@/lib/share/publishing';
import { Button, FeedbackPanel, Skeleton } from '@/lib/ft-ui';
import { fetchKickstartStatus } from '@/lib/kickstart/client';
import { kickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartCommitted, KickstartStop } from '@/lib/kickstart/model';
import { useKickstartSession } from '@/lib/kickstart/useKickstartSession';
import { useVillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { KickstartCloseReason, KickstartConnectAnswer, KickstartScope, KickstartStopKind } from '@/lib/kickstart/values';
import { footAnswerField, nextVisibleStop, previousVisibleStop, reviewStop, stopByKey, visibleStops } from '@/lib/kickstart/view';
import { FIRST_SESSIONS_STEP } from '@/lib/setup/steps';
import { HowStep } from './HowStep';
import { ImportPrivacyStep } from './ImportPrivacyStep';
import { ReviewSaveStep } from './ReviewSaveStep';
import { SetupShell, type SetupAction } from './SetupShell';
import { Welcome } from './Welcome';

const NONE: ReadonlySet<string> = new Set();

/** Who this computer is logged in as, read again each time the log in changes. */
function useUsername(connected: boolean): string | null {
  const [username, setUsername] = useState<string | null>(null);
  useEffect(() => {
    if (!connected) {
      setUsername(null);
      return undefined;
    }
    let current = true;
    fetchVillageAuth().then(
      (auth) => {
        if (current) setUsername(auth.authenticated && auth.username ? auth.username : null);
      },
      () => {
        // Unknown: the review says "online" and names nobody.
      },
    );
    return () => {
      current = false;
    };
  }, [connected]);
  return username;
}

/**
 * The welcome page and the three steps, over one live session. The server says
 * which steps there are, what each asks and what it accepts. The page keeps the
 * reader's place, and the answer of step 1 until the step is left: an answer of
 * "online" is sent only once this computer is logged in.
 */
export function SetupSteps({
  startAtReview,
  welcome,
  onSaved,
  onExit,
}: {
  /** Coming back from the first sessions, to the last step. */
  startAtReview: boolean;
  /** Show the welcome page first. */
  welcome: boolean;
  /** Called once with the saved setup, and whether it was this computer's first. */
  onSaved: (committed: KickstartCommitted, first: boolean) => void;
  onExit: () => void;
}) {
  const api = useKickstartSession(KickstartScope.Full);
  const { session, ending } = api;
  const copy = kickstartCopy(KickstartScope.Full);
  const signIn = useVillageSignIn();
  const [welcoming, setWelcoming] = useState(welcome);
  const [at, setAt] = useState<string | null>(null);
  const [picked, setPicked] = useState<KickstartConnectAnswer | null>(null);
  const [loggedIn, setLoggedIn] = useState(false);
  const connected = loggedIn || session?.village.connected === true;
  const username = useUsername(connected);

  // Whether setup was ever saved here, read before this visit can save it.
  const first = useRef<Promise<boolean> | null>(null);
  useEffect(() => {
    first.current ??= fetchKickstartStatus().then(
      (status) => !status.configured,
      // Unknown: keep whatever is saved rather than clear it.
      () => false,
    );
  }, []);

  const committed = ending?.committed ?? null;
  const told = useRef(false);
  useEffect(() => {
    if (committed === null || told.current) return;
    told.current = true;
    void (first.current ?? Promise.resolve(false)).then((wasFirst) => onSaved(committed, wasFirst));
  }, [committed, onSaved]);

  const go = useCallback((stop: KickstartStop | undefined) => {
    if (stop !== undefined) setAt(stop.key);
  }, []);

  if (welcoming) return <Welcome onStart={() => setWelcoming(false)} onExit={onExit} />;

  const expired = ending !== null && ending.reason === KickstartCloseReason.Expired;
  if (api.openError !== null || expired) {
    return (
      <SetupShell title={expired ? copy.expired.title : copy.openFailed} onExit={onExit}>
        <FeedbackPanel variant={expired ? 'empty' : 'error'} title={expired ? copy.expired.title : copy.openFailed}>
          <span>{expired ? copy.expired.body : api.openError?.message}</span>
          <Button variant="primary" size="sm" onClick={() => void api.reopen()}>
            {expired ? copy.expired.reopen : 'try again'}
          </Button>
        </FeedbackPanel>
      </SetupShell>
    );
  }
  const visible = session === null ? [] : visibleStops(session);
  const stop = session === null ? undefined : at !== null ? (visible.find((candidate) => candidate.key === at) ?? visible[0]) : startAtReview ? (reviewStop(session) ?? visible[0]) : visible[0];
  if (session === null || stop === undefined || committed !== null) {
    return (
      <SetupShell title="setup" onExit={onExit}>
        <Skeleton label={committed !== null ? 'saving' : copy.opening} lines={3} />
      </SetupShell>
    );
  }

  const index = visible.indexOf(stop);
  const next = nextVisibleStop(session, stop.key);
  const previous = previousVisibleStop(session, stop.key);
  const howField = visible.map(footAnswerField).find((field) => field !== undefined);
  const served = howField?.value === KickstartConnectAnswer.Accept.wire ? KickstartConnectAnswer.Accept : howField?.value === KickstartConnectAnswer.Skip.wire ? KickstartConnectAnswer.Skip : null;
  const how = picked ?? served ?? (connected ? KickstartConnectAnswer.Accept : KickstartConnectAnswer.Skip);
  const asksHow = footAnswerField(stop) !== undefined;

  const logIn = async () => {
    setPicked(KickstartConnectAnswer.Accept);
    if (await signIn.signIn()) setLoggedIn(true);
    else setPicked(KickstartConnectAnswer.Skip);
  };

  /** Leave a step. Step 1 sends its answer first, and stays when it was refused. */
  const advance = async () => {
    if (asksHow && howField !== undefined && howField.value !== how.wire && !(await api.answer(howField.key, how.wire))) return;
    go(next);
  };

  const primary: SetupAction =
    stop.kind === KickstartStopKind.Review
      ? { label: 'save', run: () => void api.commit(), busy: api.committing, disabled: api.pending > 0 }
      : { label: 'next', run: () => void advance(), disabled: asksHow && (signIn.waiting || (how === KickstartConnectAnswer.Accept && !connected)) };

  const before = new Set(visible.slice(0, index).map((candidate) => candidate.key));
  return (
    <SetupShell
      title={stop.title}
      rail={{
        steps: [...visible.map((candidate) => ({ id: candidate.key, label: candidate.title })), { id: FIRST_SESSIONS_STEP, label: 'first sessions (optional)' }],
        current: stop.key,
        completed: before,
        reachable: NONE,
        onJump: (key) => go(stopByKey(session, key)),
      }}
      onExit={onExit}
      onBack={previous !== undefined ? () => go(previous) : () => setWelcoming(true)}
      primary={primary}
    >
      <StaleNotice session={session} overwritten={api.overwritten} dismiss={api.dismissOverwritten} />
      {api.refusal.length > 0 && (
        <p className="ks-refusal" role="alert">
          {copy.refused(api.refusal.length)}
        </p>
      )}
      {[api.answerError, api.commitError].map(
        (problem) =>
          problem !== null && (
            <p key={problem.message} className="ks-refusal" role="alert">
              {problem.message}
            </p>
          ),
      )}
      {stop.kind === KickstartStopKind.Review ? (
        <ReviewSaveStep stop={stop} session={session} api={api} copy={copy} how={how} username={username} onEdit={go} />
      ) : asksHow && howField !== undefined ? (
        <HowStep field={howField} picked={how} onPick={setPicked} connected={connected} signIn={signIn} onLogIn={() => void logIn()} />
      ) : (
        <ImportPrivacyStep stop={stop} answer={(key, value) => void api.answer(key, value)} />
      )}
    </SetupShell>
  );
}
