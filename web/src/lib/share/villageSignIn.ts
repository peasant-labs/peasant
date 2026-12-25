import { SyncLoginFailure } from '@peasant-labs/schema';
import { fetchVillageAuth } from './publishing';

/**
 * Waiting for the browser sign-in to land. `POST /api/v1/sync/login` opens the
 * sign-in and answers at once; whether it finished is only known by asking
 * `GET /api/v1/sync/auth`, because the sign-in is not on the live topic. The
 * publish popup and the setup flow both wait this way, so the loop lives here
 * once.
 */

/** How often the sign-in is checked. */
export const SIGN_IN_POLL_MS = 2000;

const SIGN_IN_MINUTES = 5;
/** How long a sign-in is given: never less than the server waits (`defaults.LoginTimeout`). */
export const SIGN_IN_TIMEOUT_MS = SIGN_IN_MINUTES * 60_000;

/** How a wait ended. With neither, it was stopped here. */
export interface SignInWatch {
  readonly signedIn: boolean;
  readonly failure: SyncLoginFailure | null;
}

const STOPPED: SignInWatch = Object.freeze({ signedIn: false, failure: null });

/** Why a sign-in that started did not finish, for the person who waits for it. */
export const SIGN_IN_FAILURE_WORDS: Readonly<Record<SyncLoginFailure, string>> = Object.freeze({
  [SyncLoginFailure.NoAnswer]: `no answer from your browser after ${SIGN_IN_MINUTES} minutes.`,
  [SyncLoginFailure.RefusedOnProvider]: 'it was refused on github.',
  [SyncLoginFailure.OnlineFailed]: 'peasant online had a problem with it. try again in a few minutes.',
  [SyncLoginFailure.OnlineUnreachable]: 'this computer could not reach peasant online. check your connection.',
  [SyncLoginFailure.NotSaved]: 'it could not be saved on this computer.',
});

export interface SignInWatchOptions {
  /** Aborting ends the wait and no more checks are made. */
  signal: AbortSignal;
  /** The gap between checks. */
  pollMs?: number;
  /** Give up after this long. Without it the wait ends only when the person is signed in or it is stopped. */
  timeoutMs?: number;
  /** Check once before the first wait, instead of only after it. */
  checkNow?: boolean;
}

/** Resolves after `ms`, or at once when `signal` aborts. */
function pause(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise<void>((resolve) => {
    if (signal.aborted) {
      resolve();
      return;
    }
    const done = () => {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      resolve();
    };
    const timer = setTimeout(done, ms);
    signal.addEventListener('abort', done, { once: true });
  });
}

/**
 * Ask whether this computer is signed in, every `pollMs`, until it is, the wait
 * is stopped, the server says why it failed, or `timeoutMs` has passed. A check
 * that fails is not a failed sign-in (the browser flow still runs), so it is
 * asked again.
 */
export async function watchVillageSignIn({ signal, pollMs = SIGN_IN_POLL_MS, timeoutMs, checkNow = false }: SignInWatchOptions): Promise<SignInWatch> {
  const deadline = timeoutMs === undefined ? Number.POSITIVE_INFINITY : Date.now() + timeoutMs;
  let wait = !checkNow;
  for (;;) {
    if (wait) await pause(pollMs, signal);
    if (signal.aborted) return STOPPED;
    wait = true;
    try {
      const auth = await fetchVillageAuth();
      if (signal.aborted) return STOPPED;
      if (auth.authenticated) return { signedIn: true, failure: null };
      if (auth.loginFailure) return { signedIn: false, failure: auth.loginFailure };
    } catch {
      // A missed check is not a failed sign-in: the browser flow still runs.
    }
    if (Date.now() >= deadline) return { signedIn: false, failure: SyncLoginFailure.NoAnswer };
  }
}
