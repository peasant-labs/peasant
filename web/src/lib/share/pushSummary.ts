import {
  SyncPushSessionStatus,
  SyncPushStep,
  SyncPushStepOutcome,
  type SyncPushResponse,
  type SyncPushSessionResult,
} from '@peasant-labs/schema';

/** What the publish wizard says about each session once a push answered. */
export type PushRowState = 'done' | 'unchanged' | 'held' | 'error';

export interface PushRowResult {
  state: PushRowState;
  /** The state in words. */
  label: string;
  /** What the reader should know besides the state: a failure's reason, or a collective that did not take it. */
  notes: string[];
  /** The transcript online, when it is there. */
  url?: string;
}

const ROW_STATES: Record<SyncPushSessionResult['status'], { state: PushRowState; label: string }> = {
  [SyncPushSessionStatus.New]: { state: 'done', label: 'published' },
  [SyncPushSessionStatus.Updated]: { state: 'done', label: 'updated' },
  [SyncPushSessionStatus.Skipped]: { state: 'unchanged', label: 'already up to date' },
  [SyncPushSessionStatus.Held]: { state: 'held', label: 'not sent, still indexing' },
  [SyncPushSessionStatus.Error]: { state: 'error', label: 'failed' },
};

/** The server's address, only when a browser may open it. */
function webUrl(url: string | undefined): string | undefined {
  return url && /^https?:\/\//i.test(url) ? url : undefined;
}

function sentence(text: string): string {
  const line = text.trim();
  return /[.!?]$/.test(line) ? line : `${line}.`;
}

/** One session's row. A session the answer leaves out was not sent, and says so. */
export function pushRowResult(result: SyncPushSessionResult | undefined, names: ReadonlyMap<string, string>): PushRowResult {
  if (!result) return { state: 'error', label: 'no answer', notes: ['peasant online did not say what happened to this session. open it to see if it is there.'] };
  const row = ROW_STATES[result.status];
  const notes = result.status === SyncPushSessionStatus.Error && result.error ? [sentence(result.error)] : [];
  for (const step of result.steps ?? []) {
    if (step.step !== SyncPushStep.AddCollective || !step.collectiveId) continue;
    const name = names.get(step.collectiveId) ?? 'a collective';
    if (step.outcome === SyncPushStepOutcome.PendingApproval) notes.push(`an owner of ${name} approves it first.`);
    // A failed step is the row's own failure; a skipped one is not.
    if (step.outcome === SyncPushStepOutcome.Skipped && step.reason && result.status !== SyncPushSessionStatus.Held) notes.push(`${name}: ${sentence(step.reason)}`);
  }
  return { ...row, notes, url: webUrl(result.transcriptUrl) };
}

/** The headline of a finished push. */
export function pushHeadline(response: SyncPushResponse, requested: number): string {
  const sent = response.new + response.updated;
  const parts = [
    sent > 0 ? `${sent} published` : '',
    response.errors > 0 ? `${response.errors} failed` : '',
    response.skipped > 0 ? `${response.skipped} already up to date` : '',
  ];
  const held = response.sessions.filter((session) => session.status === SyncPushSessionStatus.Held).length;
  if (held > 0) parts.push(`${held} still indexing`);
  const said = parts.filter(Boolean).join(', ');
  return said || `no answer for ${requested} ${requested === 1 ? 'session' : 'sessions'}`;
}
