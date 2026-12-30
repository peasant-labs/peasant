'use client';

import { CircleAlert } from 'lucide-react';
import { Button } from '@/lib/ft-ui';
import type { KickstartField } from '@/lib/kickstart/model';
import type { VillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { KickstartConnectAnswer } from '@/lib/kickstart/values';
import { SETUP_COPY } from '@/lib/setup/copy';
import { GitHubIcon } from '@/components/GitHubIcon';
import { ServerText } from '@/components/ServerText';

/**
 * Step 1. The two answers are the server's: local and online, in its words.
 * Choosing online asks for a log in on its own row, and the step cannot be left
 * for online until this computer is logged in. A log in that does not finish
 * puts the choice back on local and says why where it was asked.
 */
export function HowStep({
  field,
  picked,
  onPick,
  connected,
  signIn,
  onLogIn,
}: {
  field: KickstartField;
  picked: KickstartConnectAnswer;
  onPick: (answer: KickstartConnectAnswer) => void;
  /** This computer is logged in to peasant online. */
  connected: boolean;
  signIn: VillageSignIn;
  onLogIn: () => void;
}) {
  return (
    <div className="setup-opts" role="radiogroup" aria-label={field.label}>
      {field.options.map((option) => {
        const online = option.value === KickstartConnectAnswer.Accept.wire;
        const answer = online ? KickstartConnectAnswer.Accept : KickstartConnectAnswer.Skip;
        const selected = picked === answer;
        const named = `setup-how-${option.value}-name`;
        const describedBy = `setup-how-${option.value}`;
        const failed = online && signIn.failure !== null && !signIn.waiting;
        return (
          <div key={option.value} className="setup-opt" data-selected={selected || undefined}>
            <label className="setup-opt-label">
              <input
                type="radio"
                className="is-radio-dot"
                name={field.key}
                value={option.value}
                checked={selected}
                disabled={signIn.waiting}
                aria-labelledby={named}
                aria-describedby={describedBy}
                onChange={() => onPick(answer)}
              />
              <span className="setup-opt-text">
                <span className="setup-name" id={named}>
                  {option.label}
                </span>
                <span className="setup-sub" id={describedBy}>
                  {failed ? (
                    <span className="setup-failed" role="alert">
                      <CircleAlert aria-hidden="true" /> <span>{SETUP_COPY.logInUnfinished} <ServerText>{signIn.failure}</ServerText></span>
                    </span>
                  ) : online && signIn.waiting ? (
                    <span role="status">finish logging in on the page that opened in your browser.{signIn.slow && ` ${SETUP_COPY.logInSlow}`}</span>
                  ) : !online && selected && connected ? (
                    SETUP_COPY.stillLoggedIn
                  ) : (
                    option.description
                  )}
                </span>
              </span>
            </label>
            {online && !connected && (selected || failed || signIn.waiting) && (
              <div className="setup-opt-act">
                {signIn.waiting && (
                  <Button variant="ghost" className="setup-btn" onClick={signIn.cancel}>
                    stop waiting
                  </Button>
                )}
                <Button variant={failed ? 'secondary' : 'primary'} className="setup-btn" icon={failed ? undefined : GitHubIcon} loading={signIn.waiting} disabled={signIn.waiting} onClick={onLogIn}>
                  {failed ? 'try again' : 'log in with github'}
                </Button>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
