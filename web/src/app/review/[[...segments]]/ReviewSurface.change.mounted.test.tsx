import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import type { ChangeDetailPayload, ReviewListPayload } from '@peasant-labs/schema';
import { parseStrictYAML, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { parseReturnLocation, type ProjectHash } from '@/lib/navigation/projectRoutes';
import { ReviewSurface } from './ReviewSurface';

const FIXTURE = 'src/app/review/[[...segments]]/testdata/change-page-mounted.yaml';
const push = vi.fn();
vi.mock('next/navigation', () => ({ useRouter: () => ({ push }) }));
// Only the hook is replaced: every other export comes from the real module, so the mock cannot drift.
vi.mock('@/lib/navigation/useProjectIdentity', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/navigation/useProjectIdentity')>();
  return {
    ...actual,
    useProjectIdentity: (identity: string) => ({
      state: { phase: actual.ProjectIdentityPhase.Ready, requestedIdentity: identity, projectHash: identity as ProjectHash, label: 'fixture project' },
      retry: () => {},
    }),
  };
});
interface Fixture {
  requiredNames: string[]; projectHash: ProjectHash; branch: string; row: string; facts: string; last: string; command: string;
  menu: { name: string; map: string; recap: string; command: string };
  said: { recap: string; command: string; refused: string };
  review: ReviewListPayload; detail: ChangeDetailPayload;
  cases: Array<{
    name: string; returnTo: string | null; back: string; work: ChangeDetailPayload['work']; linked: string[]; possible: string[];
    toggle: string; publish: string | null; published: string | null; opened: string;
    map: string; recap: string; refused: boolean;
  }>;
}
const raw = requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE), 'utf8'), 'mounted change page'), 'mounted change page');
requireUniqueNames(raw.cases as Record<string, unknown>[], 'mounted change page.cases');
const fixture = raw as unknown as Fixture;
expect(fixture.cases.map((row) => row.name)).toEqual(fixture.requiredNames);
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } });
afterEach(() => { cleanup(); vi.unstubAllGlobals(); push.mockClear(); });

// The real page is mounted on its route, so the way back, the two kinds of sessions and the publish
// press are the ones a reader has.
describe('mounted page of one change', () => {
  for (const row of fixture.cases) it(row.name, async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://localhost');
      return json(url.pathname.endsWith('/change') ? { ...fixture.detail, work: row.work } : fixture.review);
    }));
    const { container } = render(<ReviewSurface projectHash={fixture.projectHash} branch={fixture.branch} returnLocation={row.returnTo ? parseReturnLocation(row.returnTo) : null} />);
    expect(await screen.findByRole('heading', { level: 1 })).toHaveTextContent(fixture.branch);
    expect(container).toHaveTextContent(fixture.facts);
    expect(screen.getByRole('link')).toHaveAttribute('href', row.back);
    expect(screen.getByRole('button', { name: fixture.row })).toHaveAttribute('aria-expanded', 'false');
    expect(container.querySelector('.gmp-detail-last')).toHaveTextContent(fixture.last);

    const writeText = vi.fn(async () => { if (row.refused) throw new Error('refused'); });
    vi.stubGlobal('navigator', Object.assign(Object.create(navigator), { clipboard: { writeText } }));
    const choose = (entry: string) => {
      fireEvent.click(screen.getByRole('button', { name: fixture.menu.name }));
      fireEvent.click(screen.getByRole('menuitem', { name: entry }));
    };
    choose(fixture.menu.map);
    expect(push).toHaveBeenLastCalledWith(row.map);
    choose(fixture.menu.recap);
    expect(writeText).toHaveBeenLastCalledWith(row.recap);
    expect(await screen.findByText(row.refused ? fixture.said.refused : fixture.said.recap)).toBeInTheDocument();
    choose(fixture.menu.command);
    expect(writeText).toHaveBeenLastCalledWith(fixture.command);
    if (!row.refused) expect(await screen.findByText(fixture.said.command)).toBeInTheDocument();

    const titles = () => screen.getAllByRole('list').flatMap((list) => {
      const rows = within(list).queryAllByText((_, node) => node?.classList.contains('gmp-change-session-name') ?? false);
      return rows.length > 0 ? [rows.map((node) => node.textContent)] : [];
    });
    expect(titles()).toEqual(row.linked.length > 0 ? [row.linked] : []);
    fireEvent.click(screen.getByRole('button', { name: row.toggle }));
    expect(titles()).toEqual([...(row.linked.length > 0 ? [row.linked] : []), row.possible]);

    const publish = container.querySelector('.gmp-detail-publish');
    expect(publish?.textContent ?? null).toBe(row.publish);
    if (publish) {
      fireEvent.click(publish);
      expect(push).toHaveBeenLastCalledWith(row.published);
    }
    fireEvent.click(screen.getByText(row.possible[0]));
    const opened = new URL(push.mock.lastCall![0] as string, 'http://localhost');
    expect(opened.pathname).toBe(`/projects/${fixture.projectHash}/${row.opened}`);
    expect(parseReturnLocation(opened.searchParams.get('returnTo')!)?.href).toBe(`/review/${fixture.projectHash}?branch=${encodeURIComponent(fixture.branch)}`);
  });
});
