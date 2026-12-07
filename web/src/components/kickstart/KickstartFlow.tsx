'use client';

import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { Button, FeedbackPanel, Skeleton, StepWizardFrame } from '@/lib/ft-ui';
import { kickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartStop } from '@/lib/kickstart/model';
import { useKickstartSession } from '@/lib/kickstart/useKickstartSession';
import { useVillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { browserStops, KickstartStopKey } from '@/lib/kickstart/view';
import { KickstartCloseReason, KickstartScope, KickstartStopKind } from '@/lib/kickstart/values';
import { ConnectOffer } from './ConnectOffer';
import { FinishPanel } from './FinishPanel';
import { StaleNotice } from './StaleNotice';
import { StopRenderer } from './StopRenderer';
import { WelcomeStep } from './WelcomeStep';
import './kickstart.css';

const welcomeStep = { id: 'browser-welcome', label: 'welcome' };

/**
 * If the server hides the current stop, pick the next visible stop in the
 * browser's order.
 */
function placeOf(stops: readonly KickstartStop[], key: string | null): KickstartStop | undefined {
  const index = stops.findIndex((stop) => stop.key === key);
  return stops.slice(Math.max(0, index)).find((stop) => stop.visible) ?? stops.filter((stop) => stop.visible).at(-1);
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
 * One live setup session. The full wizard starts with a browser intro and
 * arranges the settings before selection.
 */
export function KickstartFlow({ scope, title, trail, ariaLabel }: KickstartFlowProps) {
  const api = useKickstartSession(scope);
  const copy = kickstartCopy(scope);
  const signIn = useVillageSignIn();
  const { session, ending } = api;
  const hasWelcome = scope === KickstartScope.Full;
  const [currentKey, setCurrentKey] = useState<string | null>(hasWelcome ? welcomeStep.id : null);
  const [visited, setVisited] = useState<ReadonlySet<string>>(() => new Set());
  const [offeringAfter, setOfferingAfter] = useState<string | null>(null);

  const committed = ending !== null && ending.committed !== null;
  const onWelcome = currentKey === welcomeStep.id && !committed;
  const stops = useMemo(() => session === null ? [] : browserStops(session), [session]);
  const visible = stops.filter((candidate) => candidate.visible);
  const requested = placeOf(stops, currentKey);
  // Discovery may reveal retention while the reader is waiting for the picker.
  // Its visibility is available in the completed session snapshot.
  const retention = hasWelcome && requested?.key === KickstartStopKey.Selection && !visited.has(KickstartStopKey.Retention)
    ? visible.find((candidate) => candidate.key === KickstartStopKey.Retention)
    : undefined;
  const ingest = committed ? visible.find((candidate) => candidate.kind === KickstartStopKind.Ingest) : undefined;
  const stop = ingest ?? retention ?? requested;

  useEffect(() => {
    if (onWelcome || stop === undefined) return;
    if (retention !== undefined && !committed) setCurrentKey(retention.key);
    setVisited((current) => (current.has(stop.key) ? current : new Set(current).add(stop.key)));
  }, [committed, onWelcome, retention, stop]);

  const go = useCallback((key: string) => {
    setOfferingAfter(null);
    setCurrentKey(key);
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

  const current = onWelcome ? welcomeStep.id : stop.key;
  const offerAvailable = !onWelcome && session.connect.offered && session.connect.afterStop === stop.key;
  const offerHere = offerAvailable && offeringAfter === stop.key && ending === null;
  const onReview = stop.kind === KickstartStopKind.Review;
  const visibleIndex = visible.indexOf(stop);
  const next = onWelcome ? stop : visible[visibleIndex + 1];
  const previous = onWelcome ? undefined : visible[visibleIndex - 1];
  const following = stops[stops.indexOf(stop) + 1];
  const expired = ending !== null && ending.reason === KickstartCloseReason.Expired;
  const onPicker = hasWelcome && !onWelcome && stop.key === KickstartStopKey.Selection;
  const waitingForDiscovery = onPicker && !api.discoveryReady;
  const pickerBlocked = onPicker && (waitingForDiscovery || api.tree === null || api.pending > 0);
  const connecting = signIn.waiting || (offerHere && api.pending > 0);

  const steps = visible.map((candidate) => ({ id: candidate.key, label: candidate.title }));
  if (hasWelcome) steps.unshift(welcomeStep);
  const index = steps.findIndex((step) => step.id === current);
  const completed = new Set(steps.slice(0, Math.max(index, 0)).map((step) => step.id));
  if (committed) completed.add(stop.key);
  const reachable = new Set(connecting ? [] :
    visible
      .filter((candidate, index) =>
        (visited.has(candidate.key) || completed.has(candidate.key)) &&
        candidate.kind !== KickstartStopKind.Ingest &&
        (!pickerBlocked || index <= visibleIndex),
      )
      .map((candidate) => candidate.key),
  );
  if (hasWelcome && ending === null && !connecting) reachable.add(welcomeStep.id);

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
    body = (
      <ConnectOffer
        connect={session.connect}
        signIn={signIn}
        answering={api.pending > 0}
        answer={async (answer) => {
          if (await api.answerConnect(answer) && following !== undefined) go(following.key);
        }}
      />
    );
  } else {
    body = (
      <StopRenderer
        stop={stop}
        session={session}
        api={api}
        copy={copy}
        signIn={signIn}
        waitingForDiscovery={waitingForDiscovery}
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
        ? {
            label: 'continue',
            disabled: pickerBlocked || signIn.waiting || (hasWelcome && api.pending > 0),
            onClick: () => offerAvailable ? setOfferingAfter(stop.key) : go(next.key),
          }
        : null;

  const back = !settled || onWelcome || connecting
    ? null
    : offerHere
      ? () => setOfferingAfter(null)
      : previous !== undefined
        ? () => go(previous.key)
        : hasWelcome
          ? () => go(welcomeStep.id)
          : null;
  return frame(
    <StepWizardFrame
      aria-label={ariaLabel}
      className="wizard-host"
      steps={steps}
      current={current}
      completed={completed}
      reachable={reachable}
      onJump={go}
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
