import { zSessionsPayload, type SessionSummary } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { decodeLocalAnswer, localRefusal, readLocalAnswer } from './validated-local';

/** Every session the app lists, read once. A page that must follow changes subscribes to the sessions topic instead. */
export async function fetchSessions(signal?: AbortSignal): Promise<SessionSummary[]> {
  const path = LocalRoute.ListSessions.path();
  const answer = await readLocalAnswer(path, { signal });
  if (!answer.ok) throw localRefusal(path, answer);
  return decodeLocalAnswer(path, answer, zSessionsPayload).sessions ?? [];
}
