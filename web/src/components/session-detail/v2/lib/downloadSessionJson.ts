import { LocalRoute } from '@peasant-labs/schema/local-api';
import { getApiBaseUrl } from '@/lib/api/base';

/**
 * The reader state a download belongs to. A file is saved only while its
 * epoch is current: the page has not moved to another session or another
 * revision of this one, and the page is still mounted.
 */
export interface SessionDownloadEpoch {
  signal: AbortSignal;
  isCurrent(): boolean;
}

export const SessionDownloadErrorCode = Object.freeze({
  HttpError: 'http_error',
  NetworkError: 'network_error',
  InvalidPayload: 'invalid_payload',
  RevisionChanged: 'revision_changed',
} as const);

export type SessionDownloadErrorCode =
  (typeof SessionDownloadErrorCode)[keyof typeof SessionDownloadErrorCode];

export class SessionDownloadError extends Error {
  readonly code: SessionDownloadErrorCode;
  readonly status?: number;

  constructor(code: SessionDownloadErrorCode, message: string, status?: number) {
    super(message);
    this.name = 'SessionDownloadError';
    this.code = code;
    this.status = status;
  }
}

export interface SessionDownloadRequest {
  sessionId: string;
  /** The store revision currently displayed; if the lossless payload carries a different revision, fail closed. */
  expectedRevision?: string;
  /** Injectable fetch for tests. */
  fetchImpl?: typeof fetch;
  /** Injectable API base URL for tests. */
  apiBaseUrl?: string;
  /** Injectable file saver for tests. */
  saveFile?: (file: SessionJsonFile) => void;
}

export interface SessionJsonFile {
  name: string;
  type: string;
  text: string;
}

export type SessionDownloadResult =
  | { status: 'saved'; fileName: string; bytes: number }
  | { status: 'aborted' };

export function sessionJsonFileName(sessionId: string): string {
  return `${sessionId}.json`;
}

/** Hands the JSON file to the browser as a download, then releases the object URL. */
export function saveSessionJsonFile(file: SessionJsonFile): void {
  const blob = new Blob([file.text], { type: `${file.type};charset=utf-8` });
  const href = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = href;
  link.download = file.name;
  link.rel = 'noopener';
  document.body.appendChild(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(href), 1000);
}

/** What a whole-session read needs; a download adds the revision and the saver. */
export type WholeSessionRequest = Pick<SessionDownloadRequest, 'sessionId' | 'fetchImpl' | 'apiBaseUrl'>;

export type WholeSessionRead =
  | { status: 'read'; text: string; payload: object }
  | { status: 'aborted' };

/**
 * Reads the lossless `GET /api/v1/sessions/{id}` payload: every turn, the
 * earlier history, and the retained raw records. Only a reader's own action
 * starts it, because a long session is many megabytes.
 */
export async function readWholeSession(
  request: WholeSessionRequest,
  epoch: SessionDownloadEpoch,
): Promise<WholeSessionRead> {
  if (epoch.signal.aborted || !epoch.isCurrent()) {
    return { status: 'aborted' };
  }

  const base = request.apiBaseUrl ?? getApiBaseUrl();
  const path = LocalRoute.GetSession.path({ id: request.sessionId });
  const doFetch: typeof fetch = request.fetchImpl ?? ((input, init) => fetch(input, init));

  let response: Response;
  try {
    response = await doFetch(`${base}${path}`, {
      method: LocalRoute.GetSession.method,
      cache: 'no-store',
      signal: epoch.signal,
    });
  } catch (error) {
    if (epoch.signal.aborted || !epoch.isCurrent()) {
      return { status: 'aborted' };
    }
    throw new SessionDownloadError(
      SessionDownloadErrorCode.NetworkError,
      error instanceof Error && error.message
        ? `could not download session json: ${error.message}`
        : 'could not reach the local server to download session json; check that peasant web is running and try again.',
    );
  }

  if (!response.ok) {
    if (epoch.signal.aborted || !epoch.isCurrent()) {
      return { status: 'aborted' };
    }
    throw new SessionDownloadError(
      SessionDownloadErrorCode.HttpError,
      `could not download session json (status ${response.status}); try again.`,
      response.status,
    );
  }

  let text: string;
  try {
    text = await response.text();
  } catch (error) {
    if (epoch.signal.aborted || !epoch.isCurrent()) {
      return { status: 'aborted' };
    }
    throw new SessionDownloadError(
      SessionDownloadErrorCode.NetworkError,
      error instanceof Error && error.message
        ? `could not read session json: ${error.message}`
        : 'interrupted while reading session json; try again.',
    );
  }

  if (epoch.signal.aborted || !epoch.isCurrent()) {
    return { status: 'aborted' };
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    throw new SessionDownloadError(
      SessionDownloadErrorCode.InvalidPayload,
      'the server returned unreadable session json; reload the page and try again.',
    );
  }

  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    throw new SessionDownloadError(
      SessionDownloadErrorCode.InvalidPayload,
      'the server returned an unexpected session json shape; reload the page and try again.',
    );
  }

  return { status: 'read', text, payload: parsed };
}

/**
 * Reads the whole session on the reader's click, verifies revision consistency
 * against the mounted reader epoch, and saves `<session-id>.json`. Never
 * mutates or drops fields from the server JSON (all turns, earlierHistory,
 * retainedUnknown, and childSessions stay verbatim).
 */
export async function downloadSessionJson(
  request: SessionDownloadRequest,
  epoch: SessionDownloadEpoch,
): Promise<SessionDownloadResult> {
  const read = await readWholeSession(request, epoch);
  if (read.status === 'aborted') return read;
  const { text, payload: parsed } = read;

  const fetchedRevision = typeof (parsed as { revision?: unknown }).revision === 'string'
    ? (parsed as { revision: string }).revision
    : '';
  const expectedRevision = request.expectedRevision ?? '';
  if (expectedRevision !== '' && fetchedRevision !== '' && fetchedRevision !== expectedRevision) {
    throw new SessionDownloadError(
      SessionDownloadErrorCode.RevisionChanged,
      'this session changed while downloading; reload the page and try again.',
    );
  }

  if (epoch.signal.aborted || !epoch.isCurrent()) {
    return { status: 'aborted' };
  }

  const fileName = sessionJsonFileName(request.sessionId);
  const fileText = text.endsWith('\n') ? text : `${text}\n`;
  const save = request.saveFile ?? saveSessionJsonFile;
  save({
    name: fileName,
    type: 'application/json',
    text: fileText,
  });

  return {
    status: 'saved',
    fileName,
    bytes: new TextEncoder().encode(fileText).length,
  };
}
