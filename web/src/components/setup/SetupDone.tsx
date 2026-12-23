'use client';

import Link from 'next/link';
import { ExternalLink } from 'lucide-react';
import { Button } from '@/lib/ft-ui';
import { SELECTION_ROUTE } from '@/lib/kickstart/entry';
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
 * anything by itself. `chosen` is how many sessions this computer's saved choice
 * holds, which is not none for a person who runs setup again and skips.
 */
export function SetupDone({ rail, imported, chosen, onExit, onFinish }: { rail: SetupRail; imported: number; chosen: number; onExit: () => void; onFinish: () => void }) {
  const collectives: Next = { title: 'find collectives', detail: 'when you want to share with others.', action: 'browse collectives', href: onlineCollectivesHref(), external: true };
  // With nothing chosen there is nothing to publish or open yet, so the first way on is to choose.
  const next = imported > 0 || chosen > 0 ? [PUBLISH, HOME, collectives] : [CHOOSE, collectives];
  return (
    <SetupShell title={SETUP_COPY.finished} rail={rail} onExit={onExit} primary={{ label: 'finish', run: onFinish }}>
      <div className="setup-done-head">
        <div>
          <h2 className="setup-h-hero">{SETUP_COPY.finished}</h2>
          <p className="setup-lede">{imported > 0 ? `${formatCount(imported)} ${imported === 1 ? 'session' : 'sessions'} imported.` : chosen > 0 ? SETUP_COPY.nothingNew : SETUP_COPY.nothingImported}</p>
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
