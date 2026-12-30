import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { render, screen, cleanup, fireEvent, act, within } from '@testing-library/react';
import { markedText } from '@/test/markedText';
import { parseStrictYAML, requireExactRequiredFields, requireRecord } from '@/test/strictYaml';
import {
  CommandPalette,
  filterCommands,
  isDirectLookupResult,
  OPEN_COMMAND_PALETTE_EVENT,
  type Command,
} from './CommandPalette';
import { projectViewerStateFixture } from '@/components/picker/projectViewerStateFixtures';
import { loadShellChromeManifest, paletteFailures } from '../../../scripts/visual/shell-chrome-manifest.mjs';
import { SHELL_CHROME_CASES } from '@/test/fixtures/shellChromeCases';
import { NAV_SECTIONS } from '@/lib/nav/sections';

const push = vi.fn();
vi.mock('next/navigation', () => ({ useRouter: () => ({ push }) }));

const toggle = vi.fn();
vi.mock('@/hooks/useTheme', () => ({ useTheme: () => ({ theme: 'light', toggle }) }));

// The "go to" commands are the header's nav sections, read with the
// server-advertised capability set (ServerCapabilitiesContext). Tests drive the
// ReadonlySet<string> of advertised tokens directly — the shape the real
// provider exposes. The default advertises the code-map token, so every case
// also proves an experimental server brings no route-only section back.
const CODE_MAP_ENABLED: ReadonlySet<string> = new Set(['code_map_navigation_v1']);
let capabilities: ReadonlySet<string> = CODE_MAP_ENABLED;
const shellManifest = loadShellChromeManifest();
const METRICS = NAV_SECTIONS.find((section) => section.href === '/analytics')!;
vi.mock('@/contexts/ServerCapabilitiesContext', () => ({
  useServerCapabilities: () => ({
    status: 'ready',
    capabilities,
  }),
}));

const projectLibraryFixture = projectViewerStateFixture('restrictive-saved-selection-keeps-recorded-projects');
const PROJECT_HASH = projectLibraryFixture.summary.projects[0].projectHash;
type SearchCase = {
  name: string;
  query: string;
  results: Array<{ match: Record<string, unknown> & { sessionId: string }; title?: string; preview?: string; startTime: string }>;
  shows: Array<{ title: string; detail: string; about: string }>;
  open: { row: number; href: string };
};
const REQUIRED_SEARCH_CASES = [
  'a text match is named by its session',
  'a typed session id finds that session',
  'a typed project hash finds its newest session',
  'a session with no title is named by its short id',
  'two sessions that read the same also show their time',
  'two matches in one session show no time',
  'the same title in projects that share a name shows whose project it is',
  'the same title in two projects recorded under one name also shows the time',
] as const;
const searchFixture = requireRecord(
  parseStrictYAML(readFileSync(resolve(process.cwd(), 'src/components/command/testdata/search_results.yaml'), 'utf8'), 'search results fixture'),
  'search results fixture',
);
requireExactRequiredFields(searchFixture, ['cases'], 'search results fixture');
const searchCases = searchFixture.cases as SearchCase[];
expect(searchCases.map((entry) => entry.name)).toEqual([...REQUIRED_SEARCH_CASES]);
const TEXT_CASE = searchCases[0];

/**
 * Wrap the fixture's results in the grouped envelope the palette reads
 * (`view=grouped`): each hit is its own session's match, which is how the route
 * carries an ordinary result.
 */
function groupedEnvelope(results: SearchCase['results']) {
  return {
    items: results.map(({ match: result, title, preview, startTime }) => ({
      kind: 'transcript',
      transcript: {
        session: {
          id: result.sessionId,
          harness: 'codex',
          startTime,
          preview,
          durationMins: 1,
          turnCount: 1,
          totalTokens: 1,
          toolCallCount: 0,
          project: result.project,
          projectHash: result.projectHash,
        },
        matches: [result],
        title,
      },
      helperGroups: [],
    })),
    page: 1,
    perPage: 25,
    total: results.length,
    nextItems: [],
    revision: '0',
    ordinarySessionTotal: results.length,
    helperThreadTotal: 0,
  };
}

const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

beforeEach(() => {
  push.mockClear();
  toggle.mockClear();
  capabilities = CODE_MAP_ENABLED;
  fetchMock.mockReset();
  fetchMock.mockImplementation(async (input: string | URL) => {
    const url = new URL(String(input), 'http://localhost');
    if (url.pathname === '/api/v1/search') return Response.json(groupedEnvelope([]));
    throw new Error(`unexpected test request ${url.pathname}`);
  });
});
afterEach(() => cleanup());

describe('filterCommands', () => {
  const cmds: Command[] = [
    { id: 'a', label: 'Go to Code Map', group: 'Go to', run: () => {} },
    { id: 'b', label: 'alpha — Changes', group: 'Project', keywords: '/work/alpha-project', run: () => {} },
    { id: 'c', label: 'Toggle theme', group: 'Action', keywords: 'dark light', run: () => {} },
  ];

  it('returns all on empty query', () => {
    expect(filterCommands(cmds, '   ')).toHaveLength(3);
  });
  it('matches label, group, and keywords case-insensitively', () => {
    expect(filterCommands(cmds, 'MAP').map((c) => c.id)).toEqual(['a']);
    expect(filterCommands(cmds, 'alpha-project').map((c) => c.id)).toEqual(['b']); // raw path keyword
    expect(filterCommands(cmds, 'dark').map((c) => c.id)).toEqual(['c']); // keyword
    expect(filterCommands(cmds, 'project').map((c) => c.id)).toEqual(['b']); // group
  });
});

describe('direct lookup rows', () => {
  it('treats an empty or whitespace-only snippet as a direct lookup', () => {
    expect(isDirectLookupResult({ snippet: '' })).toBe(true);
    expect(isDirectLookupResult({ snippet: '   ' })).toBe(true);
    expect(isDirectLookupResult({ snippet: 'fix the [pipeline] retry' })).toBe(false);
  });
});

describe('CommandPalette', () => {
  function open() {
    render(<CommandPalette />);
    act(() => {
      window.dispatchEvent(new Event(OPEN_COMMAND_PALETTE_EVENT));
    });
  }

  it('is hidden until opened, then shows the search box', () => {
    render(<CommandPalette />);
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
    act(() => {
      window.dispatchEvent(new Event(OPEN_COMMAND_PALETTE_EVENT));
    });
    expect(screen.getByRole('combobox')).toBeInTheDocument();
  });

  it('navigates to a nav section on Enter', () => {
    open();
    const input = screen.getByRole('combobox');
    fireEvent.change(input, { target: { value: 'go to home' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(push).toHaveBeenCalledWith('/');
  });

  // The palette links to what the header links to and nothing more: no
  // per-project jumps into changes or the code map, and no "go to" command for
  // a route-only section — with or without the code-map capability.
  it.each(SHELL_CHROME_CASES.paletteCapabilities.map((set) => [set.name, set.tokens] as const))('holds the shell manifest palette rules with capability set %s advertised', async (_name, tokens) => {
    capabilities = new Set(tokens);
    open();
    // Let any first-open request settle before reading the commands.
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(paletteFailures(shellManifest)).toEqual([]);
    expect(screen.getByText('go to home')).toBeInTheDocument();
    expect(screen.getByText(`go to ${METRICS.label}`)).toBeInTheDocument();
    for (const label of ['go to online', 'go to changes', 'go to code map', 'alpha-project · changes', 'alpha-project · map']) {
      expect(screen.queryByText(label)).not.toBeInTheDocument();
    }
    // Project jumps are gone, so opening the palette no longer loads projects.
    expect(fetchMock).not.toHaveBeenCalledWith(expect.stringContaining('/api/v1/projects/summary'));
  });

  it('says when a search failed, and searches again on the same surface', async () => {
    let searches = 0;
    fetchMock.mockImplementation(async () => {
      searches += 1;
      if (searches === 1) return Response.json({ error: 'the search could not be read' }, { status: 500 });
      return Response.json(groupedEnvelope(TEXT_CASE.results));
    });
    open();
    fireEvent.change(screen.getByRole('combobox'), { target: { value: TEXT_CASE.query } });
    expect(await screen.findByRole('alert')).toHaveTextContent('the search could not be read');
    expect(screen.getByRole('alert')).not.toHaveTextContent('/api/v1/');
    fireEvent.click(screen.getByRole('button', { name: 'try again' }));
    expect(await screen.findByText(TEXT_CASE.shows[0].title)).toBeInTheDocument();
    expect(searches).toBe(2);
  });

  it('does not search for queries shorter than 2 characters', async () => {
    open();
    const input = screen.getByRole('combobox');
    fireEvent.change(input, { target: { value: 'a' } });
    // Give the debounce window time to (not) fire. Wrapped in act so the
    // first-open project fetch settling inside this window is flushed cleanly.
    await act(async () => {
      await new Promise((r) => setTimeout(r, 250));
    });
    expect(fetchMock).not.toHaveBeenCalledWith(expect.stringContaining('/api/v1/search'));
    expect(screen.queryByText('messages')).not.toBeInTheDocument();
  });

  it.each(searchCases.map((entry) => [entry.name, entry] as const))('%s', async (_name, entry) => {
    fetchMock.mockImplementation(async (input: string | URL) => {
      const url = new URL(String(input), 'http://localhost');
      if (url.pathname === '/api/v1/search') return Response.json(groupedEnvelope(entry.results));
      throw new Error(`unexpected test request ${url.pathname}`);
    });
    open();
    fireEvent.change(screen.getByRole('combobox'), { target: { value: entry.query } });

    const hits = await screen.findAllByTestId('search-annotation');
    expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining(`/api/v1/search?q=${entry.query}&view=grouped&limit=20`));
    expect(hits).toHaveLength(entry.shows.length);
    entry.shows.forEach((shown, index) => {
      const button = hits[index].closest('button') as HTMLButtonElement;
      const label = within(button).getByTestId('command-label');
      expect(label.firstElementChild).toHaveTextContent(shown.title);
      expect(markedText(button.querySelector('[data-search-detail]')!)).toBe(shown.detail);
      const time = new Date(entry.results[index].startTime).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' });
      const about = shown.about.replace('{time}', time).replace(/\s+/g, ' ');
      const seen = hits[index].cloneNode(true) as HTMLElement;
      seen.querySelectorAll('.sr-only').forEach((spoken) => spoken.remove());
      expect(seen.textContent?.replace(/\s+/g, ' ')).toBe(about);
      // The date and the project's full recorded name describe the row to a screen reader.
      const [name, day] = about.split('·');
      expect(button).toHaveAccessibleDescription(`${entry.results[index].match.project || name} ${day}`);
    });
    fireEvent.mouseDown(hits[entry.open.row].closest('button') as HTMLButtonElement);
    expect(push).toHaveBeenCalledWith(entry.open.href);
  });

  it('runs the theme action and closes on Escape', () => {
    open();
    const input = screen.getByRole('combobox');
    fireEvent.change(input, { target: { value: 'Toggle' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(toggle).toHaveBeenCalled();

    // Reopen + Escape closes.
    act(() => {
      window.dispatchEvent(new Event(OPEN_COMMAND_PALETTE_EVENT));
    });
    fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Escape' });
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
  });
});
