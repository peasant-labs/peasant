/**
 * The Local API reads and stops the publishes that run in the peasant server:
 *
 *   GET    /api/v1/sync/jobs               what runs now
 *   DELETE /api/v1/sync/jobs/{sessionId}   stop one, answered once it has ended
 *
 * A publish belongs to the server, not to the page that asked for it, so any
 * page can list and stop it. How a finished one ended is read from the
 * publication state.
 */
import { isSyncJobErrorCode, SyncJobErrorCode, zSyncJobsResponse, type SyncJob } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { decodeLocalAnswer, localRefusal, readLocalAnswer, type LocalAnswer } from './validated-local';

export async function fetchSyncJobs(): Promise<SyncJob[]> {
  const path = LocalRoute.ListSyncJobs.path();
  const answer = await readLocalAnswer(path);
  if (!answer.ok) throw localRefusal(path, answer);
  return decodeLocalAnswer(path, answer, zSyncJobsResponse).jobs;
}

function refusalCode(answer: LocalAnswer): SyncJobErrorCode | null {
  const code = answer.body && typeof answer.body === 'object' && 'code' in answer.body ? answer.body.code : null;
  return isSyncJobErrorCode(code) ? code : null;
}

/** Stop a session's publish, once it has ended. False when nothing ran for the session. */
export async function stopSyncJob(sessionId: string): Promise<boolean> {
  const path = LocalRoute.CancelSyncJob.path({ sessionId });
  const answer = await readLocalAnswer(path, { method: LocalRoute.CancelSyncJob.method });
  if (answer.ok) return true;
  if (refusalCode(answer) === SyncJobErrorCode.NotFound) return false;
  throw localRefusal(path, answer);
}
