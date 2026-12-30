import { render, screen, waitFor } from '@testing-library/react';
import { Harness } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { sessionCheckboxLabel } from '@/components/share/SessionPicker';
import { DISCOVERY_PATH } from '@/lib/api/discovery';
import { PublishProvider } from '@/contexts/PublishContext';
import * as useMockConfig from '@/hooks/useMockConfig';
import { loadNamedCases } from '@/test/namedCases';
import { buildGroupedSyncResponse, type GroupedSyncSessionSpec } from './testdata/grouped-sync';
import { ShareWizardClient } from './ShareWizardClient';

vi.mock('@/hooks/useMockConfig');
vi.mock('next/navigation', () => ({ useSearchParams: () => new URLSearchParams() }));

interface Case { name: string; sessions: Pick<GroupedSyncSessionSpec, 'sessionOrigin' | 'parentSessionId' | 'parentUnresolved'>[]; says: string }
const FIXTURE = 'src/app/share/testdata/project_counts.yaml';

describe('what a project lists on the publish page', () => {
  beforeEach(() => {
    vi.mocked(useMockConfig.useMockConfig).mockReturnValue({ config: { enabled: false, web: [], tui: [] }, loading: false, error: null, refetch: vi.fn() });
  });
  afterEach(() => { vi.unstubAllGlobals(); });

  it.each(loadNamedCases<Case>(FIXTURE))('$name', async ({ sessions, says }) => {
    const rows = sessions.map((session, index): GroupedSyncSessionSpec => ({
      id: `s-${index}`, harness: Harness.ClaudeCode, startTime: '2026-08-12T07:00:00Z', durationMins: 1, totalTokens: 10, turnCount: 2,
      project: 'orchard', projectHash: 'orchard', preview: 'water the seedlings', ...session,
    }));
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const { pathname } = new URL(input, 'http://mounted.test');
      if (pathname === LocalRoute.ListSyncSessionsGrouped.path()) return Response.json(buildGroupedSyncResponse(rows));
      if (pathname === DISCOVERY_PATH) return Response.json({
        items: rows.map(({ id }) => ({ sessionId: id, locationLabel: 'orchard', repositoryLocationId: 'location-1', branch: 'main', selectionStatus: 'selected' })),
      });
      return Response.json({ categories: [] });
    }));
    render(<PublishProvider><ShareWizardClient /></PublishProvider>);
    await waitFor(() => expect(document.querySelector('.share-project-count')).toHaveTextContent(new RegExp(`^${says}$`)));
    // Counted apart, and still there to pick.
    for (const { id } of rows) expect(screen.getByRole('checkbox', { name: sessionCheckboxLabel(id) })).toBeEnabled();
  });
});
