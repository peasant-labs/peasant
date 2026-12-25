import { describe, expect, it } from 'vitest';
import type { MetricsSession } from '@peasant-labs/fairtrade/analytics';
import type { SessionSummary } from '@/types/messages';
import { loadNamedCases } from '@/test/namedCases';
import { metricsSessions, projectLabels } from './metrics';

interface MetricsCase {
  name: string;
  session: SessionSummary;
  quality: { id: string; outputTokens: number }[];
  committed?: Record<string, boolean>;
  want: MetricsSession;
}

const FIXTURE = 'src/lib/adapters/testdata/metrics_sessions.yaml';
const CASES = loadNamedCases<MetricsCase>(FIXTURE);

describe('metricsSessions', () => {
  it.each(CASES.map((row) => [row.name, row] as const))('%s', (_name, row) => {
    expect(metricsSessions([row.session], row.quality, row.committed && new Map(Object.entries(row.committed)))).toEqual([row.want]);
  });
});

interface LabelCase {
  name: string;
  projects: Record<string, string>;
  want: Record<string, string>;
}

const LABELS_FIXTURE = 'src/lib/adapters/testdata/project_labels.yaml';
const LABELS = loadNamedCases<LabelCase>(LABELS_FIXTURE);

describe('projectLabels', () => {
  it.each(LABELS.map((row) => [row.name, row] as const))('%s', (_name, row) => {
    const sessions = Object.entries(row.projects).map(([projectHash, project]) => ({ id: projectHash, projectHash, project }) as unknown as SessionSummary);
    expect(Object.fromEntries(projectLabels([...sessions, ...sessions]))).toEqual(row.want);
  });
});
