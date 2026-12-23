import { Harness, isHarness } from '@peasant-labs/schema';
import { providerDisplayName } from '@/lib/ft-ui';

/** The harnesses an empty machine is told about. Each is one this build can import from. */
export const SETUP_HARNESSES: readonly Harness[] = Object.freeze([
  Harness.ClaudeCode,
  Harness.Codex,
  Harness.Cursor,
  Harness.OpenCode,
  Harness.AntigravityCLI,
  Harness.Pi,
]);

/** A harness's name in lowercase chrome. One this build cannot name keeps the server's own word. */
export function harnessName(harness: string): string {
  return isHarness(harness) ? providerDisplayName(harness).toLowerCase() : harness;
}
