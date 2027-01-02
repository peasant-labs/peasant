'use client';

import { ProjectRouteKind } from '@/lib/navigation/projectRoutes';

import { useEffect, useRef, useState, type ReactNode } from 'react';
import { usePathname } from 'next/navigation';
import { WebSocketProvider } from '@/contexts/WebSocketContext';
import { ServerCapabilitiesProvider } from '@/contexts/ServerCapabilitiesContext';
import { PublishProvider } from '@/contexts/PublishContext';
import { PublishJobsProvider } from '@/contexts/PublishJobsContext';
import { PublishJobsDock } from '@/components/share/PublishJobsDock';
import { AppSidebarLayout } from '@/lib/ft-ui';
import { LocalSidebar } from '@/components/LocalSidebar';
import { PageNotices } from '@/components/PageNotices';
import { CommandPalette } from '@/components/command/CommandPalette';
import { FeedbackProvider } from '@/components/feedback/FeedbackProvider';
import { DevAnnotateOverlay } from '@/components/dev/DevAnnotateOverlay';
import { playEnter } from '@/lib/motion/enter';
import { parseTranscriptRoute } from '@/lib/navigation/projectRoutes';
import { FirstRunHold, FirstRunProvider } from '@/hooks/useFirstRun';
import { KICKSTART_ROUTE } from '@/lib/kickstart/entry';

/** The transcript holds dialogs that position against the screen, so it only fades in. */
const FADE_ONLY = ['/projects'];

/**
 * A page arriving in the shell: the page body fades and rises into place on
 * each route change (lib/motion/enter.ts), and only fades where a page holds
 * screen-positioned dialogs, so they never ride a moving box. The first page
 * is already on screen when the app starts, so it does not play.
 */
function usePageEnter(): void {
  const pathname = usePathname() ?? '/';
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    const main = document.querySelector('main');
    if (!main) return;
    const rise = !FADE_ONLY.some((prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`));
    return playEnter(main, { rise });
  }, [pathname]);
}

function PageEnter() {
  usePageEnter();
  return null;
}

/**
 * LayoutShell wraps the app in the WebSocket provider and renders the
 * persistent chrome: fairtrade's sidebar beside the page (a top bar with a
 * drawer on a phone) and, at the top of the page column while the local app is
 * unreachable, the offline notice (pinned where the screen has room, scrolling
 * with the page elsewhere — see LocalOfflineNotice). The WebSocket connection
 * lives here — pages subscribe/unsubscribe to channels without tearing down the
 * socket.
 *
 * The first-run tour (components/tour) is not mounted. Its provider, steps and
 * the `data-tour` anchors stay in the tree so it can come back.
 * The publish scan cache, in-flight publishes and the list of publishes the
 * server runs also live here, so they outlive the pages that use them.
 */
export function LayoutShell({ children }: { children: ReactNode }) {
  const pathname = usePathname() ?? '/';
  // Static export renders the shell at its fallback route. Start with that
  // same unbounded shell during hydration, then apply the actual route. React
  // does not repair a server/client class mismatch on the existing layout.
  const [hydrated, setHydrated] = useState(false);
  useEffect(() => setHydrated(true), []);
  const route = parseTranscriptRoute(pathname);
  const viewport = hydrated && (route.kind === ProjectRouteKind.Canonical || route.kind === ProjectRouteKind.Legacy);
  // Setup owns the whole screen: nothing the sidebar links to works before it is saved.
  const setup = pathname.replace(/\/+$/, '') === KICKSTART_ROUTE;
  return (
    <WebSocketProvider>
      <ServerCapabilitiesProvider>
        <PublishJobsProvider>
        <PublishProvider>
          {/* Sends the person to setup from any top-level page until setup has been saved,
              and holds a page that starts something on mount until that is decided. */}
          <FirstRunProvider>
            {setup ? (
              <>
                <PageNotices />
                <main>{children}</main>
              </>
            ) : (
              <>
              <FirstRunHold />
              <FeedbackProvider>
                <AppSidebarLayout sidebar={<LocalSidebar />} viewport={viewport} notice={<PageNotices />} mainAs="main">
                  {children}
                </AppSidebarLayout>
              </FeedbackProvider>
              </>
            )}
          </FirstRunProvider>
          <PageEnter />
          <CommandPalette />
          {!setup && <PublishJobsDock />}
          {process.env.NODE_ENV === 'development' && <DevAnnotateOverlay />}
        </PublishProvider>
        </PublishJobsProvider>
      </ServerCapabilitiesProvider>
    </WebSocketProvider>
  );
}
