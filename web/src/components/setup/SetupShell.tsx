'use client';

import { useEffect, useRef, type ReactNode } from 'react';
import { ArrowLeft, X } from 'lucide-react';
import { Button, StepIndicator, WHEAT_LOGO, type WizardStep } from '@/lib/ft-ui';
import { useEnterAction } from '@/lib/setup/useSetupKeys';
import '@/components/kickstart/kickstart.css';
import './setup.css';

/** The one primary action of a page. Enter runs it, and its button says so. */
export interface SetupAction {
  readonly label: string;
  readonly run: () => void;
  readonly disabled?: boolean;
  readonly busy?: boolean;
}

export interface SetupRail {
  readonly steps: readonly WizardStep[];
  /** The step the page is on, or null once setup is over and no step is. */
  readonly current: string | null;
  readonly completed: ReadonlySet<string>;
  readonly reachable: ReadonlySet<string>;
  readonly onJump: (id: string) => void;
}

export interface SetupShellProps {
  /** The page's name for a screen reader. Focus lands here when the page changes. */
  readonly title: string;
  readonly rail?: SetupRail;
  readonly onExit: () => void;
  readonly onBack?: () => void;
  readonly primary?: SetupAction;
  /** One line above the foot's buttons, on screen however long the page is. */
  readonly footLine?: string;
  /** A question beside that line, on screen with it. */
  readonly footField?: ReactNode;
  /** What sits in the foot before the primary action, or in place of `back`. */
  readonly footNote?: ReactNode;
  readonly footStart?: ReactNode;
  readonly footEnd?: ReactNode;
  readonly children: ReactNode;
}

/** Whether a page of setup was drawn since the app loaded: from then on, a new page is announced. */
let shownBefore = false;

/** The primary action as a button, with its key. */
export function PrimaryAction({ action }: { action: SetupAction }) {
  return (
    <Button variant="primary" className="setup-btn" onClick={action.run} disabled={action.disabled || action.busy} loading={action.busy}>
      {action.label} <kbd className="kbd" aria-hidden="true">enter</kbd>
    </Button>
  );
}

/**
 * Every page of setup: the mark and the way out, the rail, one column of body,
 * and the foot. There is no sidebar, because nothing it links to can be used
 * before setup is saved.
 *
 * The body is one height from page to page, and the foot stays where it is, so
 * the primary action never moves under the pointer.
 */
export function SetupShell({ title, rail, onExit, onBack, primary, footLine, footField, footNote, footStart, footEnd, children }: SetupShellProps) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    // The first page of a visit leaves focus where the browser put it.
    if (shownBefore) heading.current?.focus();
    shownBefore = true;
  }, [title]);
  useEnterAction(primary === undefined || primary.disabled || primary.busy ? null : primary.run);

  const hasFoot = rail !== undefined;
  return (
    <div className="setup" data-setup-page={title}>
      <header className="setup-head">
        <svg className="setup-mark" role="img" aria-label="peasant" viewBox={WHEAT_LOGO.viewBox} fill="none" stroke="currentColor" strokeWidth={WHEAT_LOGO.strokeWidth} strokeLinecap={WHEAT_LOGO.strokeLinecap}>
          {WHEAT_LOGO.paths.map((path) => (
            <path key={path} d={path} />
          ))}
        </svg>
        <button type="button" className="setup-exit" onClick={onExit}>
          exit setup <X aria-hidden="true" />
        </button>
      </header>
      {rail !== undefined && (
        <div className="setup-rail">
          <StepIndicator
            steps={rail.steps}
            current={rail.current ?? ''}
            completed={rail.completed}
            reachable={rail.reachable}
            onJump={rail.onJump}
            aria-label="setup steps"
          />
        </div>
      )}
      <div className="setup-body">
        <h1 className="sr-only" tabIndex={-1} ref={heading}>
          {title}
        </h1>
        {children}
      </div>
      {hasFoot && (
        <footer className="setup-foot">
          <div className="setup-foot-in">
            {footLine !== undefined && <p className="setup-sub setup-foot-line">{footLine}</p>}
            {footField !== undefined && <div className="setup-foot-field">{footField}</div>}
            <div className="setup-foot-start">
              {onBack !== undefined && (
                <Button variant="secondary" className="setup-btn" icon={ArrowLeft} onClick={onBack}>
                  back
                </Button>
              )}
              {footStart}
            </div>
            <div className="setup-foot-end">
              {footNote}
              {footEnd}
              {primary !== undefined && <PrimaryAction action={primary} />}
            </div>
          </div>
        </footer>
      )}
    </div>
  );
}
