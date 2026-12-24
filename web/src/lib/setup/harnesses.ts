import { Harness } from '@peasant-labs/schema';

/** The harnesses an empty machine is told about. Each is one this build can import from. */
export const SETUP_HARNESSES: readonly Harness[] = Object.freeze([
  Harness.ClaudeCode,
  Harness.Codex,
  Harness.Cursor,
  Harness.OpenCode,
  Harness.AntigravityCLI,
  Harness.Pi,
]);
