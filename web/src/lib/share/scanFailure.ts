/**
 * What a failed redaction scan means to the person publishing, as one line
 * for the publish popup's failure box and the whole reason for its details.
 *
 * Why a scan failed is a closed set, parsed once where the failure enters the
 * app (fetchRedactionScan, or the review adapter) and carried as a value from
 * there. The server members are the codes GET /api/v1/sync/redactions writes
 * when it refuses a session (internal/api/sync_redactions_refusal.go). They
 * are peasant's own, not the schema's. The client members are what this
 * browser saw for itself. Each member words its own line, so no consumer
 * matches a message or switches on a code.
 */

import { closed } from '@peasant-labs/fairtrade/closed-value';

/**
 * Text the line never carries: JSON, a web address, or the online service's
 * name. A reason with any of them waits behind details. Every other reason
 * stays in the line, on one line: a refused category or count is the what,
 * why and fix the redaction invariants keep visible.
 */
const NOT_FOR_THE_LINE = /[{}]|https?:\/\/|village|peasant online/i;

/** A reason on one line with a closing stop, or null when it cannot stand in the line. */
function oneLine(message: string): string | null {
  const reason = message.replace(/\s+/g, ' ').trim();
  if (reason === '' || NOT_FOR_THE_LINE.test(reason)) return null;
  return /[.!?]$/.test(reason) ? reason : `${reason}.`;
}

/** How a member words its line from the failure's message. */
type LineOf = (message: string) => string;

/** The line of a scan that failed for a reason no other member names: the server's own words when they can stand there. */
const failedLine: LineOf = (message) => `the scan failed. ${oneLine(message) ?? 'details say why.'}`;

/** A line that says the same whatever the message; the message stays in details. */
const fixedLine = (line: string): LineOf => () => line;

/** Only the server knows the session's size and the limit, so its message is the line. */
const tooLargeLine: LineOf = (message) => oneLine(message) ?? 'this session is too big to publish. nothing left this computer.';

const timedOutLine: LineOf = (message) => `${message}. nothing left this computer. re-scan to try again.`;

const unreachableLine: LineOf = (message) => `${message}. re-scan to try again.`;

export const ScanFailureCode = Object.freeze({
  /** The session is over the publication size limit; no re-index makes it smaller. */
  TooLargeToPublish: closed('too_large_to_publish', 'too big to publish', { line: tooLargeLine }),
  /** The stored index is one the publication reader refuses; re-indexing this session rewrites it. */
  NeedsReindex: closed('session_needs_reindex', 'needs a re-index', {
    line: fixedLine('this session needs a quick re-index on this computer before it can be published.'),
  }),
  /** The session never reached a model, and no re-index can add one. */
  NoModelReply: closed('no_model_reply', 'never reached a model', {
    line: fixedLine('this session never reached a model, so there is nothing to publish.'),
  }),
  /** The server could not prepare the review for another reason; its message names it. */
  ScanFailed: closed('scan_failed', 'scan failed', { line: failedLine }),
  /** The browser stopped waiting: the scan ran past its limit. */
  TimedOut: closed('scan_timed_out', 'ran past its limit', { line: timedOutLine }),
  /** The peasant app on this computer stopped answering during the scan. */
  Unreachable: closed('app_unreachable', 'app stopped answering', { line: unreachableLine }),
  /** Anything else: an unknown server code, or a scan answer this app refused. */
  Other: closed('other', 'other', { line: failedLine }),
} as const);

export type ScanFailureCode = (typeof ScanFailureCode)[keyof typeof ScanFailureCode];

/** Every member, in the order the fixture lists them. */
export const ALL_SCAN_FAILURE_CODES = Object.freeze([
  ScanFailureCode.TooLargeToPublish,
  ScanFailureCode.NeedsReindex,
  ScanFailureCode.NoModelReply,
  ScanFailureCode.ScanFailed,
  ScanFailureCode.TimedOut,
  ScanFailureCode.Unreachable,
  ScanFailureCode.Other,
] as const);
type MissingScanFailureCode = Exclude<ScanFailureCode, (typeof ALL_SCAN_FAILURE_CODES)[number]>;
const _allScanFailureCodes: MissingScanFailureCode extends never ? true : never = true;
void _allScanFailureCodes;

/** The members the server sends. Only these parse from a refusal's code. */
export const SERVER_SCAN_FAILURE_CODES = Object.freeze([
  ScanFailureCode.TooLargeToPublish,
  ScanFailureCode.NeedsReindex,
  ScanFailureCode.NoModelReply,
  ScanFailureCode.ScanFailed,
] as const);

const SCAN_FAILURE_BY_SERVER_CODE: Readonly<Record<string, ScanFailureCode>> = Object.freeze(
  Object.fromEntries(SERVER_SCAN_FAILURE_CODES.map((code) => [code.wire, code])),
);

/** The member a refusal's code names; a missing or unknown code is Other, never a known member. */
export function parseScanFailureCode(raw: unknown): ScanFailureCode {
  return typeof raw === 'string' && Object.hasOwn(SCAN_FAILURE_BY_SERVER_CODE, raw)
    ? SCAN_FAILURE_BY_SERVER_CODE[raw]
    : ScanFailureCode.Other;
}

export interface ScanFailure {
  readonly code: ScanFailureCode;
  /** The one line the popup's failure box shows. */
  readonly line: string;
  /** The whole reason without the transport wrapper, for the details view. */
  readonly message: string;
  /** The text as it arrived. */
  readonly detail: string;
}

function scanFailure(code: ScanFailureCode, message: string, detail: string): ScanFailure {
  return Object.freeze({ code, line: code.line(message), message, detail });
}

/** A string member of the server's `{ error, code }` envelope, when the body is one. */
function envelopeField(envelope: unknown, key: 'error' | 'code'): string | undefined {
  if (envelope === null || typeof envelope !== 'object' || !Object.hasOwn(envelope, key)) return undefined;
  const value: unknown = Reflect.get(envelope, key);
  return typeof value === 'string' ? value : undefined;
}

/** A scan the server refused: its status and body, parsed once into a member and its words. */
export function refusedScanFailure(status: number, body: string): ScanFailure {
  let envelope: unknown = null;
  try {
    envelope = JSON.parse(body);
  } catch {
    // not JSON: the message is the body itself
  }
  const message = envelopeField(envelope, 'error')?.trim() || body.trim() || 're-scan to try again.';
  return scanFailure(parseScanFailureCode(envelopeField(envelope, 'code')), message, `redaction scan failed (${status}): ${body}`);
}

/** A scan the browser stopped waiting for. */
export function timedOutScanFailure(limitMs: number): ScanFailure {
  const message = `the scan ran past its ${Math.round(limitMs / 60_000)}-minute limit and was stopped`;
  return scanFailure(ScanFailureCode.TimedOut, message, message);
}

/** A scan whose request the peasant app on this computer stopped answering. */
export function unreachableScanFailure(): ScanFailure {
  const message = 'the peasant app on this computer stopped answering during the scan';
  return scanFailure(ScanFailureCode.Unreachable, message, message);
}

/** A failure this app raised itself, such as a scan answer it refused; its message keeps the what, why and fix. */
export function otherScanFailure(message: string): ScanFailure {
  return scanFailure(ScanFailureCode.Other, message.trim() || 're-scan to try again.', message);
}

/** A scan that did not finish, carrying why as a parsed failure. */
export class RedactionScanError extends Error {
  constructor(readonly failure: ScanFailure) {
    super(failure.detail);
    this.name = 'RedactionScanError';
  }
}

/** The failure an error thrown during a scan stands for. */
export function scanFailureOf(error: unknown): ScanFailure {
  if (error instanceof RedactionScanError) return error.failure;
  return otherScanFailure(error instanceof Error ? error.message : String(error));
}

/** Why the one-session re-index stopped, as the client and the server name it. */
export type ReindexFailureCode =
  | 'ingest_running'
  | 'session_ingest_timeout'
  | 'session_not_recorded'
  | 'unreachable'
  | 'other';

const REINDEX_LINES: Record<ReindexFailureCode, string> = {
  ingest_running: 'another index update is running on this computer; try again when it finishes.',
  session_ingest_timeout: 'updating this session’s index took too long and was stopped.',
  session_not_recorded: 'this session is not recorded on this computer yet.',
  unreachable: 'the peasant app on this computer stopped answering.',
  other: 'details say why.',
};

/** Whether running the re-index again can fix it: a session not recorded here cannot be re-indexed. */
export function reindexRetryable(code: ReindexFailureCode): boolean {
  return code !== 'session_not_recorded';
}

/** Why a re-index did not finish, in one plain line. */
export function reindexReason(code: ReindexFailureCode): string {
  return REINDEX_LINES[code];
}

/** The line for a re-index that did not finish; its whole reason goes to details. */
export function reindexFailureLine(code: ReindexFailureCode): string {
  return `the re-index did not finish. ${reindexReason(code)}`;
}

/** The line for a re-index that finished while the scan still refuses the session. */
export const REINDEX_DID_NOT_REPAIR = 'the re-index ran, but the scan still refuses this session. details say why.';
