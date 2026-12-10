import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { AllSyncRedactionsErrorCodes } from '@peasant-labs/schema';
import { parseStrictYAML, requireExactFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import {
  ALL_SCAN_FAILURE_CODES,
  otherScanFailure,
  parseScanFailureCode,
  RedactionScanError,
  refusedScanFailure,
  reindexFailureLine,
  reindexRetryable,
  scanFailureOf,
  SERVER_SCAN_FAILURE_CODES,
  ScanFailureCode,
  timedOutScanFailure,
  unreachableScanFailure,
  type ReindexFailureCode,
  type ScanFailure,
} from './scanFailure';

const CLIENT_FIXTURE = 'src/lib/share/testdata/scan-failures.yaml';
/** The server's refusals, from the fixture its handler test reads. */
const SERVER_FIXTURE = '../internal/api/testdata/sync_redactions_refusals.yaml';
const REINDEX_FIXTURE = 'src/lib/share/testdata/reindex-failures.yaml';

interface ClientCase {
  name: string;
  refused?: { body: string };
  timedOutMs?: number;
  unreachable?: true;
  thrown?: string;
  code: string;
  line: string;
  message: string;
  lineSaysAll: boolean;
}
const CLIENT_FIELDS = ['name', 'refused', 'timedOutMs', 'unreachable', 'thrown', 'code', 'line', 'message', 'lineSaysAll'] as const;
const client = (() => {
  const document = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), CLIENT_FIXTURE), 'utf8'), CLIENT_FIXTURE), CLIENT_FIXTURE);
  requireExactFields(document, ['members', 'notRetryable', 'notCodes', 'requiredNames', 'cases'], 'scan-failures.yaml');
  const cases = (document.cases as unknown[]).map((row, index) => requireRecord(row, `cases[${index}]`));
  requireUniqueNames(cases, 'scan-failures.yaml cases');
  cases.forEach((row, index) => requireExactFields(row, CLIENT_FIELDS, `cases[${index}]`));
  return {
    members: document.members as string[],
    notRetryable: document.notRetryable as string[],
    notCodes: document.notCodes as unknown[],
    requiredNames: document.requiredNames as string[],
    cases: cases as unknown as ClientCase[],
  };
})();

interface ServerCase { name: string; code: string; status: number; message?: string; messageContains?: string; line?: string; lineSaysAll?: boolean }
const server = parse(readFileSync(resolve(process.cwd(), SERVER_FIXTURE), 'utf8')) as {
  codes: string[];
  unanswered: string[];
  neverInALine: string[];
  cases: ServerCase[];
};

/** The first fragment of the server fixture's neverInALine that text carries, compared without case. */
function unsayable(text: string): string | undefined {
  return server.neverInALine.find((fragment) => text.toLowerCase().includes(fragment.toLowerCase()));
}

/** The failure a client case arrives as, through the same constructors the scan uses. */
function arrive(row: ClientCase): ScanFailure {
  const ways = [row.refused !== undefined, row.timedOutMs !== undefined, row.unreachable === true, row.thrown !== undefined].filter(Boolean);
  if (ways.length !== 1) throw new Error(`${row.name} names ${ways.length} ways the failure arrives; name exactly one`);
  if (row.refused) return refusedScanFailure(row.refused.body);
  if (row.timedOutMs !== undefined) return timedOutScanFailure(row.timedOutMs);
  if (row.unreachable) return unreachableScanFailure();
  return scanFailureOf(new Error(row.thrown));
}

describe('ScanFailureCode', () => {
  it('holds exactly the members the fixture names, in its order', () => {
    expect(ALL_SCAN_FAILURE_CODES.map((code) => code.wire)).toEqual(client.members);
    expect(Object.values(ScanFailureCode)).toEqual([...ALL_SCAN_FAILURE_CODES]);
    expect(new Set(ALL_SCAN_FAILURE_CODES.map((code) => code.label)).size).toBe(ALL_SCAN_FAILURE_CODES.length);
  });

  it('offers no re-scan for exactly the members no scan can change', () => {
    expect(ALL_SCAN_FAILURE_CODES.filter((code) => !code.retryable).map((code) => code.wire)).toEqual(client.notRetryable);
  });

  it('parses exactly the codes the server answers with, and nothing else into a known member', () => {
    const answered = server.codes.filter((code) => !server.unanswered.includes(code));
    expect(SERVER_SCAN_FAILURE_CODES.map((code) => code.wire)).toEqual([...AllSyncRedactionsErrorCodes]);
    expect(SERVER_SCAN_FAILURE_CODES.map((code) => code.wire).sort()).toEqual([...answered].sort());
    for (const code of SERVER_SCAN_FAILURE_CODES) expect(parseScanFailureCode(code.wire)).toBe(code);
    for (const code of ALL_SCAN_FAILURE_CODES.filter((member) => !SERVER_SCAN_FAILURE_CODES.includes(member as never))) {
      expect(parseScanFailureCode(code.wire), code.wire).toBe(ScanFailureCode.Other);
    }
    expect(client.notCodes.length).toBeGreaterThan(0);
    for (const raw of client.notCodes) expect(parseScanFailureCode(raw), String(raw)).toBe(ScanFailureCode.Other);
  });
});

describe('a refusal the server answers', () => {
  const answered = server.cases.filter((row) => !server.unanswered.includes(row.code));
  it('covers every answered case of the server fixture', () => {
    expect(answered.length).toBeGreaterThan(0);
    for (const row of answered) expect(row.line, row.name).toBeTruthy();
  });
  for (const row of answered) {
    it(`${row.name} shows its line`, () => {
      const message = row.message ?? `load publication input from peasant.db: ${row.messageContains}; nothing uploaded`;
      const failure = refusedScanFailure(JSON.stringify({ error: message, code: row.code }));
      expect(failure.code.wire).toBe(row.code);
      expect(failure.line).toBe(row.line);
      expect(failure.lineSaysAll).toBe(row.lineSaysAll);
      expect(failure.message).toBe(message);
      expect(unsayable(failure.line), failure.line).toBeUndefined();
    });
  }
});

describe('a failure the browser meets', () => {
  it('holds exactly the required cases', () => {
    expect(client.cases.map((row) => row.name).sort()).toEqual([...client.requiredNames].sort());
  });
  for (const row of client.cases) {
    it(row.name, () => {
      const failure = arrive(row);
      expect(failure.code.wire).toBe(row.code);
      expect(client.members).toContain(row.code);
      expect(failure.line).toBe(row.line);
      expect(failure.message).toBe(row.message);
      expect(failure.lineSaysAll).toBe(row.lineSaysAll);
      expect(unsayable(failure.line), failure.line).toBeUndefined();
      // The envelope is never the reason, not even behind details.
      expect(failure.message).not.toContain('{"error"');
    });
  }

  it('keeps a scan failure thrown through the scan as the same value', () => {
    const failure = refusedScanFailure(JSON.stringify({ error: 'this session is too big to publish: 80.1 MiB, and the limit is 64 MiB. nothing left this computer.', code: 'too_large_to_publish' }));
    expect(scanFailureOf(new RedactionScanError(failure))).toBe(failure);
    expect(new RedactionScanError(failure).message).toBe(failure.message);
    expect(scanFailureOf('a string').code).toBe(ScanFailureCode.Other);
    expect(otherScanFailure('  ').message).toBe('the scan failed. re-scan to try again.');
  });
});

interface ReindexCase { name: string; code: ReindexFailureCode; line: string; retryable: boolean }
const reindexFixture = parse(readFileSync(resolve(process.cwd(), REINDEX_FIXTURE), 'utf8')) as { requiredNames: string[]; cases: ReindexCase[] };

describe('reindexFailureLine', () => {
  it('holds exactly the required cases', () => {
    expect(reindexFixture.cases.map((row) => row.name).sort()).toEqual([...reindexFixture.requiredNames].sort());
  });
  for (const row of reindexFixture.cases) {
    it(row.name, () => {
      expect(reindexFailureLine(row.code)).toBe(row.line);
      expect(reindexRetryable(row.code)).toBe(row.retryable);
      expect(unsayable(row.line), row.line).toBeUndefined();
    });
  }
});
