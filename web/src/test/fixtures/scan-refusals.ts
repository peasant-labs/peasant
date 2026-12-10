import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { parse } from 'yaml';
import { SyncRedactionsErrorCode } from '@peasant-labs/schema';
import type { components } from '@peasant-labs/schema/local-api';

/** The server's scan refusals and the popup's words for them, from the fixture its handler test reads. */
export const SERVER_REFUSALS_PATH = '../internal/api/testdata/sync_redactions_refusals.yaml';
export const serverRefusals = parse(readFileSync(resolve(process.cwd(), SERVER_REFUSALS_PATH), 'utf8')) as {
  unanswered: string[];
  neverInALine: string[];
  cases: { name: string; status: number; code: string; message?: string; messageContains?: string; line: string; lineSaysAll: boolean }[];
};

/** The browser's own failures and the refusals the server's fixture does not raise, from the scan failure unit test's fixture. */
export const CLIENT_FAILURES_PATH = 'src/lib/share/testdata/scan-failures.yaml';
export const clientFailures = parse(readFileSync(resolve(process.cwd(), CLIENT_FAILURES_PATH), 'utf8')) as {
  notRetryable: string[];
  cases: { name: string; refused?: { body: string }; code: string; line: string; message: string; lineSaysAll: boolean }[];
};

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

const clientRefusalStatus = serverRefusals.cases.find((row) => row.code === SyncRedactionsErrorCode.ScanFailed)?.status;
if (clientRefusalStatus === undefined) throw new Error(`${SERVER_REFUSALS_PATH} has no scan_failed case to take a refusal status from`);

/** Every refusal a scan can be answered with: the server's answered cases and the client fixture's refused ones. */
export const SCAN_REFUSAL_CASES: readonly ScanRefusalCase[] = Object.freeze([
  ...serverRefusals.cases
    .filter((row) => !serverRefusals.unanswered.includes(row.code))
    .map((row) => {
      const message = row.message ?? `load publication input from peasant.db: ${row.messageContains}; nothing uploaded`;
      const body = JSON.stringify({ error: message, code: row.code } satisfies components['schemas']['OpenapiLocalErrorResponse']);
      return { name: row.name, status: row.status, body, code: row.code, line: row.line, message, lineSaysAll: row.lineSaysAll, retryable: !clientFailures.notRetryable.includes(row.code) };
    }),
  ...clientFailures.cases.flatMap((row) => row.refused == null
    ? []
    : [{ name: row.name, status: clientRefusalStatus, body: row.refused.body, code: row.code, line: row.line, message: row.message, lineSaysAll: row.lineSaysAll, retryable: !clientFailures.notRetryable.includes(row.code) }]),
]);
