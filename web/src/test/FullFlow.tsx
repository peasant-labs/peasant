import { KickstartFlow } from '@/components/kickstart/KickstartFlow';
import { KickstartScope } from '@/lib/kickstart/values';

/**
 * The generic flow over a session of the full scope, for the suites that prove it
 * draws whatever stops a server serves. The selection page is the page that
 * mounts it; setup has pages of its own (components/setup).
 */
export function FullFlow() {
  return <KickstartFlow scope={KickstartScope.Full} title="set up peasant" trail={[{ label: 'set up peasant' }]} ariaLabel="set up peasant" />;
}
