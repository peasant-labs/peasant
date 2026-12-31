import { closed } from '@peasant-labs/fairtrade/closed-value';
import {
  LocalPublicationState,
  SyncPushSessionStatus,
  SyncPushStep,
  SyncPushStepOutcome,
  VillageShareStatus,
  type LocalPublication,
  type SyncPushResponse,
  type SyncPushSessionResult,
} from '@peasant-labs/schema';

/** What the publish wizard says about each session once a push answered. */
export const PushRowState = Object.freeze({
  Published: closed('done', 'published'),
  Updated: closed('done', 'updated'),
  Unchanged: closed('unchanged', 'already up to date'),
  /** Not sent for a reason the answer gives, such as an index that is not finished or a transcript its owner deleted. */
  Held: closed('held', 'not sent'),
  Failed: closed('error', 'failed'),
  /** The answer left the session out. */
  Unanswered: closed('error', 'no answer'),
} as const);
export type PushRowState = (typeof PushRowState)[keyof typeof PushRowState];

export interface PushRowResult {
  state: PushRowState;
  /** What the reader should know besides the state: why it failed or was not sent, or a collective that did not take it. */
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
    if (step.step === SyncPushStep.Content && step.reason && result.status === SyncPushSessionStatus.Held) notes.push(sentence(step.reason));
    if (step.step !== SyncPushStep.AddCollective || !step.collectiveId) continue;
    const name = names.get(step.collectiveId) ?? 'a collective';
    if (step.outcome === SyncPushStepOutcome.PendingApproval) notes.push(`an owner of ${name} approves it first.`);
    // A failed step is the row's own failure; a skipped one is not.
    if (step.outcome === SyncPushStepOutcome.Skipped && step.reason && result.status !== SyncPushSessionStatus.Held) notes.push(`${name}: ${sentence(step.reason)}`);
  }
  return { state: ROW_STATES[result.status], notes, url: webUrl(result.transcriptUrl) };
}

/** One collective and what it can do with the published sessions. */
export interface Reader {
  id: string;
  name: string;
  /** Sessions its members can read. */
  shared: number;
  /** Sessions one of its owners has to approve first. */
  waiting: number;
}

/** Who can read a set of sessions, as peasant online says it. */
export interface Readers {
  /** How many of the sessions are online. */
  published: number;
  /** How many of those are public: anyone can read them. */
  open: number;
  collectives: Reader[];
}

/**
 * The readers from the publications read with its audience. The push answer
 * cannot say this: a collective that had a transcript before, and a share whose
 * receipt was not recorded, are not a success there.
 */
export function readersOf(publications: readonly LocalPublication[]): Readers {
  const byId = new Map<string, Reader>();
  for (const member of publications.flatMap((publication) => publication.audience ?? [])) {
    const reader = byId.get(member.collectiveId) ?? { id: member.collectiveId, name: member.name, shared: 0, waiting: 0 };
    if (member.status === VillageShareStatus.Approved) reader.shared += 1;
    else reader.waiting += 1;
    byId.set(reader.id, reader);
  }
  return {
    published: publications.filter((publication) => publication.state === LocalPublicationState.Published).length,
    open: publications.filter((publication) => publication.public === true).length,
    collectives: [...byId.values()].sort((a, b) => a.name.localeCompare(b.name)),
  };
}

/** How a collective's row reads: whole answers in words, and a count only when the sessions differ. */
export function readerLine({ shared, waiting }: Reader, published: number): string {
  if (waiting === 0) return shared === published ? 'can read' : `can read ${shared} of ${published}`;
  if (shared === 0) return waiting === published ? 'waits for approval' : `${waiting} of ${published} ${waiting === 1 ? 'waits' : 'wait'} for approval`;
  return `can read ${shared}, ${waiting} ${waiting === 1 ? 'waits' : 'wait'} for approval`;
}

/**
 * Who can read the sessions besides the collectives that are listed, or null
 * when that is nobody. `total` is how many were sent: when fewer are online, the
 * line says how many, because it speaks of those alone.
 */
export function restLine({ published, open, collectives }: Readers, total: number): string | null {
  const [are, them] = published === 1 ? ['it is', 'it'] : ['they are', 'them'];
  const online = published < total ? `${published} of ${total} ${published === 1 ? 'is' : 'are'} online. ` : '';
  if (open > 0 && open === published) return `${online}${are} public, so anyone can read ${them}.`;
  if (open > 0) {
    const some = `${online}${open} of ${online ? 'those ' : ''}${published} ${open === 1 ? 'is public, so anyone can read it' : 'are public, so anyone can read those'}.`;
    return collectives.length > 0 ? some : `${some} only you can read the rest.`;
  }
  return collectives.length > 0 ? null : `${online}only you can read ${them} until you add a collective.`;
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
  if (held > 0) parts.push(`${held} not sent`);
  const said = parts.filter(Boolean).join(', ');
  return said || `no answer for ${requested} ${requested === 1 ? 'session' : 'sessions'}`;
}
