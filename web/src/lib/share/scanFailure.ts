/**
 * What a failed redaction scan means to the person publishing, as one line
 * for the publish popup's failure box and the whole reason for its details.
 *
 * Why a scan failed is a closed set, parsed once where the failure enters the
 * app (fetchRedactionScan, or the review adapter) and carried as a value from
 * there. The server members are the schema's SyncRedactionsErrorCode set, the
 * codes GET /api/v1/sync/redactions refuses a session with: each takes its wire
 * value from the schema, and the checks below hold the two sets equal. The
 * client members are what this browser saw for itself. Each member words its
 * own line, so no consumer matches a message or switches on a code.
 */

import { closed } from '@peasant-labs/fairtrade/closed-value';
import { SyncRedactionsErrorCode } from '@peasant-labs/schema';
import type { components } from '@peasant-labs/schema/local-api';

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

/** A member's line, and whether it already says the whole reason, so nothing waits behind details. */
interface Worded {
  readonly line: string;
  readonly saysAll: boolean;
}

/** How a member words its line from the failure's message, which is '' when the failure came with no words. */
type LineOf = (message: string) => Worded;

/** The line of a scan that failed for a reason no other member names: the server's own words when they can stand there. */
const failedLine: LineOf = (message) => {
  if (message === '') return { line: 'the scan failed. re-scan to try again.', saysAll: true };
  const reason = oneLine(message);
  return reason === null
    ? { line: 'the scan failed. details say why.', saysAll: false }
    : { line: `the scan failed. ${reason}`, saysAll: true };
};

/** A line that says the same whatever the message; a message waits behind details. */
const fixedLine = (line: string): LineOf => (message) => ({ line, saysAll: message === '' });

/** Only the server knows the session's size and the limit, so its message is the line when it can stand there. */
const tooLargeLine: LineOf = (message) => {
  const reason = oneLine(message);
  return reason === null
    ? { line: 'this session is too big to publish. nothing left this computer.', saysAll: message === '' }
    : { line: reason, saysAll: true };
};

/** The browser's own failures say the whole reason and how to retry. */
const timedOutLine: LineOf = (message) => ({ line: `${message}. nothing left this computer. re-scan to try again.`, saysAll: true });

const unreachableLine: LineOf = (message) => ({ line: `${message}. re-scan to try again.`, saysAll: true });

/**
 * Each member carries how it words its line, and whether scanning the same
 * session again can change the answer: the popup offers re-scan only then.
 */
export const ScanFailureCode = Object.freeze({
  /** The store does not hold the session, such as one removed while it was shown; indexing its source again brings it back. */
  SessionNotFound: closed(SyncRedactionsErrorCode.SessionNotFound, 'no longer on this computer', {
    line: fixedLine('this session is no longer on this computer, so there is nothing to publish.'),
    retryable: true,
  }),
  /** The session is over the publication size limit; no re-index or re-scan makes it smaller. */
  TooLargeToPublish: closed(SyncRedactionsErrorCode.TooLargeToPublish, 'too big to publish', { line: tooLargeLine, retryable: false }),
  /** The stored index is one the publication reader refuses; re-indexing this session rewrites it. */
  NeedsReindex: closed(SyncRedactionsErrorCode.NeedsReindex, 'needs a re-index', {
    line: fixedLine('this session needs a quick re-index on this computer before it can be published.'),
    retryable: true,
  }),
  /** The session has not reached a model yet; re-indexing alone cannot add one, but a later reply can. */
  NoModelReply: closed(SyncRedactionsErrorCode.NoModelReply, 'no model reply yet', {
    line: fixedLine('this session has not reached a model yet, so there is nothing to publish.'),
    retryable: true,
  }),
  /** The server could not prepare the review for another reason; its message names it. */
  ScanFailed: closed(SyncRedactionsErrorCode.ScanFailed, 'scan failed', { line: failedLine, retryable: true }),
  /** The browser stopped waiting: the scan ran past its limit. */
  TimedOut: closed('scan_timed_out', 'ran past its limit', { line: timedOutLine, retryable: true }),
  /** The peasant app on this computer stopped answering during the scan. */
  Unreachable: closed('app_unreachable', 'app stopped answering', { line: unreachableLine, retryable: true }),
  /** Anything else: an unknown server code, or a scan answer this app refused. */
  Other: closed('other', 'other', { line: failedLine, retryable: true }),
} as const);

export type ScanFailureCode = (typeof ScanFailureCode)[keyof typeof ScanFailureCode];

/** Every member: the schema's codes in the schema's order, then the members only the browser names, in the fixture's clientMembers order. */
export const ALL_SCAN_FAILURE_CODES = Object.freeze([
  ScanFailureCode.SessionNotFound,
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
  ScanFailureCode.SessionNotFound,
  ScanFailureCode.TooLargeToPublish,
  ScanFailureCode.NeedsReindex,
  ScanFailureCode.NoModelReply,
  ScanFailureCode.ScanFailed,
] as const);

/** Drift both ways: every schema code has a server member, and every server member's wire is a schema code. */
type ServerScanFailureWire = (typeof SERVER_SCAN_FAILURE_CODES)[number]['wire'];
type SchemaCodeWithoutMember = Exclude<SyncRedactionsErrorCode, ServerScanFailureWire>;
type MemberOutsideSchema = Exclude<ServerScanFailureWire, SyncRedactionsErrorCode>;
const _coversSchema: SchemaCodeWithoutMember extends never ? true : never = true;
const _legalInSchema: MemberOutsideSchema extends never ? true : never = true;
void _coversSchema;
void _legalInSchema;

const SCAN_FAILURE_BY_SERVER_CODE: Readonly<Record<string, ScanFailureCode>> = Object.freeze(
  Object.fromEntries(SERVER_SCAN_FAILURE_CODES.map((code) => [code.wire, code])),
);

/** The member a refusal's code names; a missing or unknown code is Other, never a known member. */
export function parseScanFailureCode(raw: unknown): ScanFailureCode {
  return typeof raw === 'string' && Object.hasOwn(SCAN_FAILURE_BY_SERVER_CODE, raw)
    ? SCAN_FAILURE_BY_SERVER_CODE[raw]
    : ScanFailureCode.Other;
}

const scanFailureBrand: unique symbol = Symbol('scanFailure');

/**
 * Why a scan did not finish. Every one is worded by its member as it is made,
 * so its line always matches its code, and no object literal stands in for one.
 */
export class ScanFailure {
  private readonly [scanFailureBrand] = true;
  /** The one line the popup's failure box shows. */
  readonly line: string;
  /** The whole reason, never the transport wrapper: the failure's own words, or the line when it came with none. */
  readonly message: string;
  /** Whether the line already says the whole reason, so nothing waits behind details. */
  readonly lineSaysAll: boolean;

  private constructor(readonly code: ScanFailureCode, words: string) {
    const { line, saysAll } = code.line(words);
    this.line = line;
    this.message = words === '' ? line : words;
    this.lineSaysAll = saysAll;
    Object.freeze(this);
  }

  /** A failure of code with these words ('' for none), worded by its member. */
  static of(code: ScanFailureCode, words: string): ScanFailure {
    return new ScanFailure(code, words);
  }
}

/** The Local API's error envelope, as the contract declares it. */
type ErrorEnvelope = components['schemas']['OpenapiLocalErrorResponse'];

/**
 * A string member of the server's error envelope, when the body is one. The
 * key is one the contract declares, so a field it renames fails to compile here.
 */
function envelopeField(envelope: unknown, key: keyof ErrorEnvelope): string | undefined {
  if (envelope === null || typeof envelope !== 'object' || !Object.hasOwn(envelope, key)) return undefined;
  const value: unknown = Reflect.get(envelope, key);
  return typeof value === 'string' ? value : undefined;
}

/**
 * A scan the server refused, from the body of its answer, parsed once into a
 * member and the server's words. A JSON answer's words are its error field and
 * nothing else, so the envelope never becomes the reason; any other body is
 * the words itself.
 */
export function refusedScanFailure(body: string): ScanFailure {
  let envelope: unknown;
  try {
    envelope = JSON.parse(body);
  } catch {
    return ScanFailure.of(ScanFailureCode.Other, body.trim());
  }
  return ScanFailure.of(parseScanFailureCode(envelopeField(envelope, 'code')), envelopeField(envelope, 'error')?.trim() ?? '');
}

/** A scan the browser stopped waiting for. */
export function timedOutScanFailure(limitMs: number): ScanFailure {
  return ScanFailure.of(ScanFailureCode.TimedOut, `the scan ran past its ${Math.round(limitMs / 60_000)}-minute limit and was stopped`);
}

/** A scan whose request the peasant app on this computer stopped answering. */
export function unreachableScanFailure(): ScanFailure {
  return ScanFailure.of(ScanFailureCode.Unreachable, 'the peasant app on this computer stopped answering during the scan');
}

/** A failure this app raised itself, such as a scan answer it refused; its message keeps the what, why and fix. */
export function otherScanFailure(message: string): ScanFailure {
  return ScanFailure.of(ScanFailureCode.Other, message.trim());
}

/** A scan that did not finish, carrying why as a parsed failure. */
export class RedactionScanError extends Error {
  constructor(readonly failure: ScanFailure) {
    super(failure.message);
    this.name = 'RedactionScanError';
  }
}

/** The failure an error thrown during a scan stands for. */
export function scanFailureOf(error: unknown): ScanFailure {
  if (error instanceof RedactionScanError) return error.failure;
  return otherScanFailure(error instanceof Error ? error.message : String(error));
}

/**
 * Why the one-session re-index stopped, as a closed set: the codes
 * POST /api/v1/sync/ingest/session refuses with, and what this browser saw
 * for itself. Parsed once where the answer enters the app (reindexSession).
 * Each member words its own line and says whether running the re-index again
 * can help, so no consumer compares a code.
 */
export const ReindexFailureCode = Object.freeze({
  /** Another index update holds the store; it ends on its own. */
  IngestRunning: closed('ingest_running', 'index busy', { line: 'another index update is running on this computer; try again when it finishes.', retryable: true }),
  /** The server stopped the run at its bound. */
  SessionIngestTimeout: closed('session_ingest_timeout', 'took too long', { line: 'updating this session’s index took too long and was stopped.', retryable: true }),
  /** Nothing recorded here to re-index; running it again cannot change that. */
  SessionNotRecorded: closed('session_not_recorded', 'not recorded here', { line: 'this session is not recorded on this computer yet.', retryable: false }),
  /** The peasant app on this computer stopped answering. */
  Unreachable: closed('unreachable', 'app stopped answering', { line: 'the peasant app on this computer stopped answering.', retryable: true }),
  /** Anything else: an unknown server code, or an error this app raised. */
  Other: closed('other', 'other', { line: 'details say why.', retryable: true }),
} as const);

export type ReindexFailureCode = (typeof ReindexFailureCode)[keyof typeof ReindexFailureCode];

/** The members the server sends. Only these parse from a refusal's code. */
export const SERVER_REINDEX_FAILURE_CODES = Object.freeze([
  ReindexFailureCode.IngestRunning,
  ReindexFailureCode.SessionIngestTimeout,
  ReindexFailureCode.SessionNotRecorded,
] as const);

const REINDEX_FAILURE_BY_SERVER_CODE: Readonly<Record<string, ReindexFailureCode>> = Object.freeze(
  Object.fromEntries(SERVER_REINDEX_FAILURE_CODES.map((code) => [code.wire, code])),
);

/** The member a re-index refusal's code names; a missing or unknown code is Other, never a known member. */
export function parseReindexFailureCode(raw: unknown): ReindexFailureCode {
  return typeof raw === 'string' && Object.hasOwn(REINDEX_FAILURE_BY_SERVER_CODE, raw)
    ? REINDEX_FAILURE_BY_SERVER_CODE[raw]
    : ReindexFailureCode.Other;
}

/** Whether running the re-index again can fix it: a session not recorded here cannot be re-indexed. */
export function reindexRetryable(code: ReindexFailureCode): boolean {
  return code.retryable;
}

/** Why a re-index did not finish, in one plain line. */
export function reindexReason(code: ReindexFailureCode): string {
  return code.line;
}

/** The line for a re-index that did not finish; its whole reason goes to details. */
export function reindexFailureLine(code: ReindexFailureCode): string {
  return `the re-index did not finish. ${reindexReason(code)}`;
}

/** The labels of the failure box's re-index action. */
export const ReindexActionLabels = Object.freeze({
  /** Re-index a session whose stored index the scan refused. */
  Reindex: 're-index this session',
  /** Run a re-index that did not finish again. */
  Again: 're-index again',
} as const);

/** The line for a re-index that finished while the scan still refuses the session. */
export const REINDEX_DID_NOT_REPAIR = 'the re-index ran, but the scan still refuses this session. details say why.';
