import {
  zLocalOwnerClaimResult,
  zLocalOwnerStatus,
  type LocalOwnerClaimResult,
  type LocalOwnerStatus,
} from '@peasant-labs/schema';
import { getApiBaseUrl } from './base';
import { SettingsRequestError } from './settings';

/**
 * The local owner and claim calls the web claim controls make: read the owner
 * status, claim the local artifacts for the signed-in account, and decline the
 * one-time prompt. Every answer is checked against the Local API contract
 * before the page uses it; an answer that breaks it is an error, never a guess.
 */

const NO_DETAIL = 'the server gave no reason; retry, then check the peasant server log.';

/** The reason a refused request names: an `{error}` envelope or the raw text. */
function reasonOf(body: string): string {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    return body.trim() || NO_DETAIL;
  }
  if (parsed && typeof parsed === 'object' && typeof (parsed as { error?: unknown }).error === 'string') {
    const text = ((parsed as { error: string }).error).trim();
    if (text) return text;
  }
  return body.trim() || NO_DETAIL;
}

async function call<T>(path: string, parse: (body: unknown) => T, init?: RequestInit): Promise<T> {
  let response: Response;
  try {
    response = await fetch(`${getApiBaseUrl()}${path}`, {
      ...init,
      headers: init?.body ? { 'Content-Type': 'application/json' } : undefined,
    });
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    throw new SettingsRequestError(path, 0, `peasant did not answer (${detail}). check that peasant is running, then retry.`);
  }
  const text = await response.text();
  if (!response.ok) throw new SettingsRequestError(path, response.status, reasonOf(text));
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    throw new SettingsRequestError(path, response.status, `peasant answered ${path} with something that is not JSON. retry; if it repeats, report it.`);
  }
  try {
    return parse(body);
  } catch (error) {
    throw new SettingsRequestError(
      path,
      response.status,
      `peasant's answer to ${path} breaks the Local API contract, so it is not shown: ${error instanceof Error ? error.message : String(error)}.`,
    );
  }
}

/** GET /api/v1/local-owner: the owner, the claim log, the prompt, the counts. */
export function fetchLocalOwnerStatus(before?: string): Promise<LocalOwnerStatus> {
  const suffix = before ? `?before=${encodeURIComponent(before)}` : '';
  return call(`${LOCAL_OWNER_STATUS_PATH}${suffix}`, (body) => {
    const parsed = zLocalOwnerStatus.safeParse(body);
    if (!parsed.success) throw new Error(parsed.error.issues[0]?.message ?? 'unknown shape');
    return parsed.data;
  });
}

/** POST /api/v1/local-owner/claim: claim for the signed-in account. */
export function claimLocalArtifacts(all: boolean): Promise<LocalOwnerClaimResult> {
  return call(LOCAL_OWNER_CLAIM_PATH, (body) => {
    const parsed = zLocalOwnerClaimResult.safeParse(body);
    if (!parsed.success) throw new Error(parsed.error.issues[0]?.message ?? 'unknown shape');
    return parsed.data;
  }, {
    method: 'POST',
    body: JSON.stringify({ all } satisfies { all: boolean }),
  });
}

/** POST /api/v1/local-owner/decline: record "not now" for this account scope. */
export function declineLocalOwnerPrompt(): Promise<LocalOwnerStatus> {
  return call(LOCAL_OWNER_DECLINE_PATH, (body) => {
    const parsed = zLocalOwnerStatus.safeParse(body);
    if (!parsed.success) throw new Error(parsed.error.issues[0]?.message ?? 'unknown shape');
    return parsed.data;
  }, {
    method: 'POST',
    body: JSON.stringify({}),
  });
}

export const LOCAL_OWNER_STATUS_PATH = '/api/v1/local-owner';
export const LOCAL_OWNER_CLAIM_PATH = '/api/v1/local-owner/claim';
export const LOCAL_OWNER_DECLINE_PATH = '/api/v1/local-owner/decline';
