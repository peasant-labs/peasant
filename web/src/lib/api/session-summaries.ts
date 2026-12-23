import { LocalRoute } from '@peasant-labs/schema/local-api';
import type { SessionSummary, SessionsPayload } from '@peasant-labs/schema';
import { getApiBaseUrl } from './base';

export type { SessionSummary } from '@peasant-labs/schema';

/**
 * The named sessions, whatever the saved selection lists: the caller already
 * holds the ids. An id that names no stored session is left out of the answer.
 */
export async function fetchSessionSummaries(ids: readonly string[]): Promise<SessionSummary[]> {
  const { method, path } = LocalRoute.GetSessionSummariesByID;
  const query = new URLSearchParams({ ids: ids.join(',') });
  const response = await fetch(`${getApiBaseUrl()}${path()}?${query}`, { method });
  if (!response.ok) throw new Error(`${method} ${path()} failed (${response.status})`);
  return ((await response.json()) as SessionsPayload).sessions ?? [];
}
