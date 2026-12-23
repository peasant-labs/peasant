import { closed } from '@peasant-labs/fairtrade/closed-value';
import {
  SyncPushSessionStatus,
  SyncPushStep,
  SyncPushStepOutcome,
  type SyncPushResponse,
  type SyncPushSessionResult,
} from '@peasant-labs/schema';

/** What the publish wizard says about each session once a push answered. */
export const PushRowState = Object.freeze({
  Published: closed('done', 'published'),
  Updated: closed('done', 'updated'),
  Unchanged: closed('unchanged', 'already up to date'),
  Held: closed('held', 'not sent, still indexing'),
  Failed: closed('error', 'failed'),
  /** The answer left the session out. */
  Unanswered: closed('error', 'no answer'),
} as const);
export type PushRowState = (typeof PushRowState)[keyof typeof PushRowState];

export interface PushRowResult {
  state: PushRowState;
  /** What the reader should know besides the state: a failure's reason, or a collective that did not take it. */
  notes: string[];
  /** The transcript online, when it is there. */
  url?: string;
}

const ROW_STATES: Record<SyncPushSessionResult['status'], PushRowState> = {
  [SyncPushSessionStatus.New]: PushRowState.Published,
  [SyncPushSessionStatus.Updated]: PushRowState.Updated,
  [SyncPushSessionStatus.Skipped]: PushRowState.Unchanged,
  [SyncPushSessionStatus.Held]: PushRowState.Held,
  [SyncPushSessionStatus.Error]: PushRowState.Failed,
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
  if (!result) return { state: PushRowState.Unanswered, notes: ['peasant online did not say what happened to this session. open it to see if it is there.'] };
  const notes = result.status === SyncPushSessionStatus.Error && result.error ? [sentence(result.error)] : [];
  for (const step of result.steps ?? []) {
    if (step.step !== SyncPushStep.AddCollective || !step.collectiveId) continue;
    const name = names.get(step.collectiveId) ?? 'a collective';
    if (step.outcome === SyncPushStepOutcome.PendingApproval) notes.push(`an owner of ${name} approves it first.`);
    // A failed step is the row's own failure; a skipped one is not.
    if (step.outcome === SyncPushStepOutcome.Skipped && step.reason && result.status !== SyncPushSessionStatus.Held) notes.push(`${name}: ${sentence(step.reason)}`);
  }
  return { state: ROW_STATES[result.status], notes, url: webUrl(result.transcriptUrl) };
}

/** How many of the push's sessions peasant online holds now. */
export function sessionsOnline(response: SyncPushResponse): number {
  const held: ReadonlySet<SyncPushSessionResult['status']> = new Set([SyncPushSessionStatus.New, SyncPushSessionStatus.Updated, SyncPushSessionStatus.Skipped]);
  return response.sessions.filter((session) => held.has(session.status) || Boolean(session.transcriptUrl)).length;
}

/** What one collective did with the sessions of a finished push. */
export interface CollectiveOutcome {
  /** Sessions it can read now. */
  shared: number;
  /** Sessions an owner of it has to approve first. */
  waiting: number;
}

/** The collectives that took a session, by id. One that took none is left out; the session's row says why. */
export function collectiveOutcomes(response: SyncPushResponse): Map<string, CollectiveOutcome> {
  const outcomes = new Map<string, CollectiveOutcome>();
  for (const step of response.sessions.flatMap((session) => session.steps ?? [])) {
    if (step.step !== SyncPushStep.AddCollective || !step.collectiveId) continue;
    const shared = step.outcome === SyncPushStepOutcome.Succeeded;
    if (!shared && step.outcome !== SyncPushStepOutcome.PendingApproval) continue;
    const before = outcomes.get(step.collectiveId) ?? { shared: 0, waiting: 0 };
    outcomes.set(step.collectiveId, shared ? { ...before, shared: before.shared + 1 } : { ...before, waiting: before.waiting + 1 });
  }
  return outcomes;
}

/** How a collective's row reads: whole answers in words, and a count only when the sessions differ. */
export function collectiveOutcomeLine({ shared, waiting }: CollectiveOutcome, sent: number): string {
  if (waiting === 0) return shared === sent ? 'can read' : `can read ${shared} of ${sent}`;
  if (shared === 0) return waiting === sent ? 'waits for approval' : `${waiting} of ${sent} wait for approval`;
  return `can read ${shared}, ${waiting} ${waiting === 1 ? 'waits' : 'wait'} for approval`;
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
