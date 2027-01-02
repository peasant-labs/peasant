'use client';

import { useCallback, useState } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { Button, Dialog } from '@/lib/ft-ui';
import { KICKSTART_ORIGIN_PARAM, KICKSTART_ROUTE, KickstartOrigin, parseKickstartOrigin } from '@/lib/kickstart/entry';
import type { KickstartCommitted } from '@/lib/kickstart/model';
import { rememberSetupExit } from '@/lib/setup/exit';
import { rememberSetupSaved } from '@/lib/setup/firstPaint';
import { FIRST_SESSIONS_HREF, opensFirstSessions, SETUP_STEP_PARAM } from '@/lib/setup/steps';
import { FirstSessions } from './FirstSessions';
import { SetupSteps } from './SetupSteps';

/**
 * Setup in the browser: the welcome page and three steps, saved at the third,
 * then the choice of first sessions, which is optional. The two halves are two
 * sessions on the server, so the save comes before anything is chosen and
 * leaving after it loses nothing.
 */
export function SetupFlow() {
  const params = useSearchParams();
  const router = useRouter();
  const fromSettings = parseKickstartOrigin(params?.get(KICKSTART_ORIGIN_PARAM)) === KickstartOrigin.Settings;
  const [saved, setSaved] = useState(() => opensFirstSessions(params?.get(SETUP_STEP_PARAM)));
  const [notes, setNotes] = useState<readonly string[]>([]);
  const [returned, setReturned] = useState(false);
  const [leaving, setLeaving] = useState(false);

  const onSaved = useCallback(
    (committed: KickstartCommitted) => {
      rememberSetupSaved();
      setNotes(committed.diagnostics);
      setSaved(true);
      // The address follows, so a reload opens the sessions and not the steps.
      router.replace(FIRST_SESSIONS_HREF);
    },
    [router],
  );

  if (saved) {
    return (
      <FirstSessions
        notes={notes}
        onBack={() => {
          setReturned(true);
          setSaved(false);
          router.replace(KICKSTART_ROUTE);
        }}
        onExit={() => router.push('/')}
        onFinish={() => router.push('/')}
      />
    );
  }

  const leave = () => {
    rememberSetupExit();
    router.push(fromSettings ? '/settings' : '/');
  };
  return (
    <>
      <SetupSteps startAtReview={returned} welcome={!fromSettings && !returned} onSaved={onSaved} onExit={() => setLeaving(true)} />
      <Dialog
        open={leaving}
        onClose={() => setLeaving(false)}
        title="exit setup?"
        footer={
          <>
            <Button variant="secondary" onClick={leave}>
              exit setup
            </Button>
            <Button variant="primary" onClick={() => setLeaving(false)}>
              stay here
            </Button>
          </>
        }
      >
        <p className="setup-sub">your answers are not saved yet. you can set up peasant later from settings.</p>
      </Dialog>
    </>
  );
}
