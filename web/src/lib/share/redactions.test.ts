import type { SyncRedactionsResponse } from '@peasant-labs/schema';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  SELECTABLE_REDACTION_LEVELS,
  fetchRedactionPreview,
  fetchRedactionScan,
  isSelectableRedactionLevel,
} from '@/lib/share/redactions';
import { ALL_REDACTION_LEVELS, DEFAULT_REDACTION_LEVEL } from '@/lib/share/redaction-policy.generated';
import { RedactionScanError, ScanFailureCode, type ScanFailure } from '@/lib/share/scanFailure';
import { boundaryResponse, REDACTION_REVIEW_BOUNDARIES } from '@/test/fixtures/redaction-review-boundaries';
import {
  REDACTION_CATEGORY_FIXTURES,
  UNKNOWN_REDACTION_LEVEL_FIXTURES,
} from '@/test/fixtures/redaction-preview';

describe('redaction level policy contract', () => {
  it('accepts exactly the generated selectable subset', () => {
    expect(SELECTABLE_REDACTION_LEVELS.length).toBeGreaterThan(0);
    for (const level of SELECTABLE_REDACTION_LEVELS) {
      expect(isSelectableRedactionLevel(level)).toBe(true);
    }

    const unselectable = ALL_REDACTION_LEVELS.filter(
      (level) => !(SELECTABLE_REDACTION_LEVELS as readonly string[]).includes(level),
    );
    expect(unselectable.length).toBeGreaterThan(0);
    for (const level of unselectable) {
      expect(isSelectableRedactionLevel(level)).toBe(false);
    }

    for (const level of UNKNOWN_REDACTION_LEVEL_FIXTURES) {
      expect(ALL_REDACTION_LEVELS as readonly string[]).not.toContain(level);
      expect(isSelectableRedactionLevel(level)).toBe(false);
    }
  });
});

describe('fetchRedactionPreview category contract', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  for (const entry of REDACTION_REVIEW_BOUNDARIES.filter((row) => row.source === 'network')) {
    it(`validates the generated response and cross-field counts: ${entry.name}`, async () => {
      vi.stubGlobal('fetch', vi.fn(async () => Response.json(boundaryResponse(entry.mutation))));
      const result = fetchRedactionPreview('fixture-session', 'standard');
      if (entry.error) await expect(result).rejects.toThrow(entry.error);
      else await expect(result).resolves.toHaveLength(4);
    });
  }

  for (const fixture of REDACTION_CATEGORY_FIXTURES) {
    it(fixture.name, async () => {
      vi.stubGlobal('fetch', vi.fn(async () => ({
        ok: true,
        json: async () => ({
          total: 1,
          categories: [{
            category: fixture.groupCategory,
            totalCount: 1,
            rules: [{
              ruleId: 'fixture_rule',
              displayName: 'Fixture rule',
              count: 1,
              items: [{
                category: fixture.itemCategory,
                ruleId: 'fixture_rule',
                ruleDisplayName: 'Fixture rule',
                originalText: 'fixture-sensitive-value',
                redactedReplacement: '<FIXTURE>',
                description: 'Fixture category contract',
                lineNumber: 1,
                contextBefore: [],
                contextAfter: [],
              }],
            }],
          }],
        }),
      })));

      const preview = fetchRedactionPreview('fixture-session', 'standard');
      if (fixture.expectedError) {
        await expect(preview).rejects.toThrow(fixture.expectedError);
        return;
      }
      await expect(preview).resolves.toEqual([
        expect.objectContaining({ category: fixture.expectedCategory }),
      ]);
    });
  }
});

describe('fetchRedactionScan transport boundary', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  /** The parsed failure a scan refused with; anything else fails the test. */
  async function failureOf(scan: Promise<unknown>): Promise<ScanFailure> {
    const thrown = await scan.then(() => null, (error: unknown) => error);
    if (!(thrown instanceof RedactionScanError)) throw new Error(`the scan did not refuse with a parsed failure: ${String(thrown)}`);
    return thrown.failure;
  }

  it('says the app stopped answering when the request fails', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('Failed to fetch'); }));
    const failure = await failureOf(fetchRedactionScan('transport-session', DEFAULT_REDACTION_LEVEL));
    expect(failure.code).toBe(ScanFailureCode.Unreachable);
  });

  it('waits for a scan that takes an hour, and never drops its request', async () => {
    vi.useFakeTimers();
    let answer!: (response: Response) => void;
    const signals: (AbortSignal | null | undefined)[] = [];
    vi.stubGlobal('fetch', vi.fn((_url: string, init?: RequestInit) => {
      signals.push(init?.signal);
      return new Promise<Response>((done, reject) => {
        answer = done;
        init?.signal?.addEventListener('abort', () => reject(new DOMException('the request was aborted', 'AbortError')), { once: true });
      });
    }));
    const scan = fetchRedactionScan('transport-session', DEFAULT_REDACTION_LEVEL);
    await vi.advanceTimersByTimeAsync(3_600_000);
    answer(new Response(JSON.stringify({ total: 0, categories: [] } satisfies SyncRedactionsResponse), { status: 200 }));
    expect(await scan).toEqual({ redactions: [], matchCount: 0 });
    expect(signals).toHaveLength(1);
    expect(signals[0]?.aborted ?? false).toBe(false);
  });
});
