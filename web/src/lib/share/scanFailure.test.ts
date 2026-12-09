import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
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
  refused?: { status: number; body: string };
  timedOutMs?: number;
  unreachable?: true;
  thrown?: string;
  code: string;
  line: string;
  message: string;
  detail?: string;
}
const CLIENT_FIELDS = ['name', 'refused', 'timedOutMs', 'unreachable', 'thrown', 'code', 'line', 'message', 'detail'] as const;
const client = (() => {
  const document = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), CLIENT_FIXTURE), 'utf8'), CLIENT_FIXTURE), CLIENT_FIXTURE);
  requireExactFields(document, ['members', 'requiredNames', 'cases'], 'scan-failures.yaml');
  const cases = (document.cases as unknown[]).map((row, index) => requireRecord(row, `cases[${index}]`));
  requireUniqueNames(cases, 'scan-failures.yaml cases');
  cases.forEach((row, index) => requireExactFields(row, CLIENT_FIELDS, `cases[${index}]`));
  return { members: document.members as string[], requiredNames: document.requiredNames as string[], cases: cases as unknown as ClientCase[] };
})();

interface ServerCase { name: string; code: string; status: number; message?: string; messageContains?: string; line?: string }
const server = parse(readFileSync(resolve(process.cwd(), SERVER_FIXTURE), 'utf8')) as {
  codes: string[];
  unanswered: string[];
  cases: ServerCase[];
};

/** The failure a client case arrives as, through the same constructors the scan uses. */
function arrive(row: ClientCase): ScanFailure {
  const ways = [row.refused !== undefined, row.timedOutMs !== undefined, row.unreachable === true, row.thrown !== undefined].filter(Boolean);
  if (ways.length !== 1) throw new Error(`${row.name} names ${ways.length} ways the failure arrives; name exactly one`);
  if (row.refused) return refusedScanFailure(row.refused.status, row.refused.body);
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

  it('parses exactly the codes the server answers with, and nothing else into a known member', () => {
    const answered = server.codes.filter((code) => !server.unanswered.includes(code));
    expect(SERVER_SCAN_FAILURE_CODES.map((code) => code.wire).sort()).toEqual([...answered].sort());
    for (const code of SERVER_SCAN_FAILURE_CODES) expect(parseScanFailureCode(code.wire)).toBe(code);
    for (const code of ALL_SCAN_FAILURE_CODES.filter((member) => !SERVER_SCAN_FAILURE_CODES.includes(member as never))) {
      expect(parseScanFailureCode(code.wire), code.wire).toBe(ScanFailureCode.Other);
    }
    for (const raw of [undefined, null, '', 42, 'toString', '__proto__', 'TOO_LARGE_TO_PUBLISH']) {
      expect(parseScanFailureCode(raw), String(raw)).toBe(ScanFailureCode.Other);
    }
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
      const failure = refusedScanFailure(row.status, JSON.stringify({ error: message, code: row.code }));
      expect(failure.code.wire).toBe(row.code);
      expect(failure.line).toBe(row.line);
      expect(failure.message).toBe(message);
      // Nothing of the transport reaches the line.
      expect(failure.line).not.toMatch(/redaction scan failed \(\d+\)|\{"error"|"code"/);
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
      if (row.detail !== undefined) expect(failure.detail).toBe(row.detail);
      expect(failure.line).not.toMatch(/redaction scan failed \(\d+\)|\{"error"|publish is off/);
    });
  }

  it('keeps a scan failure thrown through the scan as the same value', () => {
    const failure = refusedScanFailure(422, JSON.stringify({ error: 'this session is too big to publish: 80.1 MiB, and the limit is 64 MiB. nothing left this computer.', code: 'too_large_to_publish' }));
    expect(scanFailureOf(new RedactionScanError(failure))).toBe(failure);
    expect(new RedactionScanError(failure).message).toBe(failure.detail);
    expect(scanFailureOf('a string').code).toBe(ScanFailureCode.Other);
    expect(otherScanFailure('  ').message).toBe('re-scan to try again.');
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
      expect(row.line).not.toMatch(/[{}]|https?:\/\/|village|peasant online|publish is off/i);
    });
  }
});
