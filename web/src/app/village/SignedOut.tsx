'use client';

import { CircleAlert } from 'lucide-react';
import { GitHubIcon } from '@/components/GitHubIcon';
import { ServerText } from '@/components/ServerText';
import { Button } from '@/lib/ft-ui';
import { useVillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { SETUP_COPY } from '@/lib/setup/copy';

/** The online page of a computer that is logged out: what logging in is for, and the log in. */
export function SignedOut({ onSignedIn }: { onSignedIn: () => void }) {
  const { waiting, slow, failure, signIn, cancel } = useVillageSignIn();
  const logIn = async () => {
    if (await signIn()) onSignedIn();
  };
  return (
    <div className="village-signed-out">
      <p>log in to share your sessions with others and see your collectives.</p>
      {failure !== null && !waiting && (
        <p className="village-log-in-failed" role="alert">
          <CircleAlert aria-hidden="true" />
          <span>{SETUP_COPY.logInUnfinished} <ServerText>{failure}</ServerText></span>
        </p>
      )}
      {waiting && <p role="status">finish logging in on the page that opened in your browser.{slow && ` ${SETUP_COPY.logInSlow}`}</p>}
      <div className="village-log-in">
        <Button variant="primary" icon={failure === null ? GitHubIcon : undefined} loading={waiting} disabled={waiting} onClick={() => void logIn()}>
          {failure === null ? 'log in with github' : 'try again'}
        </Button>
        {waiting && <Button variant="secondary" onClick={cancel}>stop waiting</Button>}
      </div>
    </div>
  );
}
