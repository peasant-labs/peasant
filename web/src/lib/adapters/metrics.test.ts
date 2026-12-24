import { describe, expect, it } from 'vitest';
import type { MetricsSession } from '@peasant-labs/fairtrade/analytics';
import type { SessionSummary } from '@/types/messages';
import { loadNamedCases } from '@/test/namedCases';
import { metricsSessions } from './metrics';

interface MetricsCase {
  name: string;
  session: SessionSummary;
  quality: { id: string; outputTokens: number }[];
  want: MetricsSession;
}

const FIXTURE = 'src/lib/adapters/testdata/metrics_sessions.yaml';
const CASES = loadNamedCases<MetricsCase>(FIXTURE);

describe('metricsSessions', () => {
  it.each(CASES.map((row) => [row.name, row] as const))('%s', (_name, row) => {
    expect(metricsSessions([row.session], row.quality)).toEqual([row.want]);
  });
});
