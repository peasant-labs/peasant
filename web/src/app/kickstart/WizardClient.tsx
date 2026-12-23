'use client';

import { SetupFlow } from '@/components/setup/SetupFlow';

/**
 * Setup in the browser. A visit from settings starts at the first step, with the
 * saved choices filled in, because the server builds the session from the saved
 * file.
 */
export function WizardClient() {
  return <SetupFlow />;
}
