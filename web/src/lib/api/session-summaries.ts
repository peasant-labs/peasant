import { LocalRoute } from '@peasant-labs/schema/local-api';
import { zSessionsPayload, type SessionSummary } from '@peasant-labs/schema';
import { decodeLocalAnswer, localRefusal, readLocalAnswer } from './validated-local';

export type { SessionSummary } from '@peasant-labs/schema';

/**
 * The named sessions, whatever the saved selection lists: the caller already
 * holds the ids. An id that names no stored session is left out of the answer.
 */
export async function fetchSessionSummaries(ids: readonly string[]): Promise<SessionSummary[]> {
  const { method, path } = LocalRoute.GetSessionSummariesByID;
  const query = new URLSearchParams({ ids: ids.join(',') });
  const answer = await readLocalAnswer(`${path()}?${query}`, { method });
  if (!answer.ok) throw localRefusal(path(), answer);
  return decodeLocalAnswer(path(), answer, zSessionsPayload).sessions ?? [];
}
