import { act, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { Harness } from '@peasant-labs/schema';
import { ChannelTopic, type SessionSummary } from '@/types/messages';
import { METRICS_ROUTE, metricsHref, sessionsHref, type ProjectHash } from '@/lib/navigation/projectRoutes';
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
  title?: string;
  /** The letter the opened project's hash repeats. */
  project?: string;
  prompts?: number;
  commits?: number;
  failed?: boolean;
  commitsFailed?: boolean;
}

const FIXTURE = 'src/app/analytics/testdata/metrics_page.yaml';
const CASES = loadNamedCases<PageCase>(FIXTURE);
const PROJECT_HASH = 'a'.repeat(64) as ProjectHash;
let row: PageCase = CASES[0];
let pathname: string = METRICS_ROUTE;
const push = vi.fn();
const replace = vi.fn();

vi.mock('next/navigation', () => ({ usePathname: () => pathname, useRouter: () => ({ push, replace }) }));
vi.mock('@/lib/api/map', () => ({
  fetchProjectTasks: async () => {
    if (row.failed) throw new Error('refused');
    return { tasks: Array.from({ length: row.prompts ?? 0 }, () => ({ sessionId: 'metrics-0', editedFiles: ['src/api.ts'] })) };
  },
  fetchReviewChanges: async () => {
    if (row.commitsFailed) throw new Error('refused');
    return { sessions: Array.from({ length: row.sessions ?? 0 }, (_, index) => ({ sessionId: `metrics-${index}`, hasCommitBinding: index < (row.commits ?? 0) })) };
  },
}));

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
  beforeEach(() => { pathname = METRICS_ROUTE; push.mockClear(); replace.mockClear(); });

  it.each(CASES.map((one) => [one.name, one] as const))('%s', async (_name, one) => {
    row = one;
    if (one.project) pathname = metricsHref(one.project.repeat(PROJECT_HASH.length) as ProjectHash);
    const { container } = render(<AnalyticsPageClient />);
    await act(async () => undefined);
    expect(screen.getByRole('heading', { level: 1, name: one.title ?? 'metrics' })).toBeInTheDocument();
    for (const text of one.shows) expect(screen.getAllByText(text).length, text).toBeGreaterThan(0);
    for (const text of one.absent ?? []) expect(screen.queryByText(text), text).toBeNull();
    expect(container.querySelector('[aria-busy="true"]') !== null).toBe(one.busy);
  });

  it("opens a project's own page from its row, and its sessions from there", async () => {
    row = CASES.find((one) => one.quality === 2 && one.connected)!;
    const linked = (href: string) => screen.getAllByRole('link').some((link) => link.getAttribute('href') === href);
    const { unmount } = render(<AnalyticsPageClient />);
    expect(linked(metricsHref(PROJECT_HASH))).toBe(true);
    unmount();
    pathname = `${metricsHref(PROJECT_HASH)}/`;
    render(<AnalyticsPageClient />);
    await act(async () => undefined);
    expect(linked(sessionsHref(PROJECT_HASH))).toBe(true);
    expect(linked(METRICS_ROUTE)).toBe(true);
  });

  it("sends an address that names no project to every project's page", () => {
    row = CASES.find((one) => one.quality === 2 && one.connected)!;
    pathname = `${METRICS_ROUTE}/not-a-project`;
    render(<AnalyticsPageClient />);
    expect(replace).toHaveBeenCalledWith(METRICS_ROUTE);
  });
});
