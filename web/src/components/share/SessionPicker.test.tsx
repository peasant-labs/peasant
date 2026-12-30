import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { useState } from 'react';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { parse } from 'yaml';
import { describe, expect, it } from 'vitest';
import { SessionPicker, SessionPickerLabels, sessionCheckboxLabel } from './SessionPicker';
import type { ShareHierarchySession } from '@/lib/share/types';

interface PickerFixture {
  largeHistory: {
    projects: number;
    locationsPerProject: number;
    branchesPerLocation: number;
    sessionsPerBranch: number;
    unavailableEvery: number;
    expectedSessions: number;
  };
  interactions: {
    leaf: { sessionId: string; expectedBranchSelectable: number; expectedBranchTokens: number; projectLabel: string; locationLabel: string; branchLabel: string };
    disabled: { sessionId: string };
  };
  chooser: {
    requiredNames: string[];
    sessions: { id: string; project: string; provider: ShareHierarchySession['provider']; status: ShareHierarchySession['shareStatus']; turns: number; title?: string; preview: string }[];
    labels: Record<string, { turns: string; status: string }>;
    cases: { name: string; search?: string; status?: string; listed: string[] }[];
  };
  tally: { requiredNames: string[]; cases: { name: string; sessions: Record<string, number>; members?: Record<string, number>; picked: string[]; says: string }[] };
  projectNames: { requiredNames: string[]; cases: { name: string; projects: string[]; search?: string; shown: string[] }[] };
}

const fixture = parse(readFileSync(resolve(process.cwd(), 'src/lib/share/testdata/session_picker.yaml'), 'utf8')) as PickerFixture;

function loadLargeHistory(): ShareHierarchySession[] {
  const config = fixture.largeHistory;
  const sessions: ShareHierarchySession[] = [];
  for (let project = 0; project < config.projects; project++) {
    for (let location = 0; location < config.locationsPerProject; location++) {
      for (let branch = 0; branch < config.branchesPerLocation; branch++) {
        for (let index = 0; index < config.sessionsPerBranch; index++) {
          const ordinal = sessions.length;
          sessions.push({
            id: `session-${project}-${location}-${branch}-${index}`,
            provider: 'claude-code', projectName: `project-${project}`, projectHash: `hash-${project}`,
            hostSlug: 'fixture-host', startTime: '2026-08-12T00:00:00Z', durationMins: 1,
            totalTokens: ordinal + 1, conversationTurns: 1, model: 'fixture-model',
            shareStatus: ordinal % config.unavailableEvery === 0 ? 'shared' : 'new', preview: `fixture prompt ${ordinal}`,
            locationLabel: `workspace-${project}-${location}`, repositoryLocationId: `location-${project}-${location}`,
            branch: `branch-${branch}`,
          });
        }
      }
    }
  }
  if (sessions.length !== config.expectedSessions) throw new Error(`session picker fixture generated ${sessions.length} sessions; expected ${config.expectedSessions}`);
  return sessions;
}

function MountedPicker({ sessions }: { sessions: ShareHierarchySession[] }) {
  const [selectedIds, setSelectedIds] = useState(new Set<string>());
  return <SessionPicker sessions={sessions} selectedIds={selectedIds} onSelectionChange={setSelectedIds} onNext={() => undefined} onFooterActionsChange={() => undefined} />;
}

describe('SessionPicker large-history interactions', () => {
  it('preserves leaf and ancestor tri-state semantics over a long history', async () => {
    render(<MountedPicker sessions={loadLargeHistory()} />);
    const leaf = screen.getByRole('checkbox', { name: sessionCheckboxLabel(fixture.interactions.leaf.sessionId) });
    const project = screen.getByRole('checkbox', { name: fixture.interactions.leaf.projectLabel });
    const location = screen.getByRole('checkbox', { name: fixture.interactions.leaf.locationLabel });
    const locationSection = screen.getByRole('region', { name: SessionPickerLabels.location('workspace-0-0') });
    const branch = within(locationSection).getByRole('checkbox', { name: fixture.interactions.leaf.branchLabel });
    const disabled = screen.getByRole('checkbox', { name: sessionCheckboxLabel(fixture.interactions.disabled.sessionId) });

    expect(disabled).toBeDisabled();

    await userEvent.click(leaf);
    await waitFor(() => expect(leaf).toBeChecked());
    expect(project).toHaveAttribute('aria-checked', 'mixed');
    expect(location).toHaveAttribute('aria-checked', 'mixed');
    expect(branch).toHaveAttribute('aria-checked', 'mixed');

    await userEvent.click(branch);
    await waitFor(() => expect(branch).toBeChecked());
    expect(project).toHaveAttribute('aria-checked', 'mixed');
    expect(location).toHaveAttribute('aria-checked', 'mixed');
    expect(document.querySelector('.gms-tally')?.textContent).toBe(`${fixture.interactions.leaf.expectedBranchSelectable} selected, ${fixture.interactions.leaf.expectedBranchTokens} tokens`);
  });
});

describe('the publish chooser list', () => {
  const { chooser } = fixture;
  const sessions: ShareHierarchySession[] = chooser.sessions.map((row) => ({
    id: row.id, provider: row.provider, projectName: row.project, projectHash: `hash-${row.project}`, hostSlug: 'fixture-host',
    startTime: '2026-08-12T00:00:00Z', durationMins: 1, totalTokens: 100, conversationTurns: row.turns, model: 'fixture-model',
    shareStatus: row.status, title: row.title, preview: row.preview, locationLabel: 'workspace', repositoryLocationId: `location-${row.project}`, branch: 'main',
  }));
  const listed = () => screen.queryAllByRole('checkbox', { name: SessionPickerLabels.AnySession }).map((box) => box.getAttribute('aria-label')!.replace(SessionPickerLabels.AnySession, ''));

  it('names its fixture cases', () => {
    expect(chooser.cases.map((row) => row.name).sort()).toEqual([...chooser.requiredNames].sort());
  });

  it('says turns and publish state on each row, and draws no level that adds nothing', () => {
    render(<MountedPicker sessions={sessions} />);
    for (const [id, label] of Object.entries(chooser.labels)) {
      const row = screen.getByRole('checkbox', { name: sessionCheckboxLabel(id) }).closest('.share-session') as HTMLElement;
      expect(within(row).getByText(label.turns)).toBeInTheDocument();
      expect(within(row).getByText(label.status)).toBeInTheDocument();
    }
    // One location with one branch: the project row already says where it is.
    expect(screen.queryByRole('region', { name: SessionPickerLabels.location('workspace') })).toBeNull();
    expect(screen.queryByRole('region', { name: SessionPickerLabels.branch('main') })).toBeNull();
    // Every session is in the list: there is nothing to ask for more of.
    expect(listed().sort()).toEqual(sessions.map((session) => session.id).sort());
  });

  for (const testCase of chooser.cases) {
    it(testCase.name, async () => {
      render(<MountedPicker sessions={sessions} />);
      if (testCase.search) await userEvent.type(screen.getByRole('searchbox', { name: SessionPickerLabels.Search }), testCase.search);
      if (testCase.status) {
        await userEvent.click(screen.getByRole('button', { name: SessionPickerLabels.Filters }));
        await userEvent.click(screen.getByRole('menuitemradio', { name: testCase.status }));
      }
      expect(listed()).toEqual(testCase.listed);
      expect(screen.queryByText(SessionPickerLabels.NoMatch) !== null).toBe(testCase.listed.length === 0);
    });
  }

  it('selects only what the search lists, and keeps a pick the search hides', async () => {
    render(<MountedPicker sessions={sessions} />);
    const tally = () => document.querySelector('.gms-tally')!.textContent;
    await userEvent.click(screen.getByRole('checkbox', { name: sessionCheckboxLabel('s-round') }));
    const search = screen.getByRole('searchbox', { name: SessionPickerLabels.Search });
    await userEvent.type(search, 'pricing');
    await userEvent.click(screen.getByRole('button', { name: SessionPickerLabels.SelectAll }));
    // s-footer is published, so it cannot be picked.
    expect(tally()).toContain('2 selected');
    await userEvent.click(screen.getByRole('button', { name: SessionPickerLabels.DeselectAll }));
    expect(tally()).toContain('1 selected');
    await userEvent.clear(search);
    expect(screen.getByRole('checkbox', { name: sessionCheckboxLabel('s-round') })).toBeChecked();
  });

  it('closes and opens a project without dropping its picks', async () => {
    render(<MountedPicker sessions={sessions} />);
    await userEvent.click(screen.getByRole('checkbox', { name: SessionPickerLabels.project('ledger') }));
    const toggle = screen.getByRole('button', { name: SessionPickerLabels.projectRow('ledger', 2) });
    await userEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(listed()).toEqual(['s-footer', 's-hero']);
    expect(document.querySelector('.gms-tally')!.textContent).toContain('2 selected');
    await userEvent.click(toggle);
    expect(screen.getByRole('checkbox', { name: sessionCheckboxLabel('s-export') })).toBeChecked();
  });
});

describe('what the publish chooser calls a project', () => {
  const { cases, requiredNames } = fixture.projectNames;

  it('names its fixture cases', () => {
    expect(cases.map((row) => row.name).sort()).toEqual([...requiredNames].sort());
  });

  it.each(cases)('$name', async ({ projects, search, shown }) => {
    const sessions = projects.map((projectName, index): ShareHierarchySession => ({
      id: `s-${index}`, provider: 'claude-code', projectName, projectHash: `hash-${index}`, hostSlug: 'fixture-host',
      startTime: '2026-08-12T00:00:00Z', durationMins: 1, totalTokens: 100, conversationTurns: 1, model: 'fixture-model',
      shareStatus: 'new', preview: 'water the seedlings', locationLabel: 'workspace', repositoryLocationId: `location-${index}`, branch: 'main',
    }));
    render(<MountedPicker sessions={sessions} />);
    if (search) await userEvent.type(screen.getByRole('searchbox', { name: SessionPickerLabels.Search }), search);
    expect([...document.querySelectorAll('.share-project-name')].map((name) => name.textContent)).toEqual(shown);
    for (const name of shown) expect(screen.getByRole('checkbox', { name: SessionPickerLabels.project(name) })).toBeEnabled();
  });
});

describe('the tokens of the picked sessions', () => {
  const { cases, requiredNames } = fixture.tally;
  const session = ([id, totalTokens]: [string, number]): ShareHierarchySession => ({
    id, provider: 'claude-code', projectName: 'orchard', projectHash: 'hash-orchard', hostSlug: 'fixture-host',
    startTime: '2026-08-12T00:00:00Z', durationMins: 1, totalTokens, conversationTurns: 1, model: 'fixture-model',
    shareStatus: 'new', preview: 'water the seedlings', locationLabel: 'workspace', repositoryLocationId: 'location-1', branch: 'main',
  });

  it('names its fixture cases', () => {
    expect(cases.map((row) => row.name).sort()).toEqual([...requiredNames].sort());
  });

  it.each(cases)('$name', ({ sessions, members = {}, picked, says }) => {
    render(<SessionPicker
      sessions={Object.entries(sessions).map(session)}
      memberSessions={new Map(Object.entries(members).map((member) => [member[0], session(member)]))}
      selectedIds={new Set(picked)}
      onSelectionChange={() => undefined}
      onNext={() => undefined}
      onFooterActionsChange={() => undefined}
    />);
    expect(document.querySelector('.gms-tally')).toHaveTextContent(new RegExp(`^${says}$`));
  });
});
