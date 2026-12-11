import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { isSyncRedactionsErrorCode, SyncRedactionsErrorCode } from '@peasant-labs/schema';
import type { components } from '@peasant-labs/schema/local-api';
import { parseStrictYAML, requireExactFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';

/**
 * The one loader of the scan refusal fixtures: the server's refusals and the
 * popup's words for them, the failures the browser meets on its own, and the
 * re-index failures. The scan failure unit test, the mounted publish popup and
 * the /share wizard's redact step all read them from here, so each fixture is
 * parsed once, strictly.
 */

/** The server's scan refusals, from the fixture its handler test reads. */
export const SERVER_REFUSALS_PATH = '../internal/api/testdata/sync_redactions_refusals.yaml';
/** The browser's own failures and the refusals the server's fixture does not raise, from the scan failure unit test's fixture. */
export const CLIENT_FAILURES_PATH = 'src/lib/share/testdata/scan-failures.yaml';
/** Why the publish popup's one-session re-index stopped, from the scan failure unit test's fixture. */
export const REINDEX_FAILURES_PATH = 'src/lib/share/testdata/reindex-failures.yaml';

/** A refusal a client reads: its code is one of the schema's, so it words a line. */
export interface AnsweredServerRefusal {
  readonly name: string;
  readonly status: number;
  readonly code: SyncRedactionsErrorCode;
  /** The whole message the server sends, built by refusalMessage. */
  readonly message: string;
  readonly line: string;
  readonly lineSaysAll: boolean;
}

/** A failure the browser meets on its own, and what the popup makes of it. */
export interface ClientFailureCase {
  readonly name: string;
  readonly refused?: { readonly body: string };
  readonly timedOutMs?: number;
  readonly unreachable?: true;
  readonly thrown?: string;
  readonly code: string;
  readonly line: string;
  readonly message: string;
  readonly lineSaysAll: boolean;
}

/** Every field the server fixture's cases carry: the web reads some, the Go tests the rest. */
const SERVER_CASE_FIELDS = [
  'name', 'tooLarge', 'notReady', 'evidenceField', 'legacyPosition', 'missingSession', 'text', 'canceled',
  'status', 'code', 'message', 'messageContains', 'line', 'lineSaysAll', 'plan',
] as const;
/** The ways a client failure arrives; a case names exactly one. */
const CLIENT_ARRIVALS = ['refused', 'timedOutMs', 'unreachable', 'thrown'] as const satisfies readonly (keyof ClientFailureCase)[];
const CLIENT_CASE_FIELDS = ['name', ...CLIENT_ARRIVALS, 'code', 'line', 'message', 'lineSaysAll'] as const;

function readSource(path: string): string {
  return readFileSync(resolve(process.cwd(), path), 'utf8');
}

function readFixture(path: string, source = readSource(path)): Record<string, unknown> {
  return requireRecord(parseStrictYAML(source, path), path);
}

function requireString(value: unknown, path: string): string {
  if (typeof value !== 'string') throw new Error(`${path} must be a string`);
  return value;
}

function requireStrings(value: unknown, path: string): string[] {
  if (!Array.isArray(value)) throw new Error(`${path} must be a list`);
  return value.map((item, index) => requireString(item, `${path}[${index}]`));
}

function requireCases(document: Record<string, unknown>, fields: readonly string[], path: string): Record<string, unknown>[] {
  if (!Array.isArray(document.cases)) throw new Error(`${path} cases must be a list`);
  const cases = document.cases.map((row, index) => requireRecord(row, `${path} cases[${index}]`));
  requireUniqueNames(cases, `${path} cases`);
  cases.forEach((row, index) => requireExactFields(row, fields, `${path} cases[${index}]`));
  const required = requireStrings(document.requiredNames, `${path} requiredNames`).sort();
  const names = cases.map((row) => String(row.name)).sort();
  if (required.join('\n') !== names.join('\n')) throw new Error(`${path} cases ${names.join(', ')} are not exactly its requiredNames ${required.join(', ')}`);
  return cases;
}

/**
 * The message the server sends for a case: its exact message, or, where the
 * case pins only a fragment because the publication path words it, the
 * publication read's failure carrying the fragment, as push wraps it.
 */
export function refusalMessage(row: { readonly name: string; readonly message?: unknown; readonly messageContains?: unknown }): string {
  if (typeof row.message === 'string') return row.message;
  if (typeof row.messageContains === 'string') return `load publication input from peasant.db before publication: ${row.messageContains}; nothing uploaded; run peasant ingest and retry`;
  throw new Error(`${SERVER_REFUSALS_PATH} case ${row.name} pins no message`);
}

/**
 * The server fixture. A case whose code is one of the schema's is answered:
 * a client reads it, so it carries a line. The rest (the canceled scan, whose
 * client left) carry none and stay out of every web table.
 */
export const serverRefusals = (() => {
  const document = readFixture(SERVER_REFUSALS_PATH);
  requireExactFields(document, ['neverInALine', 'requiredNames', 'cases'], SERVER_REFUSALS_PATH);
  const answered: AnsweredServerRefusal[] = [];
  for (const row of requireCases(document, SERVER_CASE_FIELDS, SERVER_REFUSALS_PATH)) {
    const name = String(row.name);
    if (!isSyncRedactionsErrorCode(row.code)) {
      if (row.line !== undefined || row.lineSaysAll !== undefined) throw new Error(`${SERVER_REFUSALS_PATH} case ${name} is not answered, so it carries no line`);
      continue;
    }
    if (typeof row.status !== 'number') throw new Error(`${SERVER_REFUSALS_PATH} case ${name} status must be a number`);
    if (typeof row.lineSaysAll !== 'boolean') throw new Error(`${SERVER_REFUSALS_PATH} case ${name} lineSaysAll must be a boolean`);
    answered.push({ name, status: row.status, code: row.code, message: refusalMessage({ ...row, name }), line: requireString(row.line, `${SERVER_REFUSALS_PATH} case ${name} line`), lineSaysAll: row.lineSaysAll });
  }
  return Object.freeze({
    neverInALine: Object.freeze(requireStrings(document.neverInALine, `${SERVER_REFUSALS_PATH} neverInALine`)),
    answered: Object.freeze(answered),
  });
})();

/** One client case, field by field: it names exactly one way the failure arrives, and the rest are required. */
function parseClientCase(row: Record<string, unknown>, path: string): ClientFailureCase {
  const at = `${path} ${String(row.name)}`;
  const ways = CLIENT_ARRIVALS.filter((way) => row[way] !== undefined);
  if (ways.length !== 1) throw new Error(`${at} names ${ways.length} ways the failure arrives (${ways.join(', ')}); name exactly one of ${CLIENT_ARRIVALS.join(', ')}`);
  let refused: ClientFailureCase['refused'];
  if (row.refused !== undefined) {
    const answer = requireRecord(row.refused, `${at} refused`);
    requireExactFields(answer, ['body'], `${at} refused`);
    refused = { body: requireString(answer.body, `${at} refused.body`) };
  }
  if (row.timedOutMs !== undefined && (typeof row.timedOutMs !== 'number' || !Number.isInteger(row.timedOutMs))) throw new Error(`${at} timedOutMs must be a whole number of milliseconds`);
  if (row.unreachable !== undefined && row.unreachable !== true) throw new Error(`${at} unreachable must be true when present`);
  if (typeof row.lineSaysAll !== 'boolean') throw new Error(`${at} lineSaysAll must be a boolean`);
  return {
    name: requireString(row.name, `${at} name`),
    ...(refused === undefined ? {} : { refused }),
    ...(row.timedOutMs === undefined ? {} : { timedOutMs: row.timedOutMs }),
    ...(row.unreachable === undefined ? {} : { unreachable: true as const }),
    ...(row.thrown === undefined ? {} : { thrown: requireString(row.thrown, `${at} thrown`) }),
    code: requireString(row.code, `${at} code`),
    line: requireString(row.line, `${at} line`),
    message: requireString(row.message, `${at} message`),
    lineSaysAll: row.lineSaysAll,
  };
}

/** The client fixture's text, for a test that hands the loader an edited copy. */
export const clientFailuresSource = readSource(CLIENT_FAILURES_PATH);

/** Load the client fixture from its text: the scan failure set's client-only members and the failures the browser meets on its own. */
export function loadClientFailures(source: string) {
  const document = readFixture(CLIENT_FAILURES_PATH, source);
  requireExactFields(document, ['clientMembers', 'notRetryable', 'notCodes', 'requiredNames', 'cases'], CLIENT_FAILURES_PATH);
  if (!Array.isArray(document.notCodes)) throw new Error(`${CLIENT_FAILURES_PATH} notCodes must be a list`);
  const cases = requireCases(document, CLIENT_CASE_FIELDS, CLIENT_FAILURES_PATH);
  return Object.freeze({
    clientMembers: Object.freeze(requireStrings(document.clientMembers, `${CLIENT_FAILURES_PATH} clientMembers`)),
    notRetryable: Object.freeze(requireStrings(document.notRetryable, `${CLIENT_FAILURES_PATH} notRetryable`)),
    notCodes: Object.freeze([...document.notCodes]),
    cases: Object.freeze(cases.map((row, index) => parseClientCase(row, `${CLIENT_FAILURES_PATH} cases[${index}]`))),
  });
}

/** The client fixture. */
export const clientFailures = loadClientFailures(clientFailuresSource);

/** A re-index that did not finish, and the line the popup shows for it. */
export interface ReindexFailureCase {
  readonly name: string;
  /** The member's wire value. */
  readonly code: string;
  readonly line: string;
  readonly retryable: boolean;
}

/** The re-index fixture: the codes the server refuses a re-index with, values that name no member, and each member's line. */
export const reindexFailures = (() => {
  const document = readFixture(REINDEX_FAILURES_PATH);
  requireExactFields(document, ['serverCodes', 'notCodes', 'requiredNames', 'cases'], REINDEX_FAILURES_PATH);
  if (!Array.isArray(document.notCodes)) throw new Error(`${REINDEX_FAILURES_PATH} notCodes must be a list`);
  const cases = requireCases(document, ['name', 'code', 'line', 'retryable'], REINDEX_FAILURES_PATH).map((row): ReindexFailureCase => {
    const at = `${REINDEX_FAILURES_PATH} ${String(row.name)}`;
    if (typeof row.retryable !== 'boolean') throw new Error(`${at} retryable must be a boolean`);
    return { name: String(row.name), code: requireString(row.code, `${at} code`), line: requireString(row.line, `${at} line`), retryable: row.retryable };
  });
  return Object.freeze({
    serverCodes: Object.freeze(requireStrings(document.serverCodes, `${REINDEX_FAILURES_PATH} serverCodes`)),
    notCodes: Object.freeze([...document.notCodes]),
    cases: Object.freeze(cases),
  });
})();

/** A refused scan as the browser receives it, and what the popup and the wizard show for it. */
export interface ScanRefusalCase {
  readonly name: string;
  /** The answer's status. The client reads only the body, so a client case answers as a failed scan does. */
  readonly status: number;
  readonly body: string;
  readonly code: string;
  readonly line: string;
  /** The whole reason, which waits behind details unless the line already says it. */
  readonly message: string;
  readonly lineSaysAll: boolean;
  /** Whether a re-scan can change the answer, so the surface offers one. */
  readonly retryable: boolean;
}

const clientRefusalStatus = serverRefusals.answered.find((row) => row.code === SyncRedactionsErrorCode.ScanFailed)?.status;
if (clientRefusalStatus === undefined) throw new Error(`${SERVER_REFUSALS_PATH} has no scan_failed case to take a refusal status from`);

/** Every refusal a scan can be answered with: the server's answered cases and the client fixture's refused ones. */
export const SCAN_REFUSAL_CASES: readonly ScanRefusalCase[] = Object.freeze([
  ...serverRefusals.answered.map((row) => {
    const body = JSON.stringify({ error: row.message, code: row.code } satisfies components['schemas']['OpenapiLocalErrorResponse']);
    return { name: row.name, status: row.status, body, code: row.code, line: row.line, message: row.message, lineSaysAll: row.lineSaysAll, retryable: !clientFailures.notRetryable.includes(row.code) };
  }),
  ...clientFailures.cases.flatMap((row) => row.refused == null
    ? []
    : [{ name: row.name, status: clientRefusalStatus, body: row.refused.body, code: row.code, line: row.line, message: row.message, lineSaysAll: row.lineSaysAll, retryable: !clientFailures.notRetryable.includes(row.code) }]),
]);
