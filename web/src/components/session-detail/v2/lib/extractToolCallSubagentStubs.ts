import type { SubagentChildDetailVM, ToolCallVM } from '@peasant-labs/fairtrade/ui';
import type { TurnOutlineSubagentStub } from '@peasant-labs/schema';

const SUBAGENT_TOOL_NAMES = new Set(['agent', 'task', 'spawn_agent']);
const RE_SUBAGENT_OUTPUT_IDS = [
  /agentId:\s*([A-Za-z0-9_-]+)/g,
  /"agent_id"\s*:\s*"([A-Za-z0-9_-]+)"/g,
  /task_id:\s*([A-Za-z0-9_-]+)/g,
];

/**
 * Mirrors `resolvePageSubagentStubsOnConn` in `internal/store/progressive_reads.go`
 * for hydrated tool calls and will be replaced by a server-provided field.
 */
export function extractToolCallSubagentStubs(
  toolCalls: readonly ToolCallVM[] | undefined,
  childrenMap: ReadonlyMap<string, SubagentChildDetailVM>,
): TurnOutlineSubagentStub[] {
  if (!toolCalls || toolCalls.length === 0 || childrenMap.size === 0) return [];
  const stubs: TurnOutlineSubagentStub[] = [];
  const seen = new Set<string>();
  for (const tc of toolCalls) {
    if (!SUBAGENT_TOOL_NAMES.has(tc.name.trim().toLowerCase())) continue;
    const output = typeof tc.output === 'string' ? tc.output : '';
    if (!output) continue;
    for (const pattern of RE_SUBAGENT_OUTPUT_IDS) {
      pattern.lastIndex = 0;
      let match: RegExpExecArray | null;
      while ((match = pattern.exec(output)) !== null) {
        const raw = match[1];
        if (!raw) continue;
        const resolved = childrenMap.has(raw)
          ? raw
          : childrenMap.has(`agent-${raw}`)
            ? `agent-${raw}`
            : null;
        if (resolved && !seen.has(resolved)) {
          seen.add(resolved);
          stubs.push({ subagentSessionId: resolved });
        }
      }
    }
  }
  return stubs;
}
