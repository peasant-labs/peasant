/**
 * Leaving setup without saving it. An install with no saved setup is sent to
 * setup from every page, so "exit setup" would bring the person straight back.
 * Leaving is remembered for this browser tab only: a new tab asks again, and
 * saving setup makes the note meaningless.
 */
const KEY = 'peasant.setup-exited';

export function rememberSetupExit(): void {
  try {
    window.sessionStorage.setItem(KEY, '1');
  } catch {
    // Storage is off: the next page sends the person back to setup, as before.
  }
}

export function setupWasExited(): boolean {
  try {
    return window.sessionStorage.getItem(KEY) !== null;
  } catch {
    return false;
  }
}
