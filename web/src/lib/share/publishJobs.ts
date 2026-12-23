import {
  LocalPublicationState,
  SyncJobStep,
  type LocalPublication,
  type SyncJob,
} from '@peasant-labs/schema';
import { PublishJobState } from '@/lib/ft-ui';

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

const STEP_LINES: Record<SyncJobStep, (job: SyncJob) => string> = {
  [SyncJobStep.Checking]: () => 'checking for secrets and personal details',
  [SyncJobStep.Waiting]: () => 'waits for the sessions before it',
  [SyncJobStep.Preparing]: () => 'redacting on this computer',
  [SyncJobStep.Uploading]: ({ bytes }) => (bytes && Number(bytes.total) >= MIB / 10 ? `uploading, ${mib(bytes.done)} of ${mib(bytes.total)} MiB` : 'uploading'),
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
