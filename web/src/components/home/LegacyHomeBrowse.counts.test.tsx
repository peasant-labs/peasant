import { act, cleanup, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { newProjectHash } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { DEFAULT_LIST_COLUMNS } from '@/lib/sessions/listColumns';
import { makeSession } from '@/app/review/[[...segments]]/test-fixtures';
import { loadNamedCases } from '@/test/namedCases';
import LegacyHomeBrowse from './LegacyHomeBrowse';

interface Case {
  name: string;
  projects: { project: string; sessions: number; recordedFiles: number; totalFiles: number }[];
}
const CASES = 'src/components/home/testdata/project_counts.yaml';

const channel = vi.hoisted(() => ({ data: undefined as unknown }));
vi.mock('@/contexts/WebSocketContext', () => ({
  useChannel: () => ({ data: channel.data, connected: true, channelFault: null, connectionFault: null, refresh: () => {} }),
}));

const hashOf = (index: number) => newProjectHash(String(index + 1).repeat(64));

/** Each project's session count on screen, by its hash. */
const counts = () => Object.fromEntries(screen.getAllByRole('link').map((link) => [
  link.getAttribute('href')?.split('/').at(-1),
  link.closest('tr')?.cells[1].textContent,
]));

describe('the session counts of the project list', () => {
  afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

  for (const entry of loadNamedCases<Case>(CASES)) {
    it(entry.name, async () => {
      channel.data = {
        sessions: entry.projects.flatMap(({ project, sessions }, index) =>
          Array.from({ length: sessions }, (_, at) => makeSession({ id: `${index}-${at}`, project, projectHash: hashOf(index) }))),
      };
      let answer = (_: Response) => {};
      vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
        const { pathname } = new URL(String(input), 'http://mounted.test');
        if (pathname !== LocalRoute.ListProjectSummaries.path()) throw new Error(`unexpected request ${pathname}`);
        return new Promise<Response>((resolve) => { answer = resolve; });
      }));
      render(<LegacyHomeBrowse view="projects" query="" columns={DEFAULT_LIST_COLUMNS} onTotals={() => {}} />);

      const before = counts();
      expect(before).toEqual(Object.fromEntries(entry.projects.map(({ sessions }, index) => [hashOf(index), `${sessions} ${sessions === 1 ? 'session' : 'sessions'}`])));
      const files = entry.projects.map(({ recordedFiles, totalFiles }) => `${recordedFiles} of ${totalFiles}`);
      for (const text of files) expect(screen.queryByText(text)).not.toBeInTheDocument();

      await act(async () => answer(Response.json({
        projects: entry.projects.map((project, index) => ({ ...project, projectHash: hashOf(index), lastWorkMs: 1_700_000_000_000, openChanges: 0 })),
        selection: { active: false, hiddenProjects: 0, hiddenSessions: 0 },
      })));
      for (const text of files) expect(await screen.findByText(text)).toBeInTheDocument();
      expect(counts()).toEqual(before);
    });
  }
});
