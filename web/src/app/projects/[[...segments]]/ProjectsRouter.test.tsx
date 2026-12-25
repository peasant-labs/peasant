import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DiscoveryRequestError } from '@/lib/api/errors';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { BrokenLinkLabels } from '@/components/BrokenLinkState';
import { SessionNotFoundLabels } from '@/components/session-detail/v2/SessionNotFound';
import { ProjectsRouter } from './ProjectsRouter';

let pathname = '/projects';
let search = '';
const replace = vi.fn();
const fetchProjectResolution = vi.fn();

vi.mock('next/navigation', () => ({ usePathname: () => pathname, useSearchParams: () => new URLSearchParams(search), useRouter: () => ({ replace }) }));
vi.mock('@/lib/api/map', () => ({ fetchProjectResolution: (...args: unknown[]) => fetchProjectResolution(...args) }));
vi.mock('@/components/session-detail/v2/SessionDetailV2', () => ({
  SessionDetailV2: ({ projectHash, projectName, routeQuery }: { projectHash: string; projectName: string; routeQuery: { turn: number | null; scope: string | null; scopeVal: string } }) => <div data-testid="viewer" data-project-hash={projectHash} data-route-turn={routeQuery.turn ?? -1} data-route-scope={routeQuery.scope ?? 'none'} data-route-scope-value={routeQuery.scopeVal}>{projectName}</div>,
}));

type FixtureCase = { name: string; scenario: string; pathname: string; search: string; resolution: string; expected: string; session: string };
const source = readFileSync(resolve(process.cwd(), 'src/app/projects/[[...segments]]/testdata/mounted_projects_router.yaml'), 'utf8');
const caseFields = ['name', 'scenario', 'pathname', 'search', 'resolution', 'expected', 'session'] as const;

function loadFixture(value: string): FixtureCase[] {
  const root = requireRecord(parseStrictYAML(value, 'mounted projects router fixture'), 'mounted projects router fixture');
  requireExactRequiredFields(root, ['expectedCaseCount', 'requiredNames', 'cases'], 'mounted projects router fixture');
  if (!Number.isInteger(root.expectedCaseCount) || !Array.isArray(root.requiredNames) || !Array.isArray(root.cases)) throw new Error('mounted projects router fixture requires a count, requiredNames, and cases');
  const names = root.requiredNames;
  if (names.length === 0 || names.some((name) => typeof name !== 'string' || name.length === 0)) throw new Error('mounted projects router requiredNames must be nonempty strings');
  if (new Set(names).size !== names.length) throw new Error('mounted projects router requiredNames must be unique');
  const cases = root.cases.map((row, index) => requireRecord(row, `mounted projects router cases[${index}]`));
  requireUniqueNames(cases, 'mounted projects router cases');
  cases.forEach((row, index) => requireExactRequiredFields(row, caseFields, `mounted projects router cases[${index}]`));
  const caseNames = cases.map((row) => row.name);
  if (root.expectedCaseCount !== names.length || cases.length !== names.length || names.some((name) => !caseNames.includes(name)) || caseNames.some((name) => !names.includes(name))) throw new Error('mounted projects router requiredNames and cases must have exact set equality and count');
  return cases as FixtureCase[];
}

const cases = loadFixture(source);
const hash = 'a'.repeat(64);
const MISSING_PROJECT_REASON = 'The project could not be opened because its canonical hash is not in the local index.';

describe('mounted ProjectsRouter fixture', () => {
  beforeEach(() => { replace.mockReset(); fetchProjectResolution.mockReset(); });
  afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

  it('rejects structural and semantic fixture mutations', () => {
    expect(() => loadFixture(source.replace('expectedCaseCount: 16', 'unknown: true\nexpectedCaseCount: 16'))).toThrow(/fields/);
    expect(() => loadFixture(`${source}\n---\n{}`)).toThrow();
    const firstRequired = source.match(/requiredNames:\n  - ([^\n]+)/)![1];
    expect(() => loadFixture(source.replace(`  - ${firstRequired}\n  - `, `  - ${firstRequired}\n  - ${firstRequired}\n  - `))).toThrow(/unique/);
    expect(() => loadFixture(source.replace(`  - ${firstRequired}\n`, ''))).toThrow(/exact set equality/);
    const caseNames = [...source.matchAll(/  - \{name: ([^,]+)/g)].map((match) => match[1]);
    expect(() => loadFixture(source.replace(`name: ${caseNames[1]}`, `name: ${caseNames[0]}`))).toThrow(/duplicate/);
    expect(() => loadFixture(source.replace(/  - \{name: project name opens the sessions of that project[^\n]+\n/, ''))).toThrow(/exact set equality/);
  });

  for (const fixture of cases) it(fixture.name, async () => {
    pathname = fixture.pathname;
    search = fixture.search;
    if (fixture.resolution === 'ready') fetchProjectResolution.mockResolvedValue({ project: fixture.scenario === 'canonical-viewer' ? fixture.expected : 'team alpha', projectHash: hash });
    if (fixture.resolution === 'missing') fetchProjectResolution.mockRejectedValue(new DiscoveryRequestError('/api/v1/projects/resolve', 404, MISSING_PROJECT_REASON));
    if (fixture.resolution === 'transient') fetchProjectResolution.mockRejectedValueOnce(new Error('temporary provider failure')).mockResolvedValueOnce({ project: 'team', projectHash: hash });
    // The fixture gives the status the session read answers with; any other word is a read that fails.
    vi.stubGlobal('fetch', vi.fn(async () => {
      const status = Number(fixture.session);
      if (Number.isNaN(status)) throw new TypeError('Failed to fetch');
      return new Response('{}', { status });
    }));
    render(<ProjectsRouter />);

    switch (fixture.scenario) {
      case 'canonical-viewer': {
        const viewer = await screen.findByTestId('viewer');
        expect(viewer).toHaveTextContent(fixture.expected);
        expect(viewer).toHaveAttribute('data-project-hash', hash);
        expect(viewer).toHaveAttribute('data-route-turn', '42');
        expect(viewer).toHaveAttribute('data-route-scope', 'file');
        expect(viewer).toHaveAttribute('data-route-scope-value', 'src/api.ts');
        expect(screen.queryByText(hash)).not.toBeInTheDocument();
        break;
      }
      case 'legacy-viewer':
      case 'project-detail':
        await waitFor(() => expect(replace).toHaveBeenCalledWith(fixture.expected));
        break;
      case 'malformed':
        expect(await screen.findByRole('alert')).toHaveTextContent(fixture.expected);
        expect(fetchProjectResolution).not.toHaveBeenCalled();
        break;
      case 'missing': {
        // One human line and a way forward; never the failed request or the
        // server's internal reason.
        const problem = await screen.findByTestId('project-identity-problem');
        expect(within(problem).getByRole('heading', { level: 1 })).toHaveTextContent(fixture.expected);
        expect(within(problem).getByRole('link', { name: 'go to home' })).toHaveAttribute('href', '/');
        expect(within(problem).getByRole('button', { name: 'try again' })).toBeInTheDocument();
        expect(problem).not.toHaveTextContent('/api/v1/');
        expect(problem).not.toHaveTextContent(MISSING_PROJECT_REASON);
        break;
      }
      case 'retry': {
        fireEvent.click(await screen.findByRole('button', { name: 'try again' }));
        await waitFor(() => expect(replace).toHaveBeenCalledWith(fixture.expected));
        expect(fetchProjectResolution).toHaveBeenCalledTimes(2);
        break;
      }
      case 'broken-link-missing': {
        expect(await screen.findByRole('heading', { level: 1 })).toHaveTextContent(fixture.expected);
        expect(screen.queryByRole('link', { name: BrokenLinkLabels.OpenSession })).not.toBeInTheDocument();
        expect(screen.getByRole('link', { name: SessionNotFoundLabels.Home })).toHaveAttribute('href', '/');
        break;
      }
      case 'broken-link': {
        const page = await screen.findByRole('alert');
        expect(within(page).getByRole('heading', { level: 1 })).toHaveTextContent(BrokenLinkLabels.Title);
        expect(within(page).getByRole('link', { name: fixture.expected })).toHaveAttribute('href', fixture.pathname);
        expect(page).not.toHaveTextContent(/malformed|navigation state/i);
        break;
      }
      default: throw new Error(`unsupported fixture scenario ${fixture.scenario}`);
    }
  });
});
