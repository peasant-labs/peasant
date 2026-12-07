'use client';

import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { Button, FeedbackPanel, Skeleton, StepWizardFrame } from '@/lib/ft-ui';
import { kickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartSession, KickstartStop } from '@/lib/kickstart/model';
import { useKickstartSession } from '@/lib/kickstart/useKickstartSession';
import { useVillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import {
  connectOfferStopKey,
  firstVisibleStop,
  nextVisibleStop,
  previousVisibleStop,
  stopByKey,
  visibleStopAfter,
  visibleStops,
} from '@/lib/kickstart/view';
import { KickstartCloseReason, KickstartScope, KickstartStopKind } from '@/lib/kickstart/values';
import { ConnectOffer } from './ConnectOffer';
import { FinishPanel } from './FinishPanel';
import { StaleNotice } from './StaleNotice';
import { StopRenderer } from './StopRenderer';
import { WelcomeStep } from './WelcomeStep';
import './kickstart.css';

const welcomeStep = { id: 'browser-welcome', label: 'welcome' };

/**
 * The stop the page is on. The server lists the stops and says which are
 * visible; this keeps only the reader's place among them. A stop the server
 * hides while the reader is on it moves the reader to the next visible stop.
 */
function placeOf(session: KickstartSession, key: string | null): KickstartStop | undefined {
  const visible = visibleStops(session);
  if (key === null) return visible[0];
  const same = visible.find((stop) => stop.key === key);
  if (same !== undefined) return same;
  if (stopByKey(session, key) !== undefined) return visibleStopAfter(session, key) ?? visible[visible.length - 1];
  return firstVisibleStop(session);
}

export interface KickstartFlowProps {
  scope: KickstartScope;
  /** The page's one heading. */
  title: string;
  /** The trail above it, after `home`. */
  trail: readonly { label: string; href?: string }[];
  /** The wizard's accessible name. */
  ariaLabel: string;
}

/**
 * One live setup session, drawn stop by stop. The wizard (`scope: full`) and
 * the standalone selection page (`scope: selection`) render the stops the
 * server serves for their scope. The full wizard starts with a browser intro.
 */
export function KickstartFlow({ scope, title, trail, ariaLabel }: KickstartFlowProps) {
  const api = useKickstartSession(scope);
  const copy = kickstartCopy(scope);
  const signIn = useVillageSignIn();
  const { session, ending } = api;
  const hasWelcome = scope === KickstartScope.Full;
  const [currentKey, setCurrentKey] = useState<string | null>(hasWelcome ? welcomeStep.id : null);
  const [visited, setVisited] = useState<ReadonlySet<string>>(() => new Set());

  const committed = ending !== null && ending.committed !== null;
  const onWelcome = currentKey === welcomeStep.id && !committed;
  const stop = useMemo(() => {
    if (session === null) return undefined;
    if (committed) {
      return session.stops.find((candidate) => candidate.kind === KickstartStopKind.Ingest && candidate.visible) ?? placeOf(session, currentKey);
    }
    return placeOf(session, currentKey);
  }, [committed, currentKey, session]);

  useEffect(() => {
    if (onWelcome || stop === undefined) return;
    setVisited((current) => (current.has(stop.key) ? current : new Set(current).add(stop.key)));
  }, [onWelcome, stop]);

  const go = useCallback((target: KickstartStop | undefined) => {
    if (target !== undefined) setCurrentKey(target.key);
  }, []);

  const frame = (body: ReactNode) => (
    <div className="asb-page wizard-page animate-fade-up">
      <Breadcrumbs items={[{ label: 'home', href: '/' }, ...trail]} />
      <h1 className="iu-page-title page-title">{title}</h1>
      {body}
    </div>
  );

  if (api.openError !== null) {
    return frame(
      <FeedbackPanel variant="error" title={copy.openFailed}>
        <span>{api.openError.message}</span>
        <Button variant="secondary" size="sm" onClick={() => void api.reopen()}>
          try again
        </Button>
      </FeedbackPanel>,
    );
  }
  if (session === null || stop === undefined) {
    return frame(<Skeleton label={copy.opening} lines={3} />);
  }

  const visible = visibleStops(session);
  const current = onWelcome ? welcomeStep.id : stop.key;
  const offerKey = connectOfferStopKey(session);
  const offerHere = !onWelcome && offerKey === stop.key && ending === null;
  const onReview = stop.kind === KickstartStopKind.Review;
  const next = onWelcome ? stop : nextVisibleStop(session, stop.key);
  const previous = onWelcome ? undefined : previousVisibleStop(session, stop.key);
  const expired = ending !== null && ending.reason === KickstartCloseReason.Expired;

  const steps = visible.map((candidate) => ({ id: candidate.key, label: candidate.title }));
  if (hasWelcome) steps.unshift(welcomeStep);
  const index = steps.findIndex((step) => step.id === current);
  const completed = new Set(steps.slice(0, Math.max(index, 0)).map((step) => step.id));
  if (committed) completed.add(stop.key);
  const reachable = new Set(
    visible
      .filter((candidate) => (visited.has(candidate.key) || completed.has(candidate.key)) && candidate.kind !== KickstartStopKind.Ingest)
      .map((candidate) => candidate.key),
  );
  if (hasWelcome && ending === null) reachable.add(welcomeStep.id);

  const notices = (
    <>
      {(api.overwritten.length > 0 || api.answerError !== null || api.commitError !== null || api.refusal.length > 0) && (
        <div className="ks-notices">
          <StaleNotice session={session} overwritten={api.overwritten} dismiss={api.dismissOverwritten} />
          {api.refusal.length > 0 && (
            <div className="ks-notice" role="alert">
              {copy.refused(api.refusal.length)}
            </div>
          )}
          {api.answerError !== null && (
            <div className="ks-notice" role="alert">
              {api.answerError.message}
            </div>
          )}
          {api.commitError !== null && (
            <div className="ks-notice" role="alert">
              {api.commitError.message}
            </div>
          )}
        </div>
      )}
    </>
  );

  let body: ReactNode;
  if (expired) {
    body = (
      <FeedbackPanel variant="empty" title={copy.expired.title}>
        <span>{copy.expired.body}</span>
        <Button variant="primary" size="sm" onClick={() => void api.reopen()}>
          {copy.expired.reopen}
        </Button>
      </FeedbackPanel>
    );
  } else if (committed && ending !== null && ending.committed !== null) {
    body = (
      <FinishPanel
        copy={copy}
        committed={ending.committed}
        ingest={api.ingest ?? ending.committed.ingest}
        importNow={() => void api.importNow()}
        error={api.importError}
      />
    );
  } else if (onWelcome) {
    body = <WelcomeStep />;
  } else if (offerHere) {
    body = <ConnectOffer connect={session.connect} signIn={signIn} answer={api.answerConnect} />;
  } else {
    body = (
      <StopRenderer
        stop={stop}
        session={session}
        api={api}
        copy={copy}
        signIn={signIn}
        answeredConnection={() => setCurrentKey((key) => key === stop.key ? next?.key ?? key : key)}
      />
    );
  }

  const settled = ending === null;
  const primary = !settled || offerHere
    ? null
    : !onWelcome && onReview
      ? { label: 'save and import', onClick: () => void api.commit(), loading: api.committing, disabled: api.committing }
      : next !== undefined
        ? { label: 'continue', onClick: () => go(next) }
        : null;

  const back = !settled || onWelcome
    ? null
    : previous !== undefined
      ? () => go(previous)
      : hasWelcome
        ? () => setCurrentKey(welcomeStep.id)
        : null;
  return frame(
    <StepWizardFrame
      aria-label={ariaLabel}
      className="wizard-host"
      steps={steps}
      current={current}
      completed={completed}
      reachable={reachable}
      onJump={(key) => {
        if (key === welcomeStep.id) setCurrentKey(key);
        else go(stopByKey(session, key));
      }}
      footStart={
        <Button variant="ghost" onClick={back ?? undefined} disabled={back === null}>
          back
        </Button>
      }
      footEnd={
        primary !== null && (
          <Button variant="primary" onClick={primary.onClick} disabled={primary.disabled} loading={primary.loading}>
            {primary.label}
          </Button>
        )
      }
    >
      {notices}
      {body}
    </StepWizardFrame>,
  );
}
