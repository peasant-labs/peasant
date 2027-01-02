import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { act, cleanup, render } from '@testing-library/react';
import { renderToString } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { KICKSTART_PATH } from '@/lib/kickstart/client';
import { rememberSetupExit } from '@/lib/setup/exit';
import { FIRST_PAINT_SCRIPT, PAGES_OPEN_ATTRIBUTE, rememberSetupSaved } from '@/lib/setup/firstPaint';
import { loadCases } from '@/test/fixtures/kickstart';
import { LayoutShell } from './LayoutShell';

const nav = vi.hoisted(() => {
  const replace = vi.fn();
  return { pathname: '/', replace, router: { push: vi.fn(), replace } };
});
vi.mock('next/navigation', () => ({
  usePathname: () => nav.pathname,
  useSearchParams: () => new URLSearchParams(),
  useRouter: () => nav.router,
}));
vi.mock('@/hooks/useTheme', () => ({ useTheme: () => ({ theme: 'light', toggle: vi.fn(), setTheme: vi.fn() }) }));

class QuietSocket {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  readyState = QuietSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

interface PaintCase {
  path: string;
  savedSeen?: boolean;
  exited?: boolean;
  /** The status answer. Without one the read fails. */
  status?: { configured: boolean };
  waiting: boolean;
  /** Whether the page is painted when the answer has not come after more than a second. */
  waitingLong?: boolean;
  answered: boolean;
  redirects?: boolean;
  opensAtOnceNextTime?: boolean;
}

const CASES = 'src/components/testdata/shell_first_paint.yaml';
const STATUS = `${KICKSTART_PATH}/status`;

// The rule as the app ships it: the test reads what is painted, not a class name.
const rule = readFileSync(resolve(process.cwd(), 'src/app/globals.css'), 'utf8').match(/^html:not\(.*first-run-hold.*$/m)![0];

/** What the browser does before the body is painted. */
function load(): void {
  document.documentElement.removeAttribute(PAGES_OPEN_ATTRIBUTE);
  new Function(FIRST_PAINT_SCRIPT)();
}

beforeEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  nav.replace.mockClear();
  vi.stubGlobal('WebSocket', QuietSocket);
  const style = document.createElement('style');
  style.textContent = rule;
  document.head.append(style);
});
afterEach(() => {
  cleanup();
  document.head.querySelector('style')?.remove();
  document.documentElement.removeAttribute(PAGES_OPEN_ATTRIBUTE);
  vi.unstubAllGlobals();
});

describe('the first paint of the app', () => {
  for (const entry of loadCases(CASES)) {
    const test = entry as unknown as PaintCase;
    it(entry.name, async () => {
      let answer: () => void = () => {};
      const held = new Promise<void>((done) => { answer = done; });
      vi.stubGlobal('fetch', vi.fn(async (input: string | URL) => {
        if (!String(input).includes(STATUS)) return Response.json({ error: 'not part of this case' }, { status: 404 });
        await held;
        return test.status ? Response.json(test.status) : Response.json({ error: 'the server could not read its settings' }, { status: 500 });
      }));
      if (test.savedSeen) rememberSetupSaved();
      if (test.exited) rememberSetupExit();
      load();
      nav.pathname = test.path;
      await act(async () => { render(<LayoutShell>the page</LayoutShell>); });

      const painted = (when: string, want: boolean) => {
        const main = document.querySelector('main')!;
        expect(main.textContent, `${when}: the page is mounted`).toContain('the page');
        for (const part of [main, document.querySelector('.asb-layout')!]) {
          if (want) expect(part, when).toBeVisible();
          else expect(part, when).not.toBeVisible();
        }
      };
      painted('before the answer', test.waiting);
      if (test.waitingLong !== undefined) {
        await act(async () => { await new Promise((done) => setTimeout(done, 1100)); });
        painted('a second later, still without the answer', test.waitingLong);
      }
      await act(async () => { answer(); await new Promise((done) => setTimeout(done, 0)); });
      painted('after the answer', test.answered);
      if (test.redirects) expect(nav.replace).toHaveBeenCalledWith('/kickstart');
      else expect(nav.replace).not.toHaveBeenCalled();
      load();
      expect(document.documentElement.hasAttribute(PAGES_OPEN_ATTRIBUTE), 'the next load does not wait').toBe(test.opensAtOnceNextTime === true);
    });
  }

  it('holds in the exported file of every page with the sidebar, and not in the one of setup', () => {
    for (const [path, holds] of [['/', true], ['/projects', true], ['/share', true], ['/kickstart', false]] as const) {
      nav.pathname = path;
      expect(renderToString(<LayoutShell>the page</LayoutShell>).includes('first-run-hold'), path).toBe(holds);
    }
  });
});
