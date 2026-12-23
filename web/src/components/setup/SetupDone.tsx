'use client';

import Link from 'next/link';
import { ExternalLink } from 'lucide-react';
import { Button } from '@/lib/ft-ui';
import { SELECTION_ROUTE } from '@/lib/kickstart/entry';
import type { KickstartIngest } from '@/lib/kickstart/model';
import { KickstartIngestState } from '@/lib/kickstart/values';
import { SETUP_COPY } from '@/lib/setup/copy';
import { formatCount } from '@/lib/setup/format';
import { onlineCollectivesHref } from '@/lib/village/links';
import { SetupPicture } from './SetupPicture';
import { SetupShell, type SetupRail } from './SetupShell';

interface Next {
  readonly title: string;
  readonly detail: string;
  readonly action: string;
  readonly href: string;
  readonly external?: true;
}

const PUBLISH: Next = { title: 'publish a session', detail: 'only you can read it until you add a collective.', action: 'choose a session', href: '/share' };
const CHOOSE: Next = { title: 'choose your sessions', detail: 'pick the ones to import, whenever you want.', action: 'choose sessions', href: SELECTION_ROUTE };
const HOME: Next = { title: 'open your sessions', detail: 'everything you imported, on home.', action: 'open home', href: '/' };

/**
 * The end of setup: what came in, and where to go next. None of it publishes
 * anything by itself. `ingest` is null when no import was started. `chosen` is
 * how many sessions this computer's saved choice holds, which is not none for a
 * person who runs setup again and skips.
 */
export function SetupDone({ rail, ingest, chosen, onExit, onFinish }: { rail: SetupRail; ingest: KickstartIngest | null; chosen: number; onExit: () => void; onFinish: () => void }) {
  const collectives: Next = { title: 'find collectives', detail: 'when you want to share with others.', action: 'browse collectives', href: onlineCollectivesHref(), external: true };
  const imported = ingest === null ? 0 : ingest.new + ingest.updated;
  const unfinished = ingest?.state === KickstartIngestState.Failed;
  let lede: string = chosen > 0 ? SETUP_COPY.nothingNew : SETUP_COPY.nothingImported;
  // With an earlier choice, what its import brought in is not known here, so nothing is said about it.
  if (ingest === null && chosen > 0) lede = SETUP_COPY.importSkipped;
  else if (imported > 0) lede = `${formatCount(imported)} ${imported === 1 ? 'session' : 'sessions'} imported.`;
  else if (unfinished) lede = SETUP_COPY.importUnfinished;
  else if (ingest?.state === KickstartIngestState.Busy) lede = `${ingest.state.label}.`;
  // With nothing chosen there is nothing to publish or open yet, so the first way on is to choose.
  // An unfinished import is chosen again to bring in its rest, and what came in is on home.
  let next = [CHOOSE, collectives];
  if (unfinished) next = [CHOOSE, HOME, collectives];
  else if (imported > 0 || chosen > 0) next = [PUBLISH, HOME, collectives];
  return (
    <SetupShell title={SETUP_COPY.finished} rail={rail} onExit={onExit} primary={{ label: 'finish', run: onFinish }}>
      <div className="setup-done-head">
        <div>
          <h2 className="setup-h-hero">{SETUP_COPY.finished}</h2>
          <p className="setup-lede">{lede}</p>
        </div>
        <SetupPicture picture="done" />
      </div>
      <ol className="setup-next">
        {next.map((step, index) => (
          <li key={step.title} className="setup-next-row">
            <span className="setup-next-n" aria-hidden="true">
              {index + 1}
            </span>
            <div>
              <p className="setup-name">{step.title}</p>
              <p className="setup-sub">{step.detail}</p>
            </div>
            {step.external ? (
              <Button as="a" variant="secondary" className="setup-btn" href={step.href} target="_blank" rel="noreferrer">
                {step.action} <ExternalLink aria-hidden="true" />
              </Button>
            ) : (
              <Link className="btn btn-secondary setup-btn" href={step.href}>
                {step.action}
              </Link>
            )}
          </li>
        ))}
      </ol>
    </SetupShell>
  );
}
