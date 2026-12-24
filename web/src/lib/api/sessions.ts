import { zSessionsPayload, type SessionSummary } from '@peasant-labs/schema';
import { decodeLocalAnswer, localRefusal, readLocalAnswer } from './validated-local';

const SESSIONS_PATH = '/api/v1/sessions';

/** Every session the app lists, read once. A page that must follow changes subscribes to the sessions topic instead. */
export async function fetchSessions(signal?: AbortSignal): Promise<SessionSummary[]> {
  const answer = await readLocalAnswer(SESSIONS_PATH, { signal });
  if (!answer.ok) throw localRefusal(SESSIONS_PATH, answer);
  return decodeLocalAnswer(SESSIONS_PATH, answer, zSessionsPayload).sessions ?? [];
}
