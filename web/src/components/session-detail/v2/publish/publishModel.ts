import { LocalCollectiveSuggestionReason as SchemaLocalCollectiveSuggestionReason, LocalPublicationState as SchemaLocalPublicationState, SyncPushSessionStatus as SchemaSyncPushSessionStatus, SyncPushStep as SchemaSyncPushStep, SyncPushStepOutcome as SchemaSyncPushStepOutcome, VillageCollectiveAcceptanceMode as SchemaVillageCollectiveAcceptanceMode, VillageShareStatus as SchemaVillageShareStatus } from '@peasant-labs/schema';
/**
 * What the transcript page's publish bar and popup show, derived from the Local
 * API answers the page already holds.
 *
 * Nothing here decides a rule the server owns. The bar and popup restate the
 * server's publication state, audience, collectives and push result in
 * fairtrade's vocabulary; the one comparison made here is "N new turns", the
 * turns this page received that are newer than the publication village holds.
 */

import type {
  LocalPublication,
  LocalPublicationAudienceMember,
  LocalVillageCollective,
  SyncPushRequest,
  SyncPushResponse,
  SyncPushStepResult,
} from '@peasant-labs/schema';
import type { PublishCollectiveChoice, PublishState } from '@/lib/ft-ui';
import { pushRequestBody } from '@/lib/share/push';
import { stepWithReason } from '@/lib/share/publishFailure';
import type { SelectableRedactionLevel } from '@/lib/share/redactions';
export { reviewMatches } from '@/lib/share/reviewMatches';
export type { ReviewMatch } from '@/lib/share/reviewMatches';

// ---------------------------------------------------------------------------
// The bar
// ---------------------------------------------------------------------------

/**
 * How many of the page's turns are newer than the publication. A turn whose
 * timestamp cannot be read is not counted: the count only ever names turns it
 * can show are new.
 */
/**
 * The scan cache key for one session. It is the store revision, not the
 * number of turns this page has loaded: a later segment can grow without
 * changing segment 0's length.
 */
export function scanVersion(revision: string, turnCount?: number): string | null {
  // Store-wide revisions invalidate every session's scan after any ingest.
  // The fallback is per-session but cannot detect edits that keep its count.
  // Prefixes prevent a revision and a count from sharing a cache entry.
  if (revision.trim()) return `revision:${revision}`;
  if (Number.isSafeInteger(turnCount) && turnCount != null && turnCount >= 0) return `turn-count:${turnCount}`;
  return null;
}

export type TurnComparison =
  | { comparable: true; newTurns: number }
  | { comparable: false; reason: string };

/**
 * New turns are comparable only when every segment the directory names is
 * loaded. A shorter read cannot say that nothing newer exists.
 */
export function compareLoadedTurns(options: {
  loadedSegments: number;
  totalSegments: number;
  turns: readonly { timestamp: string }[];
  publishedAt: string | undefined;
}): TurnComparison {
  // Before the directory answers, the page doesn't know how long the session is.
  if (options.totalSegments <= 0) return { comparable: false, reason: "the new turns aren't counted yet." };
  if (options.loadedSegments < options.totalSegments) {
    return { comparable: false, reason: "this session is long, so the number of new turns isn't shown." };
  }
  return { comparable: true, newTurns: countNewTurns(options.turns, options.publishedAt) };
}

export function countNewTurns(turns: readonly { timestamp: string }[], publishedAt: string | undefined): number {
  if (!publishedAt) return 0;
  const published = Date.parse(publishedAt);
  if (Number.isNaN(published)) return 0;
  return turns.filter((turn) => {
    const at = Date.parse(turn.timestamp);
    return !Number.isNaN(at) && at > published;
  }).length;
}

/** The collectives that can read the transcript now: the approved shares. */
export function approvedReaders(publication: LocalPublication | null): LocalPublicationAudienceMember[] {
  return (publication?.audience ?? []).filter((member) => member.status === SchemaVillageShareStatus.Approved);
}

export interface BarModel {
  state: PublishState;
  collectives?: number;
  newTurns?: number;
  collective?: string;
  visibility?: 'public' | 'private';
}

/** Whether a published transcript is public, or undefined when it was not read. */
export function visibilityOf(publication: LocalPublication | null): 'public' | 'private' | undefined {
  if (publication?.public === undefined) return undefined;
  return publication.public ? 'public' : 'private';
}

/**
 * The bar's status. A publish in flight wins; then a session this computer has
 * not published is `not published`; a published one is under auto-publish, has
 * new turns, or is up to date. The collective count is left out when village
 * could not be asked who reads the transcript.
 *
 * The saved ingestion selection is push metadata and is not used to derive the
 * bar's state; the server owns `autoPublish`.
 */
export function barModel(options: {
  publication: LocalPublication;
  audienceKnown: boolean;
  newTurns?: number;
  publishingTo?: number;
}): BarModel {
  const { publication, audienceKnown, newTurns, publishingTo } = options;
  if (publishingTo !== undefined) return { state: 'publishing', collectives: publishingTo };
  const readers = approvedReaders(publication);
  // No collective is said as public or private, never as a count of 0.
  const collectives = audienceKnown && readers.length > 0 ? readers.length : undefined;
  if (publication.state !== SchemaLocalPublicationState.Published) {
    if (publication.autoPublish) return { state: 'auto-publish' };
    return { state: 'not-published' };
  }
  if (publication.autoPublish) {
    return { state: 'auto-publish', collective: readers.length ? readers.map((reader) => reader.name).join(', ') : undefined };
  }
  if (newTurns !== undefined && newTurns > 0) return { state: 'new-turns', collectives, newTurns };
  return { state: 'published', collectives, visibility: visibilityOf(publication) };
}

// ---------------------------------------------------------------------------
// Who can read it
// ---------------------------------------------------------------------------

/**
 * The change of audience the reader has asked for in the popup, by collective
 * id, in the order they asked. A first publish starts with the suggested
 * collectives added; an update starts with no change, so it keeps the audience
 * the transcript has.
 */
export interface AccessDraft {
  add: string[];
  remove: string[];
}

export const NO_ACCESS_CHANGE: AccessDraft = Object.freeze({ add: [], remove: [] }) as AccessDraft;

export function initialDraft(mode: 'publish' | 'update', collectives: readonly LocalVillageCollective[]): AccessDraft {
  if (mode === 'update') return NO_ACCESS_CHANGE;
  return { add: collectives.filter((collective) => collective.suggestion).map((collective) => collective.group.id), remove: [] };
}

/**
 * Village holds every share with a curated collective for its owner's
 * approval. This restates its acceptance mode as copy and decides nothing: the
 * push result says what village did.
 */
function waitsForApproval(collective: LocalVillageCollective | undefined): boolean {
  return collective?.group.acceptance_mode === SchemaVillageCollectiveAcceptanceMode.Curated;
}

/** The collectives that can read the transcript now or wait for approval. */
export function currentReaderIds(publication: LocalPublication | null): string[] {
  if (publication?.state !== SchemaLocalPublicationState.Published) return [];
  return (publication.audience ?? [])
    .filter((member) => member.status === SchemaVillageShareStatus.Approved || member.status === SchemaVillageShareStatus.Pending)
    .map((member) => member.collectiveId);
}

/**
 * The checkboxes of "who can read it": the collectives that read the transcript
 * now or wait for approval, then the suggested ones, then the rest. The order
 * does not follow the ticks, so a row stays where it was clicked. The rows
 * follow what village holds now, whatever the popup's heading says: once the
 * transcript is published, unticking a reader takes it back.
 */
export function collectiveChoices(options: {
  publication: LocalPublication | null;
  collectives: readonly LocalVillageCollective[];
  draft: AccessDraft;
}): PublishCollectiveChoice[] {
  const { publication, collectives, draft } = options;
  const published = publication?.state === SchemaLocalPublicationState.Published;
  const byId = new Map(collectives.map((collective) => [collective.group.id, collective]));
  const held = published
    ? (publication?.audience ?? []).filter((member) => member.status === SchemaVillageShareStatus.Approved || member.status === SchemaVillageShareStatus.Pending)
    : [];
  const holds = new Set(held.map((member) => member.collectiveId));
  const offered = collectives.filter((collective) => !holds.has(collective.group.id));
  return [
    ...held.map((member): PublishCollectiveChoice => {
      const removed = draft.remove.includes(member.collectiveId);
      return {
        id: member.collectiveId,
        name: member.name,
        checked: !removed,
        members: byId.get(member.collectiveId)?.group.member_count,
        note: member.status === SchemaVillageShareStatus.Pending ? 'waits for an owner’s approval' : undefined,
        pending: removed ? 'removal' : undefined,
      };
    }),
    ...[...offered.filter((collective) => collective.suggestion), ...offered.filter((collective) => !collective.suggestion)].map((collective): PublishCollectiveChoice => {
      const checked = draft.add.includes(collective.group.id);
      return {
        id: collective.group.id,
        name: collective.group.name,
        checked,
        members: collective.group.member_count,
        note: collectiveNote(collective),
        pending: checked && published ? 'adding' : undefined,
      };
    }),
  ];
}

/** Tick a collective; ticking one pending removal keeps it instead. */
export function addToDraft(draft: AccessDraft, id: string): AccessDraft {
  if (draft.remove.includes(id)) return { ...draft, remove: draft.remove.filter((entry) => entry !== id) };
  if (draft.add.includes(id)) return draft;
  return { ...draft, add: [...draft.add, id] };
}

/**
 * Untick a collective. One that can read the transcript now is
 * marked for removal, so the push takes the transcript back from it, even when
 * the draft also asked to add it; one this publish would only add is dropped.
 */
export function removeFromDraft(draft: AccessDraft, id: string, readers: readonly string[]): AccessDraft {
  const add = draft.add.filter((entry) => entry !== id);
  if (!readers.includes(id)) return { ...draft, add };
  return { add, remove: draft.remove.includes(id) ? draft.remove : [...draft.remove, id] };
}

/** Why a collective is offered, and whether an owner approves first, as one quiet line. */
export function collectiveNote(collective: LocalVillageCollective): string | undefined {
  const link = collective.suggestion;
  const parts = [
    link && (link.reason === SchemaLocalCollectiveSuggestionReason.LinkedRepository
      ? `linked to ${link.match.replace(/^github\.com:/, '')}`
      : `github org ${link.match}`),
    waitsForApproval(collective) && 'an owner approves first',
  ].filter(Boolean);
  return parts.length > 0 ? parts.join(', ') : undefined;
}

/** An update's access change in words, as the popup's delta line. An update without one keeps its readers and says nothing. */
export function accessSummary(draft: AccessDraft, names: ReadonlyMap<string, string>): string | undefined {
  const adds = draft.add.map((id) => names.get(id)).filter((name): name is string => Boolean(name));
  const removes = draft.remove.map((id) => names.get(id)).filter((name): name is string => Boolean(name));
  if (!adds.length && !removes.length) return undefined;
  return `${adds.length ? `adds ${adds.join(', ')}` : 'adds nothing'} · ${removes.length ? `removes ${removes.join(', ')}` : 'removes nothing'}`;
}

/**
 * The collective names the popup can name by id: the reader's collectives and
 * the transcript's current audience (which may include one the reader has
 * since left).
 */
export function collectiveNames(collectives: readonly LocalVillageCollective[], publication: LocalPublication | null): Map<string, string> {
  const names = new Map<string, string>();
  for (const member of publication?.audience ?? []) names.set(member.collectiveId, member.name);
  for (const collective of collectives) names.set(collective.group.id, collective.group.name);
  return names;
}

/** An update's content change in words. */
export function changesSummary(newTurns: number): string {
  if (newTurns === 0) return 'no new turns since you published';
  return `${newTurns} new ${newTurns === 1 ? 'turn' : 'turns'} since you published`;
}

// ---------------------------------------------------------------------------
// What leaves your machine
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Publishing
// ---------------------------------------------------------------------------

/**
 * The typed push for one session, through the builder the wizard shares. It
 * names only the change the reader asked for, so an update without one keeps
 * the audience. An add the reader cannot see (a collective no longer listed) is
 * not sent, and neither is an add of a collective that already reads it.
 */
export function pushRequest(
  sessionId: string,
  redactionLevel: SelectableRedactionLevel,
  draft: AccessDraft,
  options: { listed: readonly string[]; readers: readonly string[] },
): SyncPushRequest {
  return pushRequestBody([sessionId], redactionLevel, {
    add: draft.add.filter((id) => options.listed.includes(id) && !options.readers.includes(id)),
    remove: draft.remove.filter((id) => options.readers.includes(id)),
  });
}

/** One line of a server message, for the popup's stopped line. */
export function oneLine(text: string, limit = 220): string {
  const line = text.split('\n')[0].trim().replace(/[.;:\s]+$/, '');
  return line.length > limit ? `${line.slice(0, limit - 1)}…` : line;
}

export type PublishOutcome =
  /** `detail` is the server's whole reason, for details only. */
  | { kind: 'stopped'; stoppedAt: string; detail?: string; /** The person asked for this stop. */ cancelled?: boolean }
  | {
    kind: 'done' | 'waits-approval';
    done: {
      url: string;
      collectives: string[];
      pending: string[];
      pullRequest?: { number: number; repository: string; href: string };
    };
  };

function stepSubject(step: SyncPushStepResult, names: ReadonlyMap<string, string>): string {
  const name = step.collectiveId ? names.get(step.collectiveId) ?? 'a collective' : 'a collective';
  switch (step.step) {
    case SchemaSyncPushStep.Content:
      return 'sending the content';
    case SchemaSyncPushStep.RemoveCollective:
      return `taking it back from ${name}`;
    default:
      return `sharing it with ${name}`;
  }
}

/** The step's subject, with the server's reason when it gave one a reader can use. Details hold the whole reason when the line does not. */
function stepLine(step: SyncPushStepResult, names: ReadonlyMap<string, string>): { stoppedAt: string; detail?: string } {
  const subject = stepSubject(step, names);
  const stoppedAt = stepWithReason(subject, step.reason);
  return { stoppedAt, detail: step.reason && stoppedAt !== `${subject}: ${step.reason}` ? step.reason : undefined };
}

/**
 * What the popup shows after the push answered: where it stopped and why, or
 * the village link with the collectives that read it and the ones that wait
 * for an owner's approval.
 *
 * Who can read it comes from the publication read after the push, the same
 * source as the bar, when that read is given; otherwise from the push's steps.
 * A collective the reader asked to add that village did not take (a skipped
 * or unattempted share) stops the popup on that collective with village's
 * reason, so the popup never says it published to a collective that cannot
 * read it.
 */
export function publishOutcome(options: {
  response: SyncPushResponse;
  sessionId: string;
  names: ReadonlyMap<string, string>;
  /** The audience before the push, used when no read after it is given. */
  audienceBefore: readonly LocalPublicationAudienceMember[];
  /** The audience the publication read reports after the push. */
  audienceAfter?: readonly LocalPublicationAudienceMember[];
  /** The collectives the push asked to add. */
  requestedAdds: readonly string[];
  fallbackUrl?: string;
  /** The person stopped this push. */
  cancelled?: boolean;
}): PublishOutcome {
  const { response, sessionId, names, audienceBefore, audienceAfter, requestedAdds, fallbackUrl, cancelled } = options;
  const stopped = (at: { stoppedAt: string; detail?: string }): PublishOutcome => ({ kind: 'stopped', ...at, cancelled });
  const result = response.sessions.find((session) => session.sessionId === sessionId);
  if (!result) return stopped({ stoppedAt: 'reading the answer from peasant online' });
  const steps = result.steps ?? [];
  if (result.status === SchemaSyncPushSessionStatus.Held) {
    const reason = steps.find((step) => step.step === SchemaSyncPushStep.Content)?.reason;
    return stopped({ stoppedAt: stepWithReason('waiting for this session’s ingest to finish', reason), detail: reason || undefined });
  }
  if (result.status === SchemaSyncPushSessionStatus.Error) {
    const failed = steps.find((step) => step.outcome === SchemaSyncPushStepOutcome.Failed);
    if (failed) return stopped(stepLine(failed, names));
    // Nothing failed and steps are left: the person stopped it after its content was online.
    const left = steps.filter((step) => step.outcome === SchemaSyncPushStepOutcome.NotAttempted);
    if (left.length > 0) return stopped({ stoppedAt: `publishing: it is online. not done: ${left.map((step) => stepSubject(step, names)).join(', ')}`, detail: result.error || undefined });
    return stopped({ stoppedAt: stepWithReason('publishing', result.error), detail: result.error || undefined });
  }
  const url = result.transcriptUrl ?? fallbackUrl;
  if (!url) return stopped({ stoppedAt: 'reading the transcript’s link' });

  let readers: LocalPublicationAudienceMember[];
  let pending: LocalPublicationAudienceMember[];
  if (audienceAfter) {
    readers = audienceAfter.filter((member) => member.status === SchemaVillageShareStatus.Approved);
    pending = audienceAfter.filter((member) => member.status === SchemaVillageShareStatus.Pending);
  } else {
    const removed = new Set(steps.filter((step) => step.step === SchemaSyncPushStep.RemoveCollective && step.outcome === SchemaSyncPushStepOutcome.Succeeded).map((step) => step.collectiveId));
    readers = audienceBefore.filter((member) => member.status === SchemaVillageShareStatus.Approved && !removed.has(member.collectiveId));
    pending = audienceBefore.filter((member) => member.status === SchemaVillageShareStatus.Pending && !removed.has(member.collectiveId));
    for (const step of steps) {
      if (step.step !== SchemaSyncPushStep.AddCollective || !step.collectiveId) continue;
      const member = { collectiveId: step.collectiveId, name: names.get(step.collectiveId) ?? 'a collective' };
      if (step.outcome === SchemaSyncPushStepOutcome.Succeeded && !readers.some((entry) => entry.collectiveId === member.collectiveId)) readers.push({ ...member, status: 'approved' });
      if (step.outcome === SchemaSyncPushStepOutcome.PendingApproval && !pending.some((entry) => entry.collectiveId === member.collectiveId)) pending.push({ ...member, status: 'pending' });
    }
  }
  const holds = new Set([...readers, ...pending].map((member) => member.collectiveId));
  const missed = requestedAdds.find((id) => !holds.has(id));
  if (missed) {
    const step = steps.find((entry) => entry.step === SchemaSyncPushStep.AddCollective && entry.collectiveId === missed);
    const name = names.get(missed) ?? 'a collective';
    return step ? { kind: 'stopped', ...stepLine(step, names) } : { kind: 'stopped', stoppedAt: `sharing it with ${name}` };
  }

  // A pull request is named only when exactly one waits for this repository:
  // with several, "comment /peasant attach on it" could point at the wrong one.
  const requests = result.waitingPullRequests ?? [];
  const request = requests.length === 1 ? requests[0] : undefined;
  const pullRequest = request
    ? { number: request.number, repository: `${request.owner}/${request.name}`, href: `https://github.com/${request.owner}/${request.name}/pull/${request.number}` }
    : undefined;
  const readerNames = readers.map((member) => member.name);
  const pendingNames = pending.map((member) => member.name);
  // Approved readers and pending shares stay distinct: fairtrade names a
  // pending-only result as submitted, without claiming those members can read it.
  return {
    kind: pendingNames.length ? 'waits-approval' : 'done',
    done: { url, collectives: readerNames, pending: pendingNames, ...(pullRequest ? { pullRequest } : {}) },
  };
}
