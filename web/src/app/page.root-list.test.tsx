import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import HomePage from './page';
import { SHARE_CHOOSE_LABEL, SHARE_CHOOSE_ROUTE } from '@/lib/share/entry';
vi.mock('@/contexts/PublishContext', () => ({ usePublishState: () => ({ settled: stableSettled }) }));
const stableSettled = new Map();
import type { DecodedProjectSummariesPayload } from '@/lib/api/map';
import { ALPHA_HASH, BETA_HASH, makeSession } from '@/app/review/[[...segments]]/test-fixtures';
import { formatMinutes } from '@/lib/home/rootStats';
import { formatRelative } from '@/app/review/[[...segments]]/format';
import { choiceRows, columnChoices, showView, toggleColumn } from '@/test/homeMenus';
import { HomeColumn } from '@/components/home/homeColumns';
import { UNTITLED_NOTE } from '@/components/sessions/sessionRow';
import { GroupedSessionsLabels } from '@/components/sessions/GroupedSessionsSection';
import { readHomeDeviceView } from '@/lib/home/deviceView';
import { listedOwnerCases, unlistedOwnerCases } from '@/test/fixtures/localOwner';
import { ArtifactIdentityTestId } from '@/lib/identity/ArtifactIdentityLine';
import { BrowseView, HomeShow } from '@/lib/home/viewState';
import type { LocalArtifactIdentity } from '@peasant-labs/schema';
import {
  parseStrictYAML,
  requireExactFields,
  requireExactRequiredFields,
  requireRecord,
  requireUniqueNames,
} from '@/test/strictYaml';

// The root page's session list, mounted: the real publications client decodes
// what a stubbed fetch serves for GET /api/v1/sync/sessions and
// GET /api/v1/publications, and the counts and rows are read off the page.

vi.mock('next/navigation', () => ({ useRouter: () => ({ push: vi.fn() }) }));

// One payload per WebSocket topic; a subscription reads its own topic.
const topics: Record<string, unknown> = {};
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: (subs: unknown) => {
    const first = Array.isArray(subs) ? subs[0] : subs;
    const topic = typeof first === 'string' ? first : (first as { topic: string }).topic;
    return { data: topics[topic], connected: true, error: null, errorCode: undefined };
  },
}));

const api = vi.hoisted(() => ({
  fetchProjectSummaries: vi.fn<() => Promise<DecodedProjectSummariesPayload>>(),
  cachedProjectSummaries: () => null,
}));
vi.mock('@/lib/api/map', () => api);

const PROJECTS = {
  alpha: { name: 'alpha-project', hash: ALPHA_HASH },
  beta: { name: 'beta-project', hash: BETA_HASH },
} as const;
type ProjectKey = keyof typeof PROJECTS;

const FILTER_LABELS = {
  all: 'all',
  notPublished: 'not published',
  published: 'published',
  auto: 'automatic publishing on',
} as const;
type CountKey = keyof typeof FILTER_LABELS;
const FILTER_KEYS: Record<string, CountKey> = {
  all: 'all',
  'not-published': 'notPublished',
  published: 'published',
  auto: 'auto',
};

/** The name of an untitled row's link. Its note is out of the flow, so a space comes before it. */
const untitledLink = (title: string) => `${title} ${UNTITLED_NOTE}`;

interface SessionSpec {
  id: string;
  count?: number;
  totalTokens?: number;
  chainLength?: number;
  project: ProjectKey;
  /** Another recorded name than the project's own. */
  projectName?: string;
  syncStatus: 'new' | 'updated' | 'synced';
  state: 'unpublished' | 'published';
  autoPublish?: boolean;
  audience?: number;
  audienceStatuses?: ('approved' | 'pending')[];
  outsideSelection?: boolean;
  publication?: boolean;
  parentSessionId?: string;
  parentUnresolved?: boolean;
  title?: string;
  preview?: string;
  turnCount?: number;
  durationMs?: number;
  startTime?: string;
  owner?: LocalArtifactIdentity;
}

interface FilterCase {
  name: string;
  readState?: 'pending' | 'error';
  expectedSessions?: null;
  sessions: SessionSpec[];
  filter: string;
  expectedCounts: Record<CountKey, number>;
  expectedRows: string[];
  expectedPages?: number[];
  expectedLabels?: Record<string, string>;
  expectedNotes?: string[];
  expectedGroups?: string[];
  steps?: { expand?: string; children: string[]; groups?: string[]; refresh?: boolean; filter?: string }[];
  childLabels?: Record<string, string>;
  searchChild?: string;
}

const REQUIRED_NAMES = [
  'pending-root-read-omits-session-stat',
  'failed-root-read-omits-session-stat',
  'all-counts',
  'not-published-counts',
  'published-counts',
  'auto-counts',
  'outside-selection-still-browsable',
  'next-page',
  'pending-collectives-cannot-read',
  'parent-visible-child-grouped',
  'recursive-family-and-refresh',
  'deep-family-expands-one-level-at-a-time',
  'snapshot-and-evidence-children-with-absent-parents-hidden',
  'unresolved-child-hidden',
  'cache-only-child-grouped',
  'filtered-parent-omits-child',
  'selection-metadata-does-not-hide-family',
  'fork-without-markers-top-level',
  'paging-keeps-child-with-parent',
  'child-search-keeps-publish-label',
] as const;

function loadFilterCases(): FilterCase[] {
  const source = readFileSync(resolve(process.cwd(), 'src/app/testdata/root-publish-filters.yaml'), 'utf8');
  const root = requireRecord(parseStrictYAML(source, 'root publish filters fixture'), 'root publish filters fixture');
  requireExactRequiredFields(root, ['requiredNames', 'cases'], 'root publish filters fixture');
  if (!Array.isArray(root.requiredNames) || [...root.requiredNames].sort().join() !== [...REQUIRED_NAMES].sort().join()) {
    throw new Error(`root publish filters fixture requiredNames must be exactly ${REQUIRED_NAMES.join(', ')}`);
  }
  if (!Array.isArray(root.cases)) throw new Error('root publish filters fixture cases must be a list');
  const cases = root.cases.map((value, index) => requireRecord(value, `root publish filters fixture.cases[${index}]`));
  requireUniqueNames(cases, 'root publish filters fixture.cases');
  cases.forEach((testCase, index) => {
    const where = `root publish filters fixture.cases[${index}]`;
    requireExactFields(testCase, ['name', 'readState', 'expectedSessions', 'sessions', 'filter', 'expectedCounts', 'expectedRows', 'expectedPages', 'expectedLabels', 'expectedNotes', 'expectedGroups', 'steps', 'childLabels', 'searchChild'], where);
    if (testCase.readState !== undefined && (!['pending', 'error'].includes(String(testCase.readState)) || testCase.expectedSessions !== null)) {
      throw new Error(`${where}: an unavailable root read must name pending or error and expect null sessions`);
    }
    if (testCase.steps !== undefined) {
      if (!Array.isArray(testCase.steps)) throw new Error(`${where}.steps must be a list`);
      for (const step of testCase.steps) requireExactFields(requireRecord(step, where), ['expand', 'children', 'groups', 'refresh', 'filter'], where);
    }
    for (const field of ['name', 'sessions', 'filter', 'expectedCounts', 'expectedRows']) {
      if (!(field in testCase)) throw new Error(`${where} is missing ${field}`);
    }
    if (!(String(testCase.filter) in FILTER_KEYS)) throw new Error(`${where}.filter ${String(testCase.filter)} is not a filter`);
    requireExactRequiredFields(requireRecord(testCase.expectedCounts, `${where}.expectedCounts`), Object.keys(FILTER_LABELS), `${where}.expectedCounts`);
    if (!Array.isArray(testCase.sessions)) throw new Error(`${where}.sessions must be a list`);
    testCase.sessions.forEach((session, sessionIndex) => {
      const at = `${where}.sessions[${sessionIndex}]`;
      const spec = requireRecord(session, at);
      requireExactFields(spec, ['id', 'count', 'chainLength', 'project', 'syncStatus', 'state', 'autoPublish', 'audience', 'audienceStatuses', 'outsideSelection', 'publication', 'parentSessionId', 'parentUnresolved', 'title', 'preview', 'turnCount', 'durationMs', 'startTime'], at);
      if (spec.chainLength !== undefined && (!Number.isSafeInteger(spec.chainLength) || Number(spec.chainLength) < 2 || spec.count !== undefined || spec.parentSessionId !== undefined)) {
        throw new Error(`${at}.chainLength must be an integer >= 2 on a root without count or parentSessionId`);
      }
      if (!(String(spec.project) in PROJECTS)) throw new Error(`${at}.project must be alpha or beta`);
      if (!['new', 'updated', 'synced'].includes(String(spec.syncStatus))) throw new Error(`${at}.syncStatus is invalid`);
      if (!['unpublished', 'published'].includes(String(spec.state))) throw new Error(`${at}.state is invalid`);
    });
  });
  const names = cases.map((testCase) => testCase.name);
  const missing = REQUIRED_NAMES.filter((name) => !names.includes(name));
  const unknown = names.filter((name) => !(REQUIRED_NAMES as readonly unknown[]).includes(name));
  if (missing.length || unknown.length) {
    throw new Error(`root publish filters fixture must hold exactly the required cases; missing ${missing.join(', ') || 'none'}, unknown ${unknown.join(', ') || 'none'}`);
  }
  return cases as unknown as FilterCase[];
}

/** Expand fixture repetitions and predecessor-linked chains into served session rows. */
function expand(specs: SessionSpec[]): SessionSpec[] {
  return specs.flatMap((spec) =>
    spec.chainLength
      ? Array.from({ length: spec.chainLength }, (_, index) => ({ ...spec, id: `${spec.id}-${index}`, parentSessionId: index ? `${spec.id}-${index - 1}` : undefined, chainLength: undefined }))
      : spec.count && spec.count > 1
      ? Array.from({ length: spec.count }, (_, index) => ({ ...spec, id: `${spec.id}-${String(index).padStart(2, '0')}`, count: undefined }))
      : [spec],
  );
}

function uuid(prefix: string, index: number): string {
  return `${prefix}-0000-4000-8000-${String(index).padStart(12, '0')}`;
}

function syncRow(spec: SessionSpec, index: number) {
  const project = PROJECTS[spec.project];
  return {
    id: spec.id,
    harness: 'claude-code',
    projectName: spec.projectName ?? project.name,
    projectHash: project.hash,
    hostSlug: 'fixture-host',
    startTime: spec.startTime ?? new Date(Date.UTC(2026, 5, 1) - index * 3_600_000).toISOString(),
    durationMs: spec.durationMs ?? 25 * 60_000,
    totalTokens: spec.totalTokens ?? 12_000,
    turnCount: spec.turnCount ?? 8,
    model: 'fixture-model',
    syncStatus: spec.syncStatus,
    previouslyPushed: spec.state === 'published',
    parentSessionId: spec.parentSessionId,
    parentUnresolved: spec.parentUnresolved,
    ...(spec.owner ? { owner: spec.owner } : {}),
  };
}

function publicationRow(spec: SessionSpec, index: number, withAudience: boolean) {
  const published = spec.state === 'published';
  return {
    sessionId: spec.id,
    state: spec.state,
    autoPublish: spec.autoPublish ?? false,
    outsideSelection: spec.outsideSelection ?? false,
    ...(published
      ? {
          transcriptId: uuid('00000000', index),
          transcriptUrl: `https://village.example/transcripts/${index}`,
          publishedAt: '2026-06-01T10:00:00Z',
        }
      : {}),
    ...(published && withAudience
      ? {
          public: false,
          audience: Array.from({ length: spec.audience ?? 0 }, (_, member) => ({
            collectiveId: uuid('10000000', member),
            name: `collective ${member + 1}`,
            status: spec.audienceStatuses?.[member] ?? 'approved',
          })),
        }
      : {}),
  };
}

interface ServeOptions {
  syncPending?: Promise<void>;
  audienceStatus?: number;
  publicationsError?: { status: number; code: string; error: string };
  search?: unknown;
}

/** Every audience read, with whether its row was rendered at request time. */
const audienceChecks: Array<{ id: string; rendered: boolean }> = [];

function json(body: unknown, status = 200) {
  return { ok: status >= 200 && status < 300, status, json: async () => body, text: async () => JSON.stringify(body) };
}

function serve(specs: SessionSpec[], options: ServeOptions = {}) {
  const requests: URL[] = [];
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input));
    requests.push(url);
    if (url.pathname === '/api/v1/sync/auth') return json({ authenticated: false });
    if (url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'project-options') return json({ projects: Object.values(PROJECTS).map(project => ({ projectHash: project.hash, projectName: project.name })) });
    if (url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'home') {
      await options.syncPending;
      if (options.publicationsError) return json({ error: options.publicationsError.error, code: options.publicationsError.code }, options.publicationsError.status);
      const parent = url.searchParams.get('parentSessionId');
      const filter = url.searchParams.get('publication') ?? 'all';
      const source = specs.filter(spec => spec.publication !== false && !spec.parentUnresolved
        && (parent ? spec.parentSessionId === parent : !spec.parentSessionId)
        && (parent || filter === 'all' || (filter === 'published' && spec.state === 'published') || (filter === 'not-published' && spec.state === 'unpublished') || (filter === 'auto' && spec.autoPublish)));
      const perPage = Number(url.searchParams.get('maxItems') ?? '25');
      const page = Number(url.searchParams.get('page') ?? '1');
      const start = (page - 1) * perPage;
      const row = (spec: SessionSpec) => ({ sync: syncRow(spec, specs.indexOf(spec)), publication: publicationRow(spec, specs.indexOf(spec), false), title: spec.title ?? '', preview: spec.preview ?? '', childCount: specs.filter(child => child.parentSessionId === spec.id && child.publication !== false).length });
      return json({
        items: source.slice(start, start + perPage).map(row),
        nextItems: source.slice(start + perPage, start + 2 * perPage).map(row),
        page,
        perPage,
        total: source.length,
        revision: '0',
      });
    }
    if (url.searchParams.get('include') === 'audience') {
      for (const id of url.searchParams.get('sessionIds')!.split(',')) {
        audienceChecks.push({ id, rendered: !!document.querySelector(`[data-session-id="${id}"], [data-session-group-child="${id}"]`) });
      }
    }
    if (url.pathname === '/api/v1/publications') {
      if (options.publicationsError) {
        return json({ error: options.publicationsError.error, code: options.publicationsError.code }, options.publicationsError.status);
      }
      const withAudience = url.searchParams.get('include') === 'audience';
      if (withAudience && options.audienceStatus) return json({ error: 'Village could not be read', code: 'village_unreachable' }, options.audienceStatus);
      const ids = new Set((url.searchParams.get('sessionIds') ?? '').split(','));
      return json({
        publications: specs
          .map((spec, index) => ({ spec, index }))
          .filter(({ spec }) => ids.has(spec.id) && spec.publication !== false)
          .map(({ spec, index }) => publicationRow(spec, index, withAudience)),
      });
    }
    if (url.pathname === '/api/v1/search' && options.search) return json(options.search);
    return json({ error: `unexpected ${url.pathname}` }, 404);
  }));
  return requests;
}

function summaries(): DecodedProjectSummariesPayload {
  return {
    projects: Object.values(PROJECTS).map((project) => ({
      projectHash: project.hash,
      project: project.name,
      sessions: 4,
      recordedFiles: 3,
      totalFiles: 4,
      lastWorkMs: Date.UTC(2026, 5, 1),
      openChanges: 0,
    })),
    selection: { active: false, hiddenProjects: 0, hiddenSessions: 0 },
  } as DecodedProjectSummariesPayload;
}

/** The publish-state rows of the filters menu: the menu sits beside the list, not in it. */
function filterButton(key: CountKey): HTMLElement {
  const label = FILTER_LABELS[key];
  const button = choiceRows('status').find((candidate) => candidate.textContent?.trim() === label);
  if (!button) throw new Error(`no ${label} filter option`);
  return button;
}

function countOf(button: HTMLElement): number {
  return Number(button.textContent?.replace(/^.*\s([\d,]+)$/, '$1').replace(/,/g, ''));
}

function rowsOnScreen(list: HTMLElement): string[] {
  return [...list.querySelectorAll('tbody [data-session-id]')].map((node) => node.getAttribute('data-session-id') ?? '');
}

/** Waits until the list has no read in flight and shows a page of rows. */
async function settled(list: HTMLElement): Promise<void> {
  await waitFor(() => {
    expect(list).not.toHaveAttribute('aria-busy');
    expect(list.querySelector('[aria-label="Loading your sessions"]')).toBeNull();
  });
}

/**
 * Walks the pager from the first page to the last, pressing `next page`
 * while it is enabled; returns the rows on each page and every row in order.
 */
async function readPages(list: HTMLElement): Promise<{ pages: number[]; rows: string[] }> {
  await settled(list);
  const first = within(list).queryByRole('button', { name: 'page 1' });
  if (first && first.getAttribute('aria-current') !== 'page') {
    fireEvent.click(first);
    await waitFor(() => expect(first).toHaveAttribute('aria-current', 'page'));
  }
  const pages = [rowsOnScreen(list).length];
  const rows = [...rowsOnScreen(list)];
  for (let press = 0; press < 100; press++) {
    const next = within(list).queryByRole('button', { name: 'next page' });
    if (!next || next.hasAttribute('disabled')) break;
    const before = rowsOnScreen(list).join();
    fireEvent.click(next);
    await waitFor(() => expect(rowsOnScreen(list).join()).not.toBe(before));
    await settled(list);
    pages.push(rowsOnScreen(list).length);
    rows.push(...rowsOnScreen(list));
  }
  return { pages, rows };
}

function stateLabel(list: HTMLElement, id: string): string {
  const row = list.querySelector(`[data-session-id="${id}"], [data-session-group-child="${id}"]`)?.closest('tr');
  return row?.querySelector('.pub-state-text')?.textContent ?? '';
}

beforeEach(() => {
  for (const key of Object.keys(topics)) delete topics[key];
  audienceChecks.length = 0;
  topics.sessions = { sessions: [makeSession({ id: 'channel-row', project: 'alpha-project' })] };
  api.fetchProjectSummaries.mockResolvedValue(summaries());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  // The URL is Home's source of truth: each test starts at a clean root.
  window.history.replaceState({}, '', '/');
  window.sessionStorage.clear();
  window.localStorage.clear();
});

describe('root page publish filters', () => {
  for (const testCase of loadFilterCases()) {
    it(testCase.name, async () => {
      const specs = expand(testCase.sessions);
      topics.dashboard = { totalSessions: 1284 };
      if (testCase.readState) {
        let release!: () => void;
        const syncPending = new Promise<void>((resolve) => { release = resolve; });
        serve(specs, testCase.readState === 'pending' ? { syncPending } : {
          publicationsError: { status: 503, code: 'service_unavailable', error: 'publication state is unavailable; retry the session list' },
        });
        render(<HomePage />);
        try {
          if (testCase.readState === 'error') await screen.findByRole('button', { name: 'retry the session list' });
          expect(screen.queryByRole('list', { name: 'your sessions in numbers' })).not.toBeInTheDocument();
        } finally {
          cleanup();
          await act(async () => { release(); });
        }
        return;
      }
       const searchSpec = specs.find((spec) => spec.id === testCase.searchChild);
       const search = searchSpec ? {
         items: [{ kind: 'transcript', transcript: {
           session: makeSession({ id: searchSpec.id, project: PROJECTS[searchSpec.project].name, projectHash: PROJECTS[searchSpec.project].hash }),
           matches: [{ entryIndex: 0, project: PROJECTS[searchSpec.project].name, projectHash: PROJECTS[searchSpec.project].hash, role: 'user', score: 1, sessionId: searchSpec.id, snippet: 'child search match' }],
         }, helperGroups: [] }], page: 1, perPage: 25, total: 1, nextItems: [], revision: '0', ordinarySessionTotal: 1, helperThreadTotal: 0,
       } : undefined;
       const requests = serve(specs, { search });
       if (specs.some((spec) => spec.preview)) topics.sessions = { sessions: specs.filter((spec) => spec.preview).map((spec) => makeSession({ id: spec.id, preview: spec.preview })) };
       const view = render(<HomePage />);
      // Under full-suite parallel load the mounted region can take longer than the
      // 1s default findBy timeout (observed on a cold Vite dep cache); wait up to
      // five seconds. The assertions below are unchanged.
      let list = await screen.findByRole('region', { name: 'sessions' }, { timeout: 5000 });
       const assertSessionsStat = () => {
         expect(screen.queryByRole('list', { name: 'your sessions in numbers' })).not.toBeInTheDocument();
      };
      assertSessionsStat();

      const assertGroupAttachment = (group: Element) => {
        const parentId = group.getAttribute('data-session-group');
        const parent = list.querySelector(`[data-session-id="${parentId}"], [data-session-group-child="${parentId}"]`);
        expect(parent, `parent content for ${parentId}`).not.toBeNull();
        // The disclosure is on the line right under its session.
        expect(group.closest('tr')).toBe(parent!.closest('tr')!.nextElementSibling);
        expect(group.querySelector('[data-session-id]')).toBeNull();
        expect(group.querySelector('.sgd')).toHaveClass('sgd-bare');
        expect(group.querySelector('.sgd')).not.toHaveClass('sgd-indent');
        expect(group.querySelector('.sgd-show')).toBeNull();
      };

      for (const key of Object.keys(FILTER_LABELS) as CountKey[]) {
         expect(filterButton(key)).toHaveTextContent(FILTER_LABELS[key]);
         expect(filterButton(key).textContent).not.toMatch(/\d/);
      }

       fireEvent.click(filterButton(FILTER_KEYS[testCase.filter]));
       await waitFor(() => expect(list.querySelector('[aria-label="Loading your sessions"]')).toBeNull());
       await waitFor(() => expect(rowsOnScreen(list).length).toBe(Math.min(testCase.expectedRows.length, 25)));
      assertSessionsStat();
      if (testCase.expectedGroups) {
        expect([...list.querySelectorAll('[data-session-group]')].map((node) => node.getAttribute('data-session-group'))).toEqual(testCase.expectedGroups);
        expect(list.querySelectorAll('[data-session-group-child]')).toHaveLength(0);
        for (const group of list.querySelectorAll('[data-session-group]')) {
          assertGroupAttachment(group);
          expect(within(group as HTMLElement).getByRole('button')).toHaveAttribute('aria-expanded', 'false');
        }
      }
       const { pages, rows: everyRow } = await readPages(list);
      assertSessionsStat();
      expect(pages).toEqual(testCase.expectedPages ?? [testCase.expectedRows.length]);
      expect(everyRow).toEqual(testCase.expectedRows);
      // The steps act on the last page, where the walk stopped.
      const lastPage = testCase.expectedRows.slice(testCase.expectedRows.length - pages.at(-1)!);
      expect(rowsOnScreen(list)).toEqual(lastPage);

      const errors = vi.spyOn(console, 'error');
      for (const step of testCase.steps ?? []) {
        if (step.filter) fireEvent.click(filterButton(FILTER_KEYS[step.filter]));
        if (step.expand) {
          const group = list.querySelector(`[data-session-group="${step.expand}"]`) as HTMLElement;
          fireEvent.click(within(group).getAllByRole('button')[0]);
        }
        if (step.refresh) {
           const before = requests.filter((url) => url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'home').length;
          topics.sessions = { sessions: [...specs.filter((spec) => spec.preview).map((spec) => makeSession({ id: spec.id, preview: spec.preview })), makeSession({ id: 'refresh-root', project: 'alpha-project' })] };
           fireEvent(window, new Event('focus'));
           await waitFor(() => expect(requests.filter((url) => url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'home').length).toBeGreaterThan(before));
        }
         await waitFor(() => expect([...list.querySelectorAll('[data-session-group-child]')].map(node => node.getAttribute('data-session-group-child'))).toEqual(step.children));
         const children = [...list.querySelectorAll('[data-session-group-child]')];
        expect(children.map((node) => node.getAttribute('data-session-group-child'))).toEqual(step.children);
        if (step.groups) {
          expect([...list.querySelectorAll('[data-session-group]')].map((node) => node.getAttribute('data-session-group'))).toEqual(step.groups);
          for (const group of list.querySelectorAll('[data-session-group]')) {
            assertGroupAttachment(group);
            const toggle = within(group as HTMLElement).getAllByRole('button')[0];
            expect(toggle).toHaveAttribute('aria-expanded', String(step.children.some((id) => specs.find((spec) => spec.id === id)?.parentSessionId === group.getAttribute('data-session-group'))));
          }
        }
        expect(rowsOnScreen(list)).toEqual(lastPage);
        assertSessionsStat();
        expect(list.querySelectorAll('[data-session-group]')).toHaveLength(new Set([...list.querySelectorAll('[data-session-group]')].map((node) => node.getAttribute('data-session-group'))).size);
        for (const child of children) {
          const spec = specs.find((row) => row.id === child.getAttribute('data-session-group-child'))!;
          expect(child).not.toHaveAttribute('data-session-id');
          const link = within(child as HTMLElement).getByRole('link');
          expect(link).toHaveAttribute('href', `/projects/${PROJECTS[spec.project].hash}/${spec.id}`);
          expect(link.textContent?.trim()).not.toBe('');
          if (testCase.childLabels?.[spec.id]) expect(link).toHaveTextContent(testCase.childLabels[spec.id]);
          // Each child is its own table row, immediately under its parent, with
          // every column showing the child's own served values.
          const row = child.closest('tr')!;
          const cells = [...row.querySelectorAll('td')];
          expect(cells).toHaveLength(4);
          const served = syncRow(spec, specs.indexOf(spec));
          // The header names the group's project; a row says its own only when it differs.
          const group = [...list.querySelectorAll('tr')].slice(0, [...list.querySelectorAll('tr')].indexOf(row)).reverse().find((entry) => entry.matches('[data-row-kind="group"]'))!;
          const own = PROJECTS[spec.project].name;
          const more = row.nextElementSibling?.matches('[data-row-kind="more"]') ? row.nextElementSibling : null;
          expect(more?.querySelector('.home-session-note')?.textContent ?? null).toBe(group.textContent!.includes(own) ? null : `in ${own}`);
          expect(cells[1].querySelector('.tnum')?.textContent).toBe(served.turnCount.toLocaleString('en-US'));
          expect(cells[2].textContent?.trim()).toBe(formatMinutes(served.durationMs / 60_000));
          const started = Date.parse(served.startTime);
          expect(cells[3].textContent?.trim()).toBe(Number.isNaN(started) ? '—' : formatRelative(started));
          expect(child.id).toBe(`session-group-rows:${spec.id}`);
          const parentRow = list.querySelector(`[data-session-id="${spec.parentSessionId}"], [data-session-group-child="${spec.parentSessionId}"]`)!.closest('tr');
          let before = row.previousElementSibling;
          if (before?.matches('[data-row-kind="more"]')) before = before.previousElementSibling;
          if (before !== parentRow) {
            const prevId = before?.querySelector('[data-session-group-child]')?.getAttribute('data-session-group-child');
            expect(prevId).toBeTruthy();
            expect(specs.find((entry) => entry.id === prevId)?.parentSessionId).toBe(spec.parentSessionId);
          }
        }
      }
      expect(errors.mock.calls.flat().join(' ')).not.toMatch(/same key|unique.*key/i);
      errors.mockRestore();
      const audienceReads = requests.filter((url) => url.searchParams.get('include') === 'audience');
      for (const check of audienceChecks) {
        expect(check.rendered, `audience was read for a row that was not rendered at request time: ${check.id}`).toBe(true);
      }
      for (const request of audienceReads) {
        for (const id of request.searchParams.get('sessionIds')!.split(',')) {
          expect(specs.find((spec) => spec.id === id)?.state).toBe('published');
        }
      }
      if (searchSpec) {
        fireEvent.change(screen.getByRole('searchbox', { name: 'search your sessions' }), { target: { value: 'child' } });
        const match = await screen.findByText('child search match');
        await waitFor(() => expect(match.closest('[data-grouped-sessions-section]')?.querySelector('.pub-state-text')?.textContent).toBe('published'));
        fireEvent.click(screen.getByRole('button', { name: 'clear search' }));
        list = await screen.findByRole('region', { name: 'sessions' });
      }

      for (const [id, label] of Object.entries(testCase.expectedLabels ?? {})) {
        await waitFor(() => expect(stateLabel(list, id)).toBe(label));
      }
      if (testCase.expectedNotes) {
        const notes = [...list.querySelectorAll('.libt-group-head')].map((head) =>
          `${head.querySelector('.libt-group-label')?.textContent}: ${head.querySelector('.libt-group-note')?.textContent?.trim()}`);
        expect(notes).toEqual(testCase.expectedNotes);
      }

       // Filter membership stays server-owned; totals are intentionally omitted.
      for (const key of Object.keys(FILTER_LABELS) as CountKey[]) {
         const button = filterButton(key);
         const alreadySelected = button.getAttribute('aria-checked') === 'true';
         fireEvent.click(button);
         expect(button).toHaveAttribute('aria-checked', 'true');
         if (!alreadySelected) await waitFor(() => expect(rowsOnScreen(list).length).toBe(Math.min(testCase.expectedCounts[key], 25)));
         const { rows: listed } = await readPages(list);
         expect(listed.length, `${key} rows`).toBe(testCase.expectedCounts[key]);
        assertSessionsStat();
      }

      // A session with no publication record cannot have its publish state
      // stated, so it appears nowhere on the page. A row the saved ingestion
      // selection marks outside stays browsable and is asserted above.
      for (const spec of specs.filter((candidate) => candidate.publication === false)) {
        expect(document.body.textContent).not.toContain(spec.id);
      }
    });
  }
});

describe('root page list reads', () => {
  const SPECS: SessionSpec[] = [
    { id: 's-new', project: 'alpha', syncStatus: 'new', state: 'unpublished' },
    { id: 's-pub', project: 'beta', syncStatus: 'synced', state: 'published', audience: 2 },
  ];

  it('links each row to its transcript only; the group header names the project, not the row', async () => {
    serve(SPECS);
    render(<HomePage />);
    const list = await screen.findByRole('region', { name: 'sessions' });
    await screen.findByRole('link', { name: untitledLink('s-pub') });
    const row = list.querySelector('[data-session-id="s-pub"]')!.closest('tr')!;
    expect(within(row).getByRole('link', { name: untitledLink('s-pub') })).toHaveAttribute('href', `/projects/${BETA_HASH}/s-pub`);
    expect(within(row).getAllByRole('link')).toHaveLength(1);
    expect(within(row).queryByText('beta-project')).toBeNull();
    expect(within(list).getByRole('button', { name: /beta-project/ })).toBeInTheDocument();
  });

  it('calls each project by the shortest name no other one has, in its group and in its column', async () => {
    const names = { alpha: 'github.com:wren/orchard', beta: 'github.com:hale/orchard' };
    const shown = { alpha: 'wren/orchard', beta: 'hale/orchard', alone: 'orchard' };
    serve(SPECS.map((spec) => ({ ...spec, projectName: names[spec.project] })));
    render(<HomePage />);
    expect(await screen.findByRole('button', { name: shown.alpha })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: shown.beta })).toBeInTheDocument();
    cleanup();
    serve([{ ...SPECS[0], projectName: names.alpha }]);
    window.sessionStorage.clear();
    render(<HomePage />);
    expect(await screen.findByRole('button', { name: shown.alone })).toBeInTheDocument();
    await showView(HomeShow.Newest);
    const cell = await screen.findByTitle(names.alpha);
    expect(within(cell).getByText(shown.alone)).toBeInTheDocument();
    expect(within(cell).getByText(names.alpha)).toBeInTheDocument();
  });

  it('starts publishing several sessions from the header, outside the sidebar', async () => {
    serve(SPECS);
    render(<HomePage />);
    const link = await screen.findByRole('link', { name: SHARE_CHOOSE_LABEL });
    expect(link).toHaveAttribute('href', SHARE_CHOOSE_ROUTE);
    // It sits in the page header beside the page title, not in the sidebar.
    expect(link.closest('header')?.querySelector('h1')).not.toBeNull();
  });

  for (const testCase of listedOwnerCases) {
    it(`renders the projected owner: ${testCase.name}`, async () => {
      serve([{ id: 's-owned', project: 'alpha', syncStatus: 'new', state: 'unpublished', owner: testCase.identity }]);
      render(<HomePage />);
      const list = await screen.findByRole('region', { name: BrowseView.Sessions.label });
      const line = await within(list).findByTestId(ArtifactIdentityTestId.Owner.wire);
      expect(line).toHaveTextContent(testCase.ownerText);
      expect(line).toHaveAttribute('data-owner', testCase.ownerText);
    });
  }

  for (const testCase of unlistedOwnerCases) {
    it(`says nothing about an owner that is this computer: ${testCase.name}`, async () => {
      const row: SessionSpec = { id: 's-owned', project: 'alpha', syncStatus: 'new', state: 'unpublished', owner: testCase.identity };
      serve([row]);
      render(<HomePage />);
      const list = await screen.findByRole('region', { name: BrowseView.Sessions.label });
      await within(list).findByRole('link', { name: untitledLink(row.id) });
      expect(within(list).queryByTestId(ArtifactIdentityTestId.Owner.wire)).toBeNull();
    });
  }

  it('states tokens in the column a reader adds, with a dash for a session without a count', async () => {
    serve([
      { id: 's-1', title: 'a counted session', project: 'alpha', syncStatus: 'new', state: 'unpublished' },
      { id: 's-2', title: 'an uncounted session', project: 'alpha', syncStatus: 'new', state: 'unpublished', totalTokens: 0 },
    ]);
    render(<HomePage />);
    const tokens = async (title: string) => (await screen.findByRole('link', { name: title })).closest('tr')?.lastElementChild?.querySelector('.tnum')?.textContent;
    expect(await tokens('a counted session')).not.toBe('12k');
    await toggleColumn(HomeColumn.Tokens);
    expect(await tokens('a counted session')).toBe('12k');
    expect(await tokens('an uncounted session')).toBe('—');
  });

  it('keeps the columns a reader chooses, and only a choice', async () => {
    serve(SPECS);
    render(<HomePage />);
    const stored = () => readHomeDeviceView().visibleColumns;
    fireEvent.click(await screen.findByRole('button', { name: /alpha-project/ }));
    expect(stored()).toBeNull();
    // Grouped by project, the header names it, so there is no column to choose.
    expect(await columnChoices()).toEqual([HomeColumn.Turns, HomeColumn.Duration, HomeColumn.When, HomeColumn.State, HomeColumn.Tokens].map(({ label }) => label));
    await toggleColumn(HomeColumn.Turns);
    expect(stored()).toEqual([HomeColumn.Session, HomeColumn.Project, HomeColumn.Duration, HomeColumn.When].map(({ wire }) => wire));
    await showView(HomeShow.Newest);
    expect((await columnChoices())[0]).toBe(HomeColumn.Project.label);
    expect(screen.getByRole('columnheader', { name: HomeColumn.Project.label })).toBeInTheDocument();
  });

  it('says a status once: beside the title, or in its own column', async () => {
    serve(SPECS);
    render(<HomePage />);
    const row = (await screen.findByRole('link', { name: untitledLink(SPECS[1].id) })).closest('tr')!;
    await waitFor(() => expect(row.querySelectorAll('.pub-state')).toHaveLength(1));
    expect(row.querySelector('.trow .pub-state')).not.toBeNull();
    await toggleColumn(HomeColumn.State);
    expect(row.querySelectorAll('.pub-state')).toHaveLength(1);
    expect(row.querySelector('.trow .pub-state')).toBeNull();
  });

  it('renders no owner line when the server projected none', async () => {
    serve(SPECS);
    render(<HomePage />);
    const list = await screen.findByRole('region', { name: BrowseView.Sessions.label });
    await screen.findByRole('link', { name: untitledLink(SPECS[0].id) });
    expect(within(list).queryByTestId(ArtifactIdentityTestId.Owner.wire)).toBeNull();
  });

  it('renders the stored sync row title instead of the session id', async () => {
    serve([{ id: 's-titled', project: 'alpha', syncStatus: 'new', state: 'unpublished', title: 'refactor the ingest pipeline' }]);
    render(<HomePage />);
    const list = await screen.findByRole('region', { name: 'sessions' });
    expect(await screen.findByText('refactor the ingest pipeline')).toBeInTheDocument();
    expect(list.textContent).not.toContain('s-titled');
  });

  it('ignores session broadcasts and refreshes the loaded list on focus', async () => {
    const requests = serve(SPECS);
    const view = render(<HomePage />);
    await screen.findByRole('region', { name: 'sessions' });
    await screen.findByRole('link', { name: untitledLink('s-new') });
    const syncReads = () => requests.filter((url) => url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'home').length;
    const before = syncReads();

    topics.sessions = { sessions: [makeSession({ id: 'channel-row', project: 'alpha-project', turnCount: 99 })] };
    view.rerender(<HomePage />);
    await new Promise((settle) => setTimeout(settle, 50));
    expect(syncReads()).toBe(before);

    topics.sessions = {
      sessions: [
        makeSession({ id: 'channel-row', project: 'alpha-project', turnCount: 99 }),
        makeSession({ id: 'channel-new', project: 'alpha-project' }),
      ],
    };
    view.rerender(<HomePage />);
    expect(syncReads()).toBe(before);
    fireEvent(window, new Event('focus'));
    await waitFor(() => expect(syncReads()).toBe(before + 1));
  });

  it('states no collective count when Village cannot name the audience', async () => {
    const requests = serve(SPECS, { audienceStatus: 502 });
    render(<HomePage />);
    const list = await screen.findByRole('region', { name: 'sessions' });
    await waitFor(() =>
      expect(requests.some((url) => url.pathname === '/api/v1/publications' && url.searchParams.get('include') === 'audience')).toBe(true),
    );
    expect(stateLabel(list, 's-pub')).toBe('published');
  });

  it('fails closed, with a retry, when the publications read fails', async () => {
    serve(SPECS, {
      publicationsError: { status: 500, code: 'publication_read_failed', error: 'failed to read the publication state' },
    });
    render(<HomePage />);
    expect(await screen.findByText(/failed to read the publication state/)).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'sessions' })).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain('s-pub');
    expect(screen.getByRole('button', { name: 'retry the session list' })).toBeInTheDocument();
  });

  it('omits unavailable global statistics instead of substituting page lengths', async () => {
    topics.dashboard = { totalSessions: 1284, totalTokens: 0, avgDurationMins: 0, avgTurnsPerSession: 0, acceptanceRate: 0, harnessBreakdown: null };
    topics.trends = {
      days: [
        { date: '2025-01-06', sessions: 2, tokens: 0 },
        { date: '2025-01-14', sessions: 1, tokens: 0 },
        { date: '2025-01-22', sessions: 4, tokens: 0 },
      ],
      totalSessions: 7,
      totalTokens: 0,
    };
    topics.quality = { sessions: [{ id: 'q1', durationMinutes: 12 }, { id: 'q2', durationMinutes: 40 }, { id: 'q3', durationMinutes: 34 }] };
    serve(SPECS);
    render(<HomePage />);
    await screen.findByRole('region', { name: 'sessions' });
    await screen.findByRole('link', { name: untitledLink('s-new') });
    expect(screen.queryByRole('list', { name: 'your sessions in numbers' })).not.toBeInTheDocument();
    expect(screen.queryByText(/the rest stay on this machine/)).not.toBeInTheDocument();
  });

  it('searches through the grouped search route and shows the match and the publish state', async () => {
    const search = {
      items: [
        {
          kind: 'transcript',
          transcript: {
            session: makeSession({ id: 's-pub', project: 'beta-project', projectHash: BETA_HASH }),
            matches: [{ entryIndex: 3, project: 'beta-project', projectHash: BETA_HASH, role: 'user', score: 1, sessionId: 's-pub', snippet: 'the ingest test flakes on CI' }],
            title: 'Find out why CI is slow',
          },
          helperGroups: [],
        },
      ],
      page: 1,
      perPage: 25,
      total: 1,
      nextItems: [],
      revision: '0',
      ordinarySessionTotal: 1,
      helperThreadTotal: 0,
    };
    const requests = serve(SPECS, { search });
    render(<HomePage />);
    await screen.findByRole('region', { name: 'sessions' });
    fireEvent.change(screen.getByRole('searchbox', { name: 'search your sessions' }), { target: { value: 'flakes' } });

    const section = await screen.findByRole('region', { name: GroupedSessionsLabels.Found });
    expect(await within(section).findByText('the ingest test flakes on CI')).toBeInTheDocument();
    expect(within(section).getByText(search.items[0].transcript.title)).toBeInTheDocument();
    expect(within(section).getByText('you:', { exact: false })).toBeInTheDocument();
    await waitFor(() => expect(section.querySelector('.pub-state-text')?.textContent).toBe('published'));
    expect(screen.queryByRole('region', { name: 'sessions' })).not.toBeInTheDocument();
    const searched = requests.find((url) => url.pathname === '/api/v1/search');
    expect(searched?.searchParams.get('q')).toBe('flakes');
    expect(searched?.searchParams.get('view')).toBe('grouped');

    fireEvent.click(screen.getByRole('button', { name: 'clear search' }));
    expect(await screen.findByRole('region', { name: 'sessions' })).toBeInTheDocument();
  });
});

it('puts the search box one key away, and leaves the key alone while typing', async () => {
  serve([{ id: 's-key', project: 'alpha', syncStatus: 'new', state: 'unpublished' } as SessionSpec]);
  render(<HomePage />);
  const search = await screen.findByRole('searchbox', { name: 'search your sessions' });
  const hint = search.closest('label')!.querySelector('kbd');
  expect(hint).toHaveTextContent('/');
  expect(search).toHaveAttribute('aria-keyshortcuts', '/');
  expect(fireEvent.keyDown(document.body, { key: '/', metaKey: true })).toBe(true);
  expect(search).not.toHaveFocus();
  // The key itself must not land in the box it opens.
  expect(fireEvent.keyDown(document.body, { key: '/' })).toBe(false);
  expect(search).toHaveFocus();
  expect(fireEvent.keyDown(search, { key: '/' })).toBe(true);
  fireEvent.change(search, { target: { value: 'ledger' } });
  expect(search.closest('label')!.querySelector('kbd')).toBeNull();
});

interface AudienceRefreshCase {
  name: string;
  initialSync: SessionSpec['syncStatus'];
  nextSync: SessionSpec['syncStatus'];
  approved: boolean;
  initialCount: number;
  initialStatus: number;
  nextCount: number;
  expectedBefore: string;
  expectedAfter: string;
}

function loadAudienceRefreshCases(): AudienceRefreshCase[] {
  const source = readFileSync(resolve(process.cwd(), 'src/app/testdata/root-audience-refresh.yaml'), 'utf8');
  const root = requireRecord(parseStrictYAML(source, 'root audience refresh'), 'root audience refresh');
  requireExactRequiredFields(root, ['requiredNames', 'cases'], 'root audience refresh');
  const required = [
    'a-root-refresh-updates-the-audience-of-the-same-session',
    'a-root-refresh-retries-a-failed-audience-read-for-the-same-session',
    'a-sent-update-waits-for-approval-again',
  ];
  if (!Array.isArray(root.requiredNames) || [...root.requiredNames].sort().join() !== [...required].sort().join()) {
    throw new Error('root audience refresh required names changed');
  }
  if (!Array.isArray(root.cases)) throw new Error('root audience refresh cases must be a list');
  const cases = root.cases.map((value, index) => {
    const where = `root audience refresh case ${index}`;
    const row = requireRecord(value, where);
    requireExactRequiredFields(row, ['name', 'initialSync', 'nextSync', 'approved', 'initialCount', 'initialStatus', 'nextCount', 'expectedBefore', 'expectedAfter'], where);
    for (const key of ['initialSync', 'nextSync']) {
      if (!['updated', 'synced'].includes(String(row[key]))) throw new Error(`${where}.${key} is invalid`);
    }
    if (typeof row.approved !== 'boolean') throw new Error(`${where}.approved must be a boolean`);
    for (const key of ['initialCount', 'nextCount']) {
      if (!Number.isSafeInteger(row[key]) || Number(row[key]) < 0) throw new Error(`${where}.${key} is not an audience count`);
    }
    if (![200, 502].includes(Number(row.initialStatus))) throw new Error(`${where}.initialStatus is invalid`);
    if (typeof row.expectedBefore !== 'string' || typeof row.expectedAfter !== 'string') throw new Error(`${where} lacks expected copy`);
    return row;
  });
  requireUniqueNames(cases, 'root audience refresh cases');
  if (cases.map((row) => row.name).sort().join() !== [...required].sort().join()) throw new Error('root audience refresh case names changed');
  return cases as unknown as AudienceRefreshCase[];
}

describe('root publication refresh also refreshes visible audience counts', () => {
  for (const testCase of loadAudienceRefreshCases()) {
    it(testCase.name, async () => {
      const specs: SessionSpec[] = [{ id: 'same-published-session', project: 'alpha', syncStatus: testCase.initialSync, state: 'published', audience: testCase.initialCount, audienceStatuses: testCase.approved ? undefined : Array.from({ length: testCase.initialCount }, () => 'pending' as const) }];
      const options: ServeOptions = { audienceStatus: testCase.initialStatus === 200 ? undefined : testCase.initialStatus };
      const requests = serve(specs, options);
      const audienceReads = () => requests.filter((url) => url.pathname === '/api/v1/publications' && url.searchParams.get('include') === 'audience');
      const syncReads = () => requests.filter((url) => url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'home').length;
      const view = render(<HomePage />);
      const list = await screen.findByRole('region', { name: 'sessions' });
      await waitFor(() => expect(audienceReads()).toHaveLength(1));
      await waitFor(() => expect(stateLabel(list, specs[0].id)).toBe(testCase.expectedBefore));
      const originalSyncReads = syncReads();
      // The WS set changes while the actual published REST row remains the
      // same session. This executes the production root refresh boundary.
      specs[0].audience = testCase.nextCount;
      specs[0].syncStatus = testCase.nextSync;
      options.audienceStatus = undefined;
      topics.sessions = { sessions: [makeSession({ id: 'new-channel-row', project: 'alpha-project' })] };
      fireEvent(window, new Event('focus'));
      await waitFor(() => expect(syncReads()).toBeGreaterThan(originalSyncReads));
      await waitFor(() => expect(audienceReads()).toHaveLength(2));
      await waitFor(() => expect(stateLabel(list, specs[0].id)).toBe(testCase.expectedAfter));
      expect(rowsOnScreen(list)).toEqual([specs[0].id]);
      for (const request of audienceReads()) expect(request.searchParams.get('sessionIds')).toBe(specs[0].id);
    });
  }
});
