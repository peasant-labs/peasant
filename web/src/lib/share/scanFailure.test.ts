import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { AllSyncRedactionsErrorCodes } from '@peasant-labs/schema';
import { clientFailures as client, serverRefusals as server, type ClientFailureCase } from '@/test/fixtures/scan-refusals';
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

const REINDEX_FIXTURE = 'src/lib/share/testdata/reindex-failures.yaml';

/** The first fragment of the server fixture's neverInALine that text carries, compared without case. */
function unsayable(text: string): string | undefined {
  return server.neverInALine.find((fragment) => text.toLowerCase().includes(fragment.toLowerCase()));
}

/** The failure a client case arrives as, through the same constructors the scan uses. */
function arrive(row: ClientFailureCase): ScanFailure {
  const ways = [row.refused !== undefined, row.timedOutMs !== undefined, row.unreachable === true, row.thrown !== undefined].filter(Boolean);
  if (ways.length !== 1) throw new Error(`${row.name} names ${ways.length} ways the failure arrives; name exactly one`);
  if (row.refused) return refusedScanFailure(row.refused.body);
  if (row.timedOutMs !== undefined) return timedOutScanFailure(row.timedOutMs);
  if (row.unreachable) return unreachableScanFailure();
  return scanFailureOf(new Error(row.thrown));
}

describe('ScanFailureCode', () => {
  it("holds exactly the schema's codes, then the fixture's client members, in order", () => {
    expect(ALL_SCAN_FAILURE_CODES.map((code) => code.wire)).toEqual([...AllSyncRedactionsErrorCodes, ...client.clientMembers]);
    expect(Object.values(ScanFailureCode)).toEqual([...ALL_SCAN_FAILURE_CODES]);
    expect(new Set(ALL_SCAN_FAILURE_CODES.map((code) => code.label)).size).toBe(ALL_SCAN_FAILURE_CODES.length);
  });

  it('offers no re-scan for exactly the members no scan can change', () => {
    expect(ALL_SCAN_FAILURE_CODES.filter((code) => !code.retryable).map((code) => code.wire)).toEqual(client.notRetryable);
  });

  it('parses exactly the codes the server answers with, and nothing else into a known member', () => {
    expect(SERVER_SCAN_FAILURE_CODES.map((code) => code.wire)).toEqual([...AllSyncRedactionsErrorCodes]);
    // The codes come from the schema, never from a list in the fixture: every
    // one is reached by a case the server answers.
    expect([...new Set(server.answered.map((row) => row.code))].sort()).toEqual([...AllSyncRedactionsErrorCodes].sort());
    for (const code of SERVER_SCAN_FAILURE_CODES) expect(parseScanFailureCode(code.wire)).toBe(code);
    for (const code of ALL_SCAN_FAILURE_CODES.filter((member) => !SERVER_SCAN_FAILURE_CODES.includes(member as never))) {
      expect(parseScanFailureCode(code.wire), code.wire).toBe(ScanFailureCode.Other);
    }
    expect(client.notCodes.length).toBeGreaterThan(0);
    for (const raw of client.notCodes) expect(parseScanFailureCode(raw), String(raw)).toBe(ScanFailureCode.Other);
  });
});

describe('a refusal the server answers', () => {
  for (const row of server.answered) {
    it(`${row.name} shows its line`, () => {
      const failure = refusedScanFailure(JSON.stringify({ error: row.message, code: row.code }));
      expect(failure.code.wire).toBe(row.code);
      expect(failure.line).toBe(row.line);
      expect(failure.lineSaysAll).toBe(row.lineSaysAll);
      expect(failure.message).toBe(row.message);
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
      expect(ALL_SCAN_FAILURE_CODES.map((code) => code.wire)).toContain(row.code);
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
