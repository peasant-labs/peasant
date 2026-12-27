import { displayProject } from '@/lib/quality/utils';
import { cleanup, screen, within } from '@testing-library/react';
import { renderList } from '@/test/renderList';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { Harness, PageSize } from '@peasant-labs/schema';
import { harnessName } from '@/lib/harnessName';
import { parseStrictYAML, requireExactFields, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { HomeGroupBy, ALL_HOME_COLUMNS } from '@/components/home/homeColumns';
import { RootSessionList } from '@/components/home/RootSessionList';
import { UNTITLED_NOTE } from '@/components/sessions/sessionRow';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import { AllSessions } from '@/components/sessions/AllSessions';
import { PUBLISH_FILTER_LABELS, type RootSessionRow } from '@/lib/home/publishState';
import type { useHomeSessions } from '@/hooks/useHomeSessions';

// The Home adapters mount Fairtrade's shared table. This fixture names the
// surfaces and the retired local markers, and the test proves both the rendered
// body and the adapter sources.

const NO_AUDIENCE = vi.hoisted(() => new Map());
vi.mock('@/hooks/usePublicationAudience', () => ({ usePublicationAudience: () => NO_AUDIENCE }));

type Surface = 'sessions' | 'flat';
interface AdapterCase {
  name: string;
  surface: Surface;
  sharedTable: boolean;
  localTable: boolean;
  marks: string[];
}

const casesSource = readFileSync(resolve(process.cwd(), 'src/app/testdata/home-adapter.yaml'), 'utf8');
const manifestSource = readFileSync(resolve(process.cwd(), 'src/app/testdata/home-adapter.manifest.yaml'), 'utf8');

const manifest = requireRecord(parseStrictYAML(manifestSource, 'home adapter manifest'), 'home adapter manifest');
requireExactRequiredFields(manifest, ['expectedCount', 'requiredNames', 'sources'], 'home adapter manifest');
const root = requireRecord(parseStrictYAML(casesSource, 'home adapter cases'), 'home adapter cases');
requireExactRequiredFields(root, ['requiredNames', 'cases'], 'home adapter cases');
if (!Array.isArray(root.cases)) throw new Error('home adapter cases must be a list');
const requiredNames = manifest.requiredNames as string[];
if (!Array.isArray(manifest.sources) || manifest.sources.length === 0) throw new Error('home adapter manifest must name its source files');

const cases = root.cases.map((value, index) => {
  const where = `home adapter cases[${index}]`;
  const row = requireRecord(value, where);
  requireExactFields(row, ['name', 'surface', 'sharedTable', 'localTable', 'marks'], where);
  if (!['sessions', 'flat'].includes(String(row.surface))) throw new Error(`${where}.surface is invalid`);
  if (typeof row.sharedTable !== 'boolean' || typeof row.localTable !== 'boolean') throw new Error(`${where} must state its table booleans`);
  if (!Array.isArray(row.marks) || row.marks.some((mark) => typeof mark !== 'string' || mark.length === 0)) throw new Error(`${where}.marks is invalid`);
  return row as unknown as AdapterCase;
});
requireUniqueNames(cases as unknown as Record<string, unknown>[], 'home adapter cases');
if (cases.length !== manifest.expectedCount) throw new Error('home adapter manifest expectedCount is wrong');
const names = cases.map((row) => row.name);
if (requiredNames.length !== names.length || requiredNames.some((name) => !names.includes(name))) {
  throw new Error('home adapter case names do not match their required names');
}

function sessionRow(id: string, autoPublish = false): RootSessionRow {
  return {
    sync: {
      id,
      harness: 'claude-code',
      projectName: 'fixture-project',
      projectHash: 'a'.repeat(64),
      hostSlug: 'fixture-host',
      startTime: '2026-10-15T10:00:00Z',
      durationMs: BigInt(60000),
      totalTokens: 10,
      turnCount: 2,
      model: 'fixture',
      syncStatus: 'new',
      previouslyPushed: false,
    },
    publication: { sessionId: id, state: 'unpublished', autoPublish, outsideSelection: false },
  } as unknown as RootSessionRow;
}

const ROWS = [sessionRow('root-1'), sessionRow('root-2')];
const NO_TITLES = new Map();
const VIEW = { groupBy: HomeGroupBy.Project, visibleColumns: ALL_HOME_COLUMNS, collapsed: [] };
const CLOSED: ReadonlySet<string> = new Set();

function HomeAdapter({ rows = ROWS, childGroups, expanded = CLOSED }: { rows?: RootSessionRow[]; childGroups?: ReadonlyMap<string, RootSessionRow[]>; expanded?: ReadonlySet<string> }) {
  const home = {
    expanded,
    loading: false,
    children: new Map(),
    rootPage: { items: rows, nextItems: [], page: 1, perPage: PageSize.P25, total: rows.length, revision: '0' },
    previousPage: null,
    toggle: () => {},
    retryChild: () => {},
    more: () => {},
  } as unknown as ReturnType<typeof useHomeSessions>;
  return (
    <RootSessionList
      projectName={displayProject}
      rows={rows}
      childGroups={childGroups}
      titles={NO_TITLES}
      previews={NO_TITLES}
      home={home}
      filter="all"
      page={1}
      pageSize={PageSize.P25}
      total={rows.length}
      viewState={VIEW}
      onCollapsedChange={() => {}}
      onPageChange={() => {}}
      onPageSizeChange={() => {}}
    />
  );
}

afterEach(cleanup);

describe('home adapters mount the shared table', () => {
  for (const testCase of cases) {
    it(testCase.name, () => {
      const { container } = renderList(testCase.surface === 'flat'
        ? <AllSessions title="every session" columns={DEFAULT_LIST_COLUMNS} sessions={[{ id: 'flat-1', harness: 'claude-code', startTime: '2026-10-15T10:00:00Z', durationMins: 1, toolCallCount: 0, totalTokens: 10, turnCount: 2, project: 'fixture-project', projectHash: 'a'.repeat(64) } as never]} />
        : <HomeAdapter />);
      if (testCase.sharedTable) expect(container.querySelector('.libt-table')).not.toBeNull();
      if (!testCase.localTable) expect(container.querySelector('.home-table')).toBeNull();
      for (const mark of testCase.marks) {
        expect(container.querySelector(`.${mark}`), mark).toBeNull();
      }
    });
  }

  it('a row says its own status again when its project stops saying it for every session', () => {
    const rows = [sessionRow('root-1', true)];
    const childGroups = new Map([['root-1', [sessionRow('child-1')]]]);
    const { container, rerender } = renderList(<HomeAdapter rows={rows} childGroups={childGroups} />);
    const said = () => ({
      project: container.querySelector('[data-row-kind="group"]')?.textContent?.includes(PUBLISH_FILTER_LABELS.auto),
      row: container.querySelector('[data-row-key="root-1"]')?.textContent?.includes(PUBLISH_FILTER_LABELS.auto),
    });
    expect(said()).toEqual({ project: true, row: false });
    // Only the opened subagent changes: it doesn't publish on its own, so the project no longer speaks for all.
    rerender(<HomeAdapter rows={rows} childGroups={childGroups} expanded={new Set(['root-1'])} />);
    expect(said()).toEqual({ project: false, row: true });
  });

  it('a title is one link held to two lines, and an untitled session says so in that link', () => {
    const { container } = renderList(<HomeAdapter rows={[sessionRow('root-1')]} />);
    const title = container.querySelector('.trow-title');
    expect(title?.children).toHaveLength(1);
    expect(title).toHaveClass('trow-short');
    expect(screen.getByRole('link', { name: `root-1 ${UNTITLED_NOTE}` })).toBe(title?.firstElementChild);
  });

  it('says the harness of a session the way the row shows it', () => {
    renderList(<AllSessions title="every session" columns={DEFAULT_LIST_COLUMNS} sessions={[{ id: 'flat-1', harness: 'claude-code', startTime: '2026-10-15T10:00:00Z', durationMins: 1, toolCallCount: 0, totalTokens: 10, turnCount: 2, project: 'fixture-project', projectHash: 'a'.repeat(64) } as never]} />);
    const cell = screen.getByRole('link', { name: `flat-1 ${UNTITLED_NOTE}` }).closest('td') as HTMLElement;
    expect(within(cell).getByRole('img', { name: new RegExp(`^${harnessName(Harness.ClaudeCode)}$`, 'i') })).toBeInTheDocument();
  });

  it('the adapter sources carry no retired local table marker', () => {
    const marks = new Set(cases.flatMap((testCase) => testCase.marks));
    for (const source of manifest.sources as string[]) {
      const text = readFileSync(resolve(process.cwd(), source), 'utf8');
      for (const mark of marks) {
        expect(text.includes(mark), `${source} still names ${mark}`).toBe(false);
      }
    }
  });
});
