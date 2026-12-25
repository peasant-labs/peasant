import { vi } from 'vitest';
import { fetchVillageAuth } from '@/lib/api/settings';
import * as authFocus from '@/lib/api/villageAuthFocus';

/**
 * Give the pages mounted from here on a login reader of their own, on the real
 * route and the real rules. The app has one for its lifetime and it waits two
 * seconds between reads, so a second test would open on that wait.
 */
export function freshVillageAuthReader(): void {
  const reader = authFocus.createVillageAuthFocusReader({
    read: fetchVillageAuth,
    now: () => Date.now(),
    setTimer: (run, ms) => window.setTimeout(run, ms),
    clearTimer: (timer) => window.clearTimeout(timer as number),
    target: window,
  });
  vi.spyOn(authFocus, 'villageAuthFocusReader').mockReturnValue(reader);
}
