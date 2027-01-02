import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { WizardClient } from '@/app/kickstart/WizardClient';
import { setupWasExited } from '@/lib/setup/exit';
import { noteAnswered } from '@/lib/kickstart/answered';
import { KickstartScope } from '@/lib/kickstart/values';
import { loadCases } from '@/test/fixtures/kickstart';
import { playCase, teardown } from '@/test/kickstartHarness';

const nav = vi.hoisted(() => {
  const go = vi.fn();
  return { search: '', go, router: { push: go, replace: go } };
});
vi.mock('next/navigation', () => ({
  usePathname: () => '/kickstart',
  useSearchParams: () => new URLSearchParams(nav.search),
  useRouter: () => nav.router,
}));

/**
 * Setup played on the mounted /kickstart route, with the HTTP and WebSocket
 * boundary scripted from fixtures: the steps before the save, and the optional
 * step after it.
 */

beforeEach(() => {
  nav.go.mockClear();
  window.sessionStorage.clear();
});
afterEach(teardown);

const STEPS_PATH = 'src/components/setup/testdata/setup_steps.yaml';
const SESSIONS_PATH = 'src/components/setup/testdata/first_sessions.yaml';
const FILES = {
  'the three steps': { path: STEPS_PATH, search: '' },
  'the first sessions': { path: SESSIONS_PATH, search: 'step=first-sessions' },
} as const;

for (const [title, file] of Object.entries(FILES)) {
  describe(title, () => {
    for (const entry of loadCases(file.path)) {
      it(entry.name, async () => {
        nav.search = typeof entry.search === 'string' ? entry.search : file.search;
        // What another tab, or this one before a reload, noted as answered in the session.
        if (Array.isArray(entry.answered)) noteAnswered(KickstartScope.Selection, 'ses-selection', new Map(entry.answered.map((key) => [String(key), 'false'])));
        await playCase(entry, <WizardClient />, ['search', 'exited', 'answered'], { redirect: nav.go });
        expect(setupWasExited(), 'the exit is remembered only when setup was left').toBe(entry.exited === true);
      });
    }
  });
}
