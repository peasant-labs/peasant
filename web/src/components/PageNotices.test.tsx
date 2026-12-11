/**
 * The page-notice slot under the REAL shell: the due claim prompt must render
 * inside the shell's budgeted notice area and publish its measured height to
 * --app-notice-height (the same mechanism the local offline notice uses), so
 * the shell's full-height pages shrink by the card and the whole app stays
 * within its viewport budget — never grows past it in the page flow.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StrictMode } from 'react';
import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import { AppSidebarLayout } from '@/lib/ft-ui';
import { WebSocketProvider } from '@/contexts/WebSocketContext';
import { MockWebSocket } from '@/test/mockWebSocket';
import { PageNotices } from './PageNotices';
import { LOCAL_CLAIM_PROMPT_TESTID } from './LocalClaimPrompt';
import { LOCAL_OWNER_STATUS_PATH } from '@/lib/api/localOwner';
import { LOCAL_HEALTH_ROUTE } from '@/hooks/useLocalAppHealth';
import { dueLocalOwnerStatus } from '@/test/fixtures/localOwner';
import { LocalRoute } from '@peasant-labs/schema/local-api';

vi.mock('next/navigation', () => ({ usePathname: () => '/', useSearchParams: () => new URLSearchParams(), useRouter: () => ({ push: vi.fn() }) }));

const SIDEBAR_TESTID = 'sidebar';
const PAGE_BODY_COPY = 'the page body';

let originalWebSocket: typeof globalThis.WebSocket;

beforeEach(() => {
  originalWebSocket = globalThis.WebSocket;
  // @ts-expect-error — a scripted stand-in for the browser WebSocket.
  globalThis.WebSocket = MockWebSocket;
  MockWebSocket.reset();
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL) => {
    const url = new URL(String(input), 'http://localhost');
    if (url.pathname === LOCAL_HEALTH_ROUTE) return Response.json({ status: 'ok' });
    if (url.pathname === LocalRoute.GetUICapabilities.path()) return Response.json({ uiCapabilities: [] });
    if (url.pathname === LocalRoute.GetSyncAuth.path()) return Response.json({ authenticated: false });
    if (url.pathname === LOCAL_OWNER_STATUS_PATH) return Response.json(dueLocalOwnerStatus());
    throw new Error(`unexpected test request ${url.pathname}`);
  }));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  globalThis.WebSocket = originalWebSocket;
  document.documentElement.style.removeProperty('--app-notice-height');
});

function mountShell() {
  render(
    <StrictMode>
      <WebSocketProvider>
        <AppSidebarLayout sidebar={<div data-testid={SIDEBAR_TESTID} />} viewport={false} notice={<PageNotices />} mainAs="main">
          <div>{PAGE_BODY_COPY}</div>
        </AppSidebarLayout>
      </WebSocketProvider>
    </StrictMode>,
  );
  // The provider connects on mount; answer it so the fault notice stands down.
  const socket = MockWebSocket.latest();
  act(() => socket.onopen?.(new Event('open')));
}

let rectSpy: ReturnType<typeof vi.spyOn> | null = null;

describe('PageNotices with the claim prompt due', () => {
  afterEach(() => {
    rectSpy?.mockRestore();
    rectSpy = null;
  });

  it('renders the prompt inside the shell notice area and budgets its height', async () => {
    rectSpy = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ height: 96 } as DOMRect);
    mountShell();

    const card = await screen.findByTestId(LOCAL_CLAIM_PROMPT_TESTID);
    // The card lives inside the shell's own notice area — the one slot the
    // shell budgets for — never in the unbounded page flow beside the body.
    const notice = card.closest('.asb-notice');
    expect(notice).not.toBeNull();
    expect(notice!.contains(screen.getByText(PAGE_BODY_COPY))).toBe(false);

    // The measured height is published for the full-height pages under it.
    await waitFor(() => expect(document.documentElement.style.getPropertyValue('--app-notice-height')).toBe('96px'));
  });

  it('clears the published height when the prompt goes', async () => {
    mountShell();
    await screen.findByTestId(LOCAL_CLAIM_PROMPT_TESTID);
    cleanup();
    expect(document.documentElement.style.getPropertyValue('--app-notice-height')).toBe('');
  });
});
