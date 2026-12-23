import { useCallback, useEffect, useState } from 'react';
import type { LocalVillageCollective } from '@peasant-labs/schema';
import { fetchVillageCollectives, isPublishingError, PublishingErrorCode } from '@/lib/share/publishing';

export type WizardCollectives =
  | { status: 'loading' }
  | { status: 'ready'; collectives: LocalVillageCollective[] }
  | { status: 'signed-out' }
  | { status: 'error'; message: string };

/**
 * The collectives the signed-in account can share with, read for the wizard's
 * last step. The list belongs to the account; the read names one session only
 * because the Local API orders it by that session's repository.
 */
export function useWizardCollectives(sessionId: string | undefined, enabled: boolean) {
  const [read, setRead] = useState<WizardCollectives>({ status: 'loading' });
  const [nonce, setNonce] = useState(0);
  const retry = useCallback(() => { setRead({ status: 'loading' }); setNonce((value) => value + 1); }, []);

  useEffect(() => {
    if (!enabled || !sessionId) return;
    let live = true;
    fetchVillageCollectives(sessionId)
      .then((collectives) => { if (live) setRead({ status: 'ready', collectives }); })
      .catch((error: unknown) => {
        if (!live) return;
        setRead(isPublishingError(error, PublishingErrorCode.VillageSignedOut)
          ? { status: 'signed-out' }
          : { status: 'error', message: error instanceof Error ? error.message : String(error) });
      });
    return () => { live = false; };
  }, [enabled, nonce, sessionId]);

  return { read, retry };
}
