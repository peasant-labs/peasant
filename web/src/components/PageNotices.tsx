'use client';

import { ConnectionFaultNotice } from '@/components/ConnectionFaultNotice';
import { LocalClaimPrompt } from '@/components/LocalClaimPrompt';
import { LocalOfflineNotice } from '@/components/LocalOfflineNotice';
import { useLocalAppHealth } from '@/hooks/useLocalAppHealth';

/**
 * The page-column notices, in one slot above the page.
 *
 * They never stack: a stopped app is the offline notice's story, and the
 * connection-fault banner stands down while the socket is down. Only one of the
 * two can be on screen at a time. The one-time local claim prompt is a decision
 * card, not a fault notice, and reads above them; it stands down while the app
 * is offline.
 *
 * The local app's health is read once here and handed to both notices that
 * depend on it, so the page runs one health check loop, not one per notice.
 */
export function PageNotices() {
  const health = useLocalAppHealth();
  return (
    <>
      <LocalClaimPrompt offline={health.offline} />
      <ConnectionFaultNotice />
      <LocalOfflineNotice health={health} />
    </>
  );
}
