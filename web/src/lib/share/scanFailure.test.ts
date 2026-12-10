import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { AllSyncRedactionsErrorCodes } from '@peasant-labs/schema';
import { clientFailures as client, reindexFailures as reindex, serverRefusals as server, type ClientFailureCase } from '@/test/fixtures/scan-refusals';
import {
  ALL_SCAN_FAILURE_CODES,
  otherScanFailure,
  parseReindexFailureCode,
  parseScanFailureCode,
  RedactionScanError,
  refusedScanFailure,
  ReindexFailureCode,
  reindexFailureLine,
  reindexRetryable,
  scanFailureOf,
  SERVER_REINDEX_FAILURE_CODES,
  SERVER_SCAN_FAILURE_CODES,
  ScanFailureCode,
  timedOutScanFailure,
  unreachableScanFailure,
  type ScanFailure,
} from './scanFailure';

/** The first fragment of the server fixture's neverInALine that text carries, compared without case. */
function unsayable(text: string): string | undefined {
  return server.neverInALine.find((fragment) => text.toLowerCase().includes(fragment.toLowerCase()));
}

/** The failure a client case arrives as, through the same constructors the scan uses. The loader holds each case to exactly one way. */
function arrive(row: ClientFailureCase): ScanFailure {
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
  for (const row of client.cases) {
    it(row.name, () => {
      const failure = arrive(row);
      expect(failure.code.wire).toBe(row.code);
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

const ALL_REINDEX_FAILURE_CODES: readonly ReindexFailureCode[] = Object.values(ReindexFailureCode);

describe('ReindexFailureCode', () => {
  it('parses exactly the codes the server refuses a re-index with, and nothing else into a known member', () => {
    expect(SERVER_REINDEX_FAILURE_CODES.map((code) => code.wire)).toEqual(reindex.serverCodes);
    for (const code of SERVER_REINDEX_FAILURE_CODES) expect(parseReindexFailureCode(code.wire)).toBe(code);
    expect(reindex.notCodes.length).toBeGreaterThan(0);
    for (const raw of reindex.notCodes) expect(parseReindexFailureCode(raw), String(raw)).toBe(ReindexFailureCode.Other);
  });

  it('words every member, one case each', () => {
    expect(reindex.cases.map((row) => row.code).sort()).toEqual(ALL_REINDEX_FAILURE_CODES.map((code) => code.wire).sort());
  });
});

describe('reindexFailureLine', () => {
  for (const row of reindex.cases) {
    it(row.name, () => {
      const code = ALL_REINDEX_FAILURE_CODES.find((member) => member.wire === row.code);
      if (code === undefined) throw new Error(`${row.name} names no member: ${row.code}`);
      expect(reindexFailureLine(code)).toBe(row.line);
      expect(reindexRetryable(code)).toBe(row.retryable);
      expect(unsayable(row.line), row.line).toBeUndefined();
    });
  }
});
