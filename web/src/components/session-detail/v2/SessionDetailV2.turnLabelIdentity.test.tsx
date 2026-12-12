import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import { SessionDetailV2 } from './SessionDetailV2';
import { parseTranscriptRouteQuery, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { PublishProvider } from '@/contexts/PublishContext';
import { artifactIdentityCases } from '@/test/fixtures/localOwner';
import type { SavedTurnLabel } from './canvas/TurnLabelPopover';

/**
 * The saved turn-label chip keeps its value visible and names the projected
 * author and owner in its title and data attributes, role-named and distinct.
 */

const PROJECT_HASH = 'a'.repeat(64) as ProjectHash;

const PACKAGE_SESSION_DETAIL_TESTID = 'package-session-detail';
const TURN_LABEL_VALUE = 'detected';

const labels = vi.hoisted(() => ({ current: [] as SavedTurnLabel[] }));

vi.mock('@/lib/share/publishing', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/share/publishing')>()),
  ...(await import('@/test/fixtures/publishingIdle')).PUBLISHING_IDLE,
}));

vi.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(),
  usePathname: () => `/projects/${PROJECT_HASH}/sess-labels`,
  useRouter: () => ({ replace: vi.fn() }),
}));

let channelData: unknown;
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({ data: channelData, connected: true, error: null }),
}));

vi.mock('./lib/useEntryLabels', () => ({
  useEntryLabels: () => ({
    entryTypes: [],
    labelsByEntry: new Map([[2, labels.current]]),
    addLabel: vi.fn(),
  }),
}));

vi.mock('@/hooks/useTheme', () => ({
  useTheme: () => ({ theme: 'dark', setTheme: vi.fn(), toggle: vi.fn() }),
}));

vi.mock('@peasant-labs/fairtrade/graph', () => ({ TrajectoryGraph: () => null }));

vi.mock(import('@peasant-labs/fairtrade/ui'), async (importOriginal) => {
  const actual = await importOriginal();
  return {
    ...actual,
    TranscriptViewer: ((props: { renderTurnActions?: (turn: { index: number }) => React.ReactNode }) => (
      <div data-testid={PACKAGE_SESSION_DETAIL_TESTID}>
        {props.renderTurnActions?.({ index: 2 })}
      </div>
    )) as unknown as typeof actual.TranscriptViewer,
    adaptTranscript: ((payload: Record<string, unknown>) => ({
      turns: payload.turns ?? [],
    })) as unknown as typeof actual.adaptTranscript,
    computeAnalytics: (() => ({})) as unknown as typeof actual.computeAnalytics,
    annotateTranscript: (() => []) as unknown as typeof actual.annotateTranscript,
    computePersonalMedians: (() => undefined) as unknown as typeof actual.computePersonalMedians,
    prefilterTurns: ((turns: unknown) => turns) as unknown as typeof actual.prefilterTurns,
  };
});

function TestDetail() {
  const routeQuery = parseTranscriptRouteQuery(new URLSearchParams());
  if (!routeQuery) throw new Error('route query must be valid');
  return (
    <PublishProvider>
      <SessionDetailV2 sessionId="sess-labels" projectHash={PROJECT_HASH} projectName="alpha-project" routeQuery={routeQuery} />
    </PublishProvider>
  );
}

afterEach(() => {
  cleanup();
  channelData = undefined;
  labels.current = [];
});

describe('saved turn label chip identity', () => {
  it('keeps the value visible and names author and owner in title and data attributes', () => {
    const village = artifactIdentityCases.find((entry) => entry.name === 'village-with-username')!;
    const unknown = artifactIdentityCases.find((entry) => entry.name === 'unknown-withheld')!;
    labels.current = [{
      entryIndex: 2,
      typeId: 'quality.frustration_signal',
      typeName: 'Frustration Signal',
      value: TURN_LABEL_VALUE,
      id: 'a1',
      owner: village.identity,
      author: unknown.identity,
    }];
    channelData = {
      id: 'sess-labels',
      harness: 'claude-code',
      project: 'alpha-project',
      startTime: '2026-10-25T09:00:00Z',
      endTime: '2026-10-25T09:10:00Z',
      durationMins: 10,
      totalTokens: 0,
      tokensIn: 0,
      tokensOut: 0,
      turnCount: 1,
      toolCallCount: 0,
      turns: [{ index: 2, role: 'user', depth: 0, content: 'q', timestamp: '2026-10-25T09:00:00Z', toolCalls: [] }],
    };
    render(<TestDetail />);

    const chip = screen.getByText(TURN_LABEL_VALUE);
    expect(chip).toHaveClass('chip');
    expect(chip).toHaveAttribute('title', 'Frustration Signal · author withheld · owner @AliceExample');
    expect(chip).toHaveAttribute('data-author', 'author withheld');
    expect(chip).toHaveAttribute('data-owner', 'owner @AliceExample');
  });

  it('falls back to the type name alone when neither identity was projected', () => {
    labels.current = [{
      entryIndex: 2,
      typeId: 'quality.frustration_signal',
      typeName: 'Frustration Signal',
      value: TURN_LABEL_VALUE,
      id: 'a2',
    }];
    channelData = {
      id: 'sess-labels',
      harness: 'claude-code',
      project: 'alpha-project',
      startTime: '2026-10-25T09:00:00Z',
      endTime: '2026-10-25T09:10:00Z',
      durationMins: 10,
      totalTokens: 0,
      tokensIn: 0,
      tokensOut: 0,
      turnCount: 1,
      toolCallCount: 0,
      turns: [{ index: 2, role: 'user', depth: 0, content: 'q', timestamp: '2026-10-25T09:00:00Z', toolCalls: [] }],
    };
    render(<TestDetail />);

    const chip = screen.getByText(TURN_LABEL_VALUE);
    expect(chip).toHaveAttribute('title', 'Frustration Signal');
    expect(chip).not.toHaveAttribute('data-author');
    expect(chip).not.toHaveAttribute('data-owner');
  });
});
