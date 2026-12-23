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
import type { PublishAccessItem as AccessItem, PublishState } from '@/lib/ft-ui';
import { pushRequestBody } from '@/lib/share/push';
import { stepWithReason } from '@/lib/share/publishFailure';
import type { SelectableRedactionLevel } from '@/lib/share/redactions';
export { reviewMatches } from '@/lib/share/reviewMatches';
export type { ReviewMatch } from '@/lib/share/reviewMatches';

export type { AccessItem };

/** One suggestion in the collective picker. */
export interface PickerSuggestion {
  id: string;
  name: string;
  members?: number;
  note?: string;
}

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
  if (options.totalSegments <= 0 || options.loadedSegments < options.totalSegments) {
    return {
      comparable: false,
      reason: `loaded ${options.loadedSegments} of ${options.totalSegments} segments; new turns are not compared until the rest of the transcript is loaded`,
    };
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
  // No collective is not "nobody": a transcript published without one can
  // still be public, which this read does not report, so the count is left
  // out rather than shown as 0.
  const collectives = audienceKnown && readers.length > 0 ? readers.length : undefined;
  if (publication.state !== SchemaLocalPublicationState.Published) {
    if (publication.autoPublish) return { state: 'auto-publish' };
    return { state: 'not-published' };
  }
  if (publication.autoPublish) {
    return { state: 'auto-publish', collective: readers.length ? readers.map((reader) => reader.name).join(', ') : undefined };
  }
  if (newTurns !== undefined && newTurns > 0) return { state: 'new-turns', collectives, newTurns };
  return { state: 'published', collectives };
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

/** The server's suggestion reason, in words. The server compared the remotes. */
export function suggestionNote(collective: LocalVillageCollective): string | undefined {
  const suggestion = collective.suggestion;
  if (!suggestion) return undefined;
  if (suggestion.reason === SchemaLocalCollectiveSuggestionReason.LinkedRepository) {
    return `suggested · repo ${suggestion.match.replace(/^github\.com:/, '')} is linked`;
  }
  return `suggested · github org ${suggestion.match}`;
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
 * The rows of "who can read it" after this publish. They follow what village
 * holds now, whatever the popup's heading says: once the transcript is
 * published (an update, or a first publish that stopped after village took it)
 * its readers are listed, so removing one takes it back.
 */
export function accessItems(options: {
  publication: LocalPublication | null;
  collectives: readonly LocalVillageCollective[];
  draft: AccessDraft;
}): AccessItem[] {
  const { publication, collectives, draft } = options;
  const published = publication?.state === SchemaLocalPublicationState.Published;
  const byId = new Map(collectives.map((collective) => [collective.group.id, collective]));
  const items: AccessItem[] = [];
  if (published) {
    for (const member of publication?.audience ?? []) {
      if (member.status !== SchemaVillageShareStatus.Approved && member.status !== SchemaVillageShareStatus.Pending) continue;
      const collective = byId.get(member.collectiveId);
      items.push({
        id: member.collectiveId,
        name: member.name,
        members: collective?.group.member_count,
        pending: draft.remove.includes(member.collectiveId) ? 'removal' : member.status === SchemaVillageShareStatus.Pending ? 'approval' : undefined,
      });
    }
  }
  for (const id of draft.add) {
    if (items.some((item) => item.id === id)) continue;
    const collective = byId.get(id);
    if (!collective) continue;
    items.push({
      id,
      name: collective.group.name,
      members: collective.group.member_count,
      note: suggestionNote(collective),
      pending: waitsForApproval(collective) ? 'approval' : published ? 'adding' : undefined,
    });
  }
  return items;
}

/** Add a collective to the draft; re-adding one pending removal keeps it instead. */
export function addToDraft(draft: AccessDraft, id: string): AccessDraft {
  if (draft.remove.includes(id)) return { ...draft, remove: draft.remove.filter((entry) => entry !== id) };
  if (draft.add.includes(id)) return draft;
  return { ...draft, add: [...draft.add, id] };
}

/**
 * Remove a collective from the draft. One that can read the transcript now is
 * marked for removal, so the push takes the transcript back from it, even when
 * the draft also asked to add it; one this publish would only add is dropped.
 */
export function removeFromDraft(draft: AccessDraft, id: string, readers: readonly string[]): AccessDraft {
  const add = draft.add.filter((entry) => entry !== id);
  if (!readers.includes(id)) return { ...draft, add };
  return { add, remove: draft.remove.includes(id) ? draft.remove : [...draft.remove, id] };
}

/** Keep a collective pending removal. */
export function restoreInDraft(draft: AccessDraft, id: string): AccessDraft {
  return { ...draft, remove: draft.remove.filter((entry) => entry !== id) };
}

/** The picker's rows: the collectives not already listed, matching the query. */
export function pickerSuggestions(collectives: readonly LocalVillageCollective[], listed: readonly AccessItem[], query: string): PickerSuggestion[] {
  const needle = query.trim().toLowerCase();
  return collectives
    .filter((collective) => !listed.some((item) => item.id === collective.group.id))
    .filter((collective) => !needle
      || collective.group.name.toLowerCase().includes(needle)
      || (collective.group.linked_github_org ?? '').toLowerCase().includes(needle))
    .map((collective) => ({
      id: collective.group.id,
      name: collective.group.name,
      members: collective.group.member_count,
      note: suggestionNote(collective) ?? (waitsForApproval(collective) ? 'curated · waits for the owner’s approval' : undefined),
    }));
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

/** An update's access change in words, as the popup's delta line. */
export function accessSummary(draft: AccessDraft, names: ReadonlyMap<string, string>): string {
  const adds = draft.add.map((id) => names.get(id)).filter((name): name is string => Boolean(name));
  const removes = draft.remove.map((id) => names.get(id)).filter((name): name is string => Boolean(name));
  if (!adds.length && !removes.length) return 'leave access as it is and update just sends the new turns.';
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
  | { kind: 'stopped'; stoppedAt: string; detail?: string }
  | {
    kind: 'done' | 'waits-approval';
    done: {
      url: string;
      collectives: string[];
      pending: string[];
      pullRequest?: { number: number; branch: string; href: string };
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

/** The step's subject, with the server's reason when it gave one a reader can use; the whole reason for details. */
function stepLine(step: SyncPushStepResult, names: ReadonlyMap<string, string>): { stoppedAt: string; detail?: string } {
  return { stoppedAt: stepWithReason(stepSubject(step, names), step.reason), detail: step.reason || undefined };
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
}): PublishOutcome {
  const { response, sessionId, names, audienceBefore, audienceAfter, requestedAdds, fallbackUrl } = options;
  const result = response.sessions.find((session) => session.sessionId === sessionId);
  if (!result) return { kind: 'stopped', stoppedAt: 'reading the answer from peasant online' };
  const steps = result.steps ?? [];
  if (result.status === SchemaSyncPushSessionStatus.Held) {
    const reason = steps.find((step) => step.step === SchemaSyncPushStep.Content)?.reason;
    return { kind: 'stopped', stoppedAt: stepWithReason('waiting for this session’s ingest to finish', reason), detail: reason || undefined };
  }
  if (result.status === SchemaSyncPushSessionStatus.Error) {
    const failed = steps.find((step) => step.outcome === SchemaSyncPushStepOutcome.Failed);
    if (failed) return { kind: 'stopped', ...stepLine(failed, names) };
    return { kind: 'stopped', stoppedAt: stepWithReason('publishing', result.error), detail: result.error || undefined };
  }
  const url = result.transcriptUrl ?? fallbackUrl;
  if (!url) return { kind: 'stopped', stoppedAt: 'reading the transcript’s link' };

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
  // fairtrade names the place a pull request is open as its `branch`; the push
  // reports the repository, not the branch, so the repository is named.
  const pullRequest = request
    ? { number: request.number, branch: `${request.owner}/${request.name}`, href: `https://github.com/${request.owner}/${request.name}/pull/${request.number}` }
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
