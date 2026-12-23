'use client';

import { useEffect, useState } from 'react';
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import { MessageSquare, Users } from 'lucide-react';
import type { SyncAuthResponse } from '@peasant-labs/schema';
import { AppSidebar, APP_SIDEBAR_APPS, type AppSidebarGroup } from '@/lib/ft-ui';
import { useFeedbackControl } from '@/components/feedback/FeedbackProvider';
import { FEEDBACK_COPY } from '@/lib/feedback/copy';
import { useTheme } from '@/hooks/useTheme';
import { useServerCapabilities } from '@/contexts/ServerCapabilitiesContext';
import { OPEN_COMMAND_PALETTE_EVENT } from '@/components/command/CommandPalette';
import { isSectionActive, visibleNavSections } from '@/lib/nav/sections';
import { settingsSectionHref } from '@/lib/settings/catalog';
import { villageAuthFocusReader } from '@/lib/api/villageAuthFocus';
import { DOCS_URL, onlineCollectivesHref } from '@/lib/village/links';

/**
 * Where the switcher's other app lives: the docs, opened in a new tab.
 * Fairtrade hides community and never lists online or local in a switcher;
 * the collectives link is the local app's way to online.
 */
function switcherApps() {
  const urls: Partial<Record<string, string>> = { docs: DOCS_URL };
  return APP_SIDEBAR_APPS.map((entry) => {
    const href = urls[entry.id];
    return href ? { ...entry, href } : entry;
  });
}

/** The pages under Home: a project's sessions and a transcript. */
const UNDER_HOME = ['/sessions', '/projects'];

/**
 * The sign-in this computer publishes with, for the account row. A read that
 * fails leaves the row out: the sidebar never guesses who is signed in. A
 * sign-in or log-out happens in a terminal or another tab, so the sign-in is
 * read again on return to this window, through the one reader the online page
 * shares, so one focus is at most one read.
 */
function useSignIn(): SyncAuthResponse | null {
  const [auth, setAuth] = useState<SyncAuthResponse | null>(null);
  useEffect(() => villageAuthFocusReader().subscribe(setAuth), []);
  return auth;
}

function NextLink({ href, ...rest }: { href: string } & React.AnchorHTMLAttributes<HTMLAnchorElement>) {
  return <Link href={href} {...rest} />;
}

/**
 * The local app's sidebar: fairtrade's AppSidebar, with the nav derived from
 * the section registry (lib/nav/sections.ts). Route-only sections (online,
 * analytics, changes, the code map) and `/share` are not linked from it. A
 * settings page keeps this same nav, settings current: its sections are the
 * in-page section bar of the settings page itself. The sidebar owns its own
 * order, the same in every app: the app's pages, then shortcuts near the
 * footer (search, the command palette on ⌘K; the docs; then the collectives
 * link, which opens online), then the account, settings gear and theme toggle.
 * Fairtrade turns the registry's settings entry into that gear. `feedback` opens
 * the panel beside the page (components/feedback), wherever there is one.
 */
export function LocalSidebar() {
  const pathname = usePathname() ?? '/';
  const { theme, setTheme } = useTheme();
  const { capabilities } = useServerCapabilities();
  const auth = useSignIn();
  const feedback = useFeedbackControl();
  const nav = visibleNavSections(capabilities);
  const home = nav.find((entry) => entry.href === '/');

  const groups: AppSidebarGroup[] = [
    {
      id: 'sections',
      ariaLabel: 'sections',
      items: [
        // No description tooltips: an item is named by its label alone.
        ...nav.map((entry) => ({ id: entry.id, label: entry.label, href: entry.href, icon: entry.icon })),
        // Opens a panel beside the page, so it is never the current item. It belongs with
        // the shortcuts, which take no in-app action in the fairtrade version pinned here.
        ...(feedback === null ? [] : [{ id: 'feedback', label: FEEDBACK_COPY.panel, icon: MessageSquare, onSelect: feedback.toggle }]),
        // Leaves this app: fairtrade lists it with the shortcuts, not the pages.
        { id: 'collectives', label: 'collectives', href: onlineCollectivesHref(), icon: Users, external: true, target: '_blank', rel: 'noreferrer' },
      ],
    },
  ];
  const underHome = UNDER_HOME.some((prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`));
  const currentId = nav.find((entry) => isSectionActive(entry, pathname))?.id ?? (underHome ? home?.id : undefined);

  return (
    <AppSidebar
      app="local"
      apps={switcherApps()}
      groups={groups}
      currentId={currentId}
      search={{ onOpen: () => window.dispatchEvent(new Event(OPEN_COMMAND_PALETTE_EVENT)), shortcut: '⌘K', keyShortcuts: 'Meta+K Control+K' }}
      theme={theme}
      onThemeChange={setTheme}
      homeHref="/"
      account={auth?.authenticated && auth.username ? { handle: auth.username, href: settingsSectionHref('account') } : undefined}
      LinkComponent={NextLink}
      storageKey="peasant.local-sidebar"
    />
  );
}
