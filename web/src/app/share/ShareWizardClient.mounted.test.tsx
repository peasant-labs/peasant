import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import YAML from 'yaml';
import { zSyncPushRequest } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { PushStepLabels } from '@/components/share/PushStep';
import { RedactionStepLabels } from '@/components/share/RedactionStep';
import { SessionPickerLabels } from '@/components/share/SessionPicker';
import fixtureSource from './testdata/mounted-share.yaml?raw';
import { buildGroupedSyncResponse } from './testdata/grouped-sync';
import { ShareWizardClient } from './ShareWizardClient';
import { PublishProvider } from '@/contexts/PublishContext';
import { hiddenDetails } from '@/lib/share/hiddenDetails';
import * as useMockConfig from '@/hooks/useMockConfig';

vi.mock('@/hooks/useMockConfig');
vi.mock('next/navigation', () => ({ useSearchParams: () => new URLSearchParams() }));

type SessionRow = Record<'id' | 'harness' | 'project' | 'projectHash' | 'startTime' | 'preview' | 'shareStatus', string> & Record<'durationMins' | 'totalTokens' | 'turnCount' | 'toolCallCount', number> & { title?: string };
type DiscoveryRow = Record<'sessionId' | 'locationLabel' | 'repositoryLocationId' | 'branch' | 'selectionStatus', string>;
interface InvalidCase { name: string; operation: 'remove' | 'duplicate' | 'malformed' | 'unknown-status'; sessionId: string }
interface Fixture { sessions: SessionRow[]; items: DiscoveryRow[]; invalidCases: InvalidCase[] }

function loadFixture(): Fixture {
  const parsed: unknown = YAML.parse(fixtureSource);
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('mounted Share fixture must be an object');
  const root = parsed as Record<string, unknown>;
   if (Object.keys(root).sort().join(',') !== 'invalidCases,items,sessions' || !Array.isArray(root.sessions) || root.sessions.length !== 8 || !Array.isArray(root.items) || root.items.length !== 9 || !Array.isArray(root.invalidCases) || root.invalidCases.length !== 4) throw new Error('mounted Share fixture must contain exactly eight sessions, nine discovery items, and four invalid cases');
  return root as unknown as Fixture;
}

const fixture = loadFixture();
const response = (body: unknown) => Response.json(body);

function syncStatusFor(shareStatus: string): 'new' | 'updated' | 'synced' | 'held' {
  if (shareStatus === 'updated') return 'updated';
  if (shareStatus === 'shared') return 'synced';
  if (shareStatus === 'new') return 'new';
  return 'held';
}

function groupedSyncPayload() {
  return buildGroupedSyncResponse(fixture.sessions.map((session) => ({
    id: session.id,
    harness: session.harness,
    startTime: session.startTime,
    durationMins: session.durationMins,
    totalTokens: session.totalTokens,
    turnCount: session.turnCount,
    toolCallCount: session.toolCallCount,
    project: session.project,
    projectHash: session.projectHash,
    preview: session.preview,
    title: session.title,
    syncStatus: syncStatusFor(session.shareStatus),
  })));
}

function installFetch(items: unknown = fixture.items, redactionsGate: Promise<void> = Promise.resolve()) {
  // Routed by EXACT path, never by containment. Containment dispatch is first
  // match wins, so a sessions-adjacent route would be swallowed by the sessions
  // arm and answered with the discovery list — and a test asserting the other
  // route was reached would pass without it existing.
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const { pathname } = new URL(url, 'http://mounted.test');
    switch (pathname) {
      case LocalRoute.ListSyncSessionsGrouped.path():
        return response(groupedSyncPayload());
      case '/api/v1/web/discovery':
        return response({ items });
      case LocalRoute.GetSyncRedactions.path():
        await redactionsGate;
        return response({ total: 0, categories: [] });
      case LocalRoute.ListVillageCollectives.path():
        return response({ collectives: [] });
      case LocalRoute.PushSyncSessions.path():
        return response({
          new: 4, updated: 0, skipped: 0, errors: 0,
          sessions: zSyncPushRequest.parse(JSON.parse(String(init?.body))).sessionIds.map((sessionId) => ({ sessionId, status: 'new' })),
        });
      default:
        throw new Error(`unexpected mounted Share fetch: ${url} ${init?.method ?? 'GET'}`);
    }
  });
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

describe('mounted Share production boundary', () => {
  beforeEach(() => {
    vi.mocked(useMockConfig.useMockConfig).mockReturnValue({ config: { enabled: false, web: [], tui: [] }, loading: false, error: null, refetch: vi.fn() });
  });
  afterEach(() => { vi.unstubAllGlobals(); vi.clearAllMocks(); });

  it('decodes, joins, groups, tri-state selects eligible IDs, and submits them through PushStep', async () => {
    let releaseRedactions!: () => void;
    const redactionsGate = new Promise<void>((resolve) => { releaseRedactions = resolve; });
    const fetchMock = installFetch(fixture.items, redactionsGate);
    const user = userEvent.setup();
    render(<PublishProvider><ShareWizardClient /></PublishProvider>);
    const projects = await screen.findAllByRole('region', { name: 'project alpha' });
    expect(projects).toHaveLength(2);
    const project = projects.find((candidate) => within(candidate).queryByRole('checkbox', { name: 'select session sess-new' }))!;
    const otherProject = projects.find((candidate) => candidate !== project)!;
    expect(within(project).getAllByRole('region', { name: 'repository location same label' })).toHaveLength(2);
    expect(within(otherProject).getAllByRole('region', { name: 'repository location same label' })).toHaveLength(2);
    const projectBox = within(project).getByRole('checkbox', { name: 'select project alpha' }) as HTMLInputElement;
    const otherProjectBox = within(otherProject).getByRole('checkbox', { name: 'select project alpha' }) as HTMLInputElement;
    expect(projectBox).not.toBeChecked();
    const locations = within(project).getAllByRole('region', { name: 'repository location same label' });
    const repository = locations.find((candidate) => within(candidate).queryByRole('checkbox', { name: 'select session sess-repo-feature' }))!;
    const repositoryBox = within(repository).getByRole('checkbox', { name: 'select repository location same label' }) as HTMLInputElement;
    const mainBranch = within(repository).getByRole('region', { name: 'branch main' });
    const featureBranch = within(repository).getByRole('region', { name: 'branch feature' });
    const mainBox = within(mainBranch).getByRole('checkbox', { name: 'select branch main' }) as HTMLInputElement;
    const featureBox = within(featureBranch).getByRole('checkbox', { name: 'select branch feature' }) as HTMLInputElement;
    await user.click(mainBox);
    expect(within(mainBranch).getByRole('checkbox', { name: 'select session sess-new' })).toBeChecked();
    expect(within(mainBranch).getByRole('checkbox', { name: 'select session sess-repo-main' })).toBeChecked();
    expect(within(featureBranch).getByRole('checkbox', { name: 'select session sess-repo-feature' })).not.toBeChecked();
    expect(mainBox).toBeChecked();
    expect(featureBox).not.toBeChecked();
    expect(repositoryBox).toHaveAttribute('aria-checked', 'mixed');
    expect(projectBox).toHaveAttribute('aria-checked', 'mixed');
    await user.click(repositoryBox);
    expect(repositoryBox).toBeChecked();
    expect(featureBox).toBeChecked();
    await user.click(repositoryBox);
    expect(repositoryBox).not.toBeChecked();
    await user.click(projectBox);
    expect(projectBox).toBeChecked();
    expect(within(otherProject).getByRole('checkbox', { name: 'select session sess-shared' })).toBeDisabled();
    expect(otherProjectBox).not.toBeChecked();
    for (const id of ['sess-held']) expect(within(otherProject).getByRole('checkbox', { name: `select session ${id}` })).toBeDisabled();
    await user.click(otherProjectBox);
    const footer = document.querySelector('.swz-foot') as HTMLElement;
    expect(within(footer).getByRole('button', { name: SessionPickerLabels.Next })).toBeEnabled();
    expect(screen.getAllByRole('button', { name: SessionPickerLabels.Next })).toHaveLength(1);
    // Choose leads straight to Redact: there is no labels step to skip.
    await user.click(within(footer).getByRole('button', { name: SessionPickerLabels.Next }));
    await waitFor(() => expect(within(footer).getByRole('button', { name: RedactionStepLabels.Next })).toBeDisabled());
    expect(screen.queryByRole('button', { name: 'Skip' })).not.toBeInTheDocument();
    releaseRedactions();
    const review = await screen.findByRole('region', { name: 'redaction review' });
    expect(within(review).queryByRole('group', { name: 'redaction level' })).not.toBeInTheDocument();
    expect(screen.queryByText('minimal', { exact: true })).not.toBeInTheDocument();
    expect(screen.queryByText('maximum', { exact: true })).not.toBeInTheDocument();
    const continueRedaction = await waitFor(() => {
      const action = within(footer).getByRole('button', { name: RedactionStepLabels.Next });
      expect(action).toBeEnabled();
      return action;
    });
    expect(screen.getAllByRole('button', { name: RedactionStepLabels.Next })).toHaveLength(1);
    await user.click(continueRedaction);
    // The scans of the Redact step carry over: each session says what it has hidden.
    expect(await screen.findAllByText(hiddenDetails(0))).toHaveLength(4);
    // No collective is needed to publish.
    expect(await screen.findByText('only you can read the new ones until you add a collective. an update keeps its readers.')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: PushStepLabels.Publish }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining(LocalRoute.PushSyncSessions.path()), expect.objectContaining({ body: JSON.stringify({ sessionIds: ['sess-new', 'sess-updated', 'sess-repo-main', 'sess-repo-feature'], redactionLevel: 'standard' }) })));
    expect(await screen.findByRole('heading', { name: '4 published' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: PushStepLabels.OpenOnline })).toHaveAttribute('href', 'https://village.peasantlabs.org');
  });

  it('names each session by its stored title, else its first message, in the case it was written', async () => {
    installFetch();
    render(<PublishProvider><ShareWizardClient /></PublishProvider>);
    for (const session of fixture.sessions) {
      const box = await screen.findByRole('checkbox', { name: `select session ${session.id}` });
      expect(box.closest('.share-session')!.querySelector('.share-session-title')).toHaveTextContent(new RegExp(`^${session.title ?? session.preview}$`));
    }
  });

  it.each(fixture.invalidCases)('fails closed for $name discovery metadata', async ({ operation, sessionId }) => {
    const target = fixture.items.find((row) => row.sessionId === sessionId)!;
    const items: unknown[] = operation === 'remove'
      ? fixture.items.filter((row) => row !== target)
      : operation === 'duplicate'
        ? [...fixture.items, target]
        : fixture.items.map((row) => row === target
          ? operation === 'malformed' ? { ...row, locationLabel: 7 } : { ...row, selectionStatus: 'unknown' }
          : row);
    installFetch(items);
    render(<PublishProvider><ShareWizardClient /></PublishProvider>);
    expect(await screen.findByText(/discovery|metadata|duplicate|locationLabel/i)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'try again' })).toBeInTheDocument();
  });
});
