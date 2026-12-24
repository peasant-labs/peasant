import { isHarness } from '@peasant-labs/schema';
import { providerDisplayName } from '@/lib/ft-ui';

/** A harness's name in lowercase chrome ("claude code"). One this build cannot name keeps the server's own word. */
export function harnessName(harness: string): string {
  return isHarness(harness) ? providerDisplayName(harness).toLowerCase() : harness;
}
