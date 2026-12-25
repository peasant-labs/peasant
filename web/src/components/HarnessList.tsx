import { ProviderIcon } from '@/lib/ft-ui';
import { harnessName } from '@/lib/harnessName';
import { SETUP_HARNESSES } from '@/lib/setup/harnesses';

/** The harnesses this build can index, each with its mark in its own colour: what an empty page names. */
export function HarnessList() {
  return (
    <ul className="harness-list">
      {SETUP_HARNESSES.map((harness) => (
        <li key={harness}>
          <ProviderIcon harness={harness} accent /> {harnessName(harness)}
        </li>
      ))}
    </ul>
  );
}
