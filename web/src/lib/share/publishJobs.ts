import {
  LocalPublicationState,
  SyncJobStep,
  type LocalPublication,
  type SyncJob,
  type SyncJobBytes,
} from '@peasant-labs/schema';
import { PublishStepState } from '@peasant-labs/fairtrade/ui';
import { PublishJobState, type PublishStep } from '@/lib/ft-ui';

/** What the list of running publishes says about one of them. */
export interface PublishJobView {
  state: PublishJobState;
  line: string;
  progress?: { done: number; total: number };
}

const MIB = 1024 * 1024;

function mib(bytes: bigint): string {
  const value = Number(bytes) / MIB;
  return value >= 10 || Number.isInteger(value) ? String(Math.round(value)) : value.toFixed(1);
}

/** "36 of 72 MiB", or undefined for a job too small to count in MiB. */
export function sizeSoFar(bytes: SyncJobBytes): string | undefined {
  return Number(bytes.total) >= MIB / 10 ? `${mib(bytes.done)} of ${mib(bytes.total)} MiB` : undefined;
}

const STEP_LINES: Record<SyncJobStep, (job: SyncJob) => string> = {
  [SyncJobStep.Checking]: () => 'checking for secrets and personal details',
  [SyncJobStep.Waiting]: () => 'waits for the sessions before it',
  [SyncJobStep.Preparing]: () => 'redacting on this computer',
  [SyncJobStep.Uploading]: ({ bytes }) => ['uploading', bytes && sizeSoFar(bytes)].filter(Boolean).join(', '),
  [SyncJobStep.Confirming]: () => 'sent, waiting for peasant online',
  [SyncJobStep.Sharing]: ({ collectives }) => {
    const added = collectives?.add?.length ?? 0;
    return added > 0 ? `online, sharing with ${added} ${added === 1 ? 'collective' : 'collectives'}` : 'online, changing who can read it';
  },
};

/** Where a running publish is. */
export function runningView(job: SyncJob): PublishJobView {
  return {
    state: PublishJobState.Active,
    line: STEP_LINES[job.step](job),
    ...(job.bytes ? { progress: { done: Number(job.bytes.done), total: Number(job.bytes.total) } } : {}),
  };
}

export interface PublishProgress {
  /** The publish as the server lists it. Undefined before it is listed and after it answered. */
  job: SyncJob | undefined;
  /** The server answered the publish; only the page's own follow-up is left. */
  answered: boolean;
  /** How many matches the check hid, when this page holds the check. */
  hidden: number | undefined;
  /** The audience change, by collective name. */
  adds: readonly string[];
  removes: readonly string[];
  /** Automatic publishing is set up after the publish. */
  automatic: boolean;
  /** The time left, when it was measured. */
  left?: string;
  /** A cancel that did not work, and why. */
  refused?: string;
}

const list = new Intl.ListFormat('en', { style: 'long', type: 'conjunction' });

const SENT_LABELS: Partial<Record<SyncJobStep, string>> = {
  [SyncJobStep.Waiting]: 'waiting for the publish before it',
  [SyncJobStep.Preparing]: 'redacting on this computer',
  [SyncJobStep.Uploading]: 'uploading',
  [SyncJobStep.Confirming]: 'sent, waiting for peasant online',
};

/**
 * The steps of one publish, for its popup. The check is always done: nothing is
 * published before it passed. Only measured bytes draw a bar.
 */
export function publishSteps({ job, answered, hidden, adds, removes, automatic, left, refused }: PublishProgress): PublishStep[] {
  const sharing = job?.step === SyncJobStep.Sharing;
  const at = answered ? 3 : sharing ? 2 : 1;
  const stateAt = (index: number) => (index < at ? PublishStepState.Done : index === at ? PublishStepState.Active : PublishStepState.Waiting);
  const bytes = at === 1 ? job?.bytes : undefined;
  const size = bytes && sizeSoFar(bytes);
  const parts = bytes?.part && bytes.part < bytes.total
    ? { now: Math.min(Number(bytes.done / bytes.part) + 1, Math.ceil(Number(bytes.total) / Number(bytes.part))), all: Math.ceil(Number(bytes.total) / Number(bytes.part)) }
    : undefined;
  const start = refused ? `it was not cancelled. ${refused}` : size;
  const facts = { ...(start ? { start } : {}), ...(size && left ? { end: left } : {}) };
  const readers = [adds.length > 0 && `share with ${list.format(adds)}`, removes.length > 0 && `take it back from ${list.format(removes)}`].filter(Boolean).join(', ');
  return [
    { id: 'check', label: hidden === undefined ? 'privacy check' : `privacy check, ${hidden === 0 ? 'nothing to hide' : `${hidden} ${hidden === 1 ? 'match' : 'matches'} hidden`}`, state: stateAt(0) },
    {
      id: 'send',
      label: at > 1 ? 'sent to peasant online' : parts ? 'uploading in parts' : (job && SENT_LABELS[job.step]) ?? 'sending to peasant online',
      state: stateAt(1),
      ...(parts ? { aside: `part ${parts.now} of ${parts.all}` } : {}),
      ...(bytes && size ? { progress: { done: Number(bytes.done), total: Number(bytes.total), ...(parts ? { segments: parts.all } : {}) } } : {}),
      ...(facts.start ? { facts } : {}),
    },
    ...(readers ? [{ id: 'share', label: readers, state: stateAt(2) }] : []),
    ...(automatic ? [{ id: 'automatic', label: 'set up automatic publishing', state: stateAt(3) }] : []),
  ];
}

export interface EndedJob {
  /** The publish as it was last seen running. */
  job: SyncJob;
  /** The session's publication when its publish was first seen, or null when it could not be read. */
  before: LocalPublication | null;
  /** The same read once the publish was gone. */
  after: LocalPublication | null;
  /** Cancel was pressed on this page. */
  cancelled: boolean;
}

/**
 * How a publish that is no longer running ended, from the publication state
 * alone: the page that asked for it may be gone, and a cancel can come after
 * the transcript is already online.
 */
export function endedView({ job, before, after, cancelled }: EndedJob): PublishJobView {
  if (!after) return { state: PublishJobState.Failed, line: 'peasant did not say how it ended. open it to see.' };
  const online = after.state === LocalPublicationState.Published;
  // A publish that reached its audience change had its transcript online already.
  const accepted = online && (job.step === SyncJobStep.Sharing || after.publishedAt !== before?.publishedAt);
  const attempt = after.lastAttempt;
  const failed = attempt !== undefined && (before
    ? attempt.attemptedAt !== before.lastAttempt?.attemptedAt
    : !after.publishedAt || Date.parse(attempt.attemptedAt) > Date.parse(after.publishedAt));
  if (cancelled) {
    if (accepted) return { state: PublishJobState.Done, line: job.collectives ? 'it was online before the cancel. check who can read it.' : 'it was online before the cancel.' };
    if (failed) return { state: PublishJobState.Stopped, line: 'cancelled after it was sent. it may be online.' };
    return { state: PublishJobState.Stopped, line: online ? 'cancelled. what is online did not change.' : 'cancelled. it is not online.' };
  }
  if (failed) return { state: PublishJobState.Failed, line: attempt.message };
  if (online) return { state: PublishJobState.Done, line: 'published' };
  return { state: PublishJobState.Stopped, line: 'it stopped. it is not online.' };
}
