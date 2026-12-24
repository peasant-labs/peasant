import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { Harness } from '@peasant-labs/schema';
import { ChannelTopic, type SessionSummary } from '@/types/messages';
import { sessionsHref, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { loadNamedCases } from '@/test/namedCases';
import { FaultOperation, WebFault } from '@/lib/faults';
import { AnalyticsPageClient } from './AnalyticsPageClient';

interface PageCase {
  name: string;
  sessions: number | null;
  quality: number | null;
  connected: boolean;
  fault?: string;
  qualityFault?: string;
  shows: string[];
  absent?: string[];
  busy: boolean;
}

const FIXTURE = 'src/app/analytics/testdata/metrics_page.yaml';
const CASES = loadNamedCases<PageCase>(FIXTURE);
const PROJECT_HASH = 'a'.repeat(64) as ProjectHash;
let row: PageCase = CASES[0];

const session = (index: number): SessionSummary => ({
  id: `metrics-${index}`,
  harness: Harness.ClaudeCode,
  startTime: new Date().toISOString(),
  durationMins: 10,
  totalTokens: 1000,
  turnCount: 8,
  toolCallCount: 4,
  project: 'demo-app',
  projectHash: PROJECT_HASH,
} as SessionSummary);
const rows = (count: number | null) => (count === null ? undefined : { sessions: Array.from({ length: count }, (_, index) => ({ ...session(index), outputTokens: 50 })) });

vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: ({ topic }: { topic: string }) => {
    const quality = topic === ChannelTopic.Quality;
    const fault = quality ? row.qualityFault : row.fault;
    return {
      data: rows(quality ? row.quality : row.sessions),
      connected: row.connected,
      channelFault: fault ? WebFault.topicError(FaultOperation.SessionsRead, quality ? ChannelTopic.Quality : ChannelTopic.Sessions, fault) : null,
      connectionFault: null,
      refresh: () => undefined,
    };
  },
}));

describe('the metrics page', () => {
  it.each(CASES.map((one) => [one.name, one] as const))('%s', (_name, one) => {
    row = one;
    const { container } = render(<AnalyticsPageClient />);
    expect(screen.getByRole('heading', { level: 1, name: 'metrics' })).toBeInTheDocument();
    for (const text of one.shows) expect(screen.getAllByText(text).length, text).toBeGreaterThan(0);
    for (const text of one.absent ?? []) expect(screen.queryByText(text), text).toBeNull();
    expect(container.querySelector('[aria-busy="true"]') !== null).toBe(one.busy);
  });

  it("opens a project's own page from its row", () => {
    row = CASES.find((one) => one.quality === 2 && one.connected)!;
    render(<AnalyticsPageClient />);
    expect(screen.getByRole('link', { name: /demo-app/ })).toHaveAttribute('href', sessionsHref(PROJECT_HASH));
  });
});
