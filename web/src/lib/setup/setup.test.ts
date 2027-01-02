import { createElement } from 'react';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { providerAccent } from '@peasant-labs/fairtrade/ui';
import { Harness } from '@peasant-labs/schema';
import { cleanup, render } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';
import YAML from 'yaml';
import type { KickstartTree } from '@/lib/kickstart/model';
import { loadCases, loadModels, loadTrees } from '@/test/fixtures/kickstart';
import { copyOf } from '@/lib/settings/catalog';
import { SelectionNodeKind, SelectionNodeState, SelectionTree } from '@/lib/ft-ui';
import { SETUP_COPY } from './copy';
import { describeRows, foldedAtFirst, newestFirst, viewForest, type ForestNode } from './forest';
import { formatAge, formatElapsed, formatTimeLeft } from './format';
import { harnessMarkColors } from './harnessMarks';
import { LastActive } from './lastActive';
import { opensFirstSessions, SAVED_STEPS } from './steps';

afterEach(cleanup);

const PATH = 'src/lib/setup/testdata/setup.yaml';
const fixture = YAML.parse(readFileSync(resolve(process.cwd(), PATH), 'utf8')) as {
  elapsed: { seconds: number; says: string }[];
  timeLeft: { read: number; seconds: number; left: number; says: string | null }[];
  shared: Record<string, keyof typeof SETUP_COPY>;
  facts: Record<string, string>;
  ages: { then: string; now: string; says: string }[];
  folding: { projects: number[]; folded: string[] }[];
  addresses: { raw: string; opens: boolean }[];
};
const NOW = new Date('2026-03-10T12:00:00Z');
const trees = loadTrees() as unknown as Record<string, KickstartTree>;

/** A case that says nothing about the last activity means any time. */
function viewOf(raw: unknown) {
  const { lastActive = LastActive.AnyTime.value, ...rest } = raw as { query: string; harness: string | null; byBranch: boolean; lastActive?: string };
  return { ...rest, lastActive: LastActive.parse(lastActive) };
}

describe('the rows the first-sessions step draws', () => {
  for (const entry of loadCases(PATH, 'forest')) {
    it(entry.name, () => {
      const { nodes } = trees[entry.tree as string];
      const drawn = viewForest(nodes, viewOf(entry.view), NOW);
      if (entry.same === true) {
        expect(drawn).toBe(nodes);
        return;
      }
      expect(drawn.map((node) => `${node.id}${node.parentId ? `<${node.parentId}` : ''}:${node.state}`)).toEqual(entry.rows);
    });
  }
});

describe('the order the list is drawn in', () => {
  for (const entry of loadCases(PATH, 'order')) {
    it(entry.name, () => {
      const times = entry.times as Record<string, string>;
      const rows = (entry.rows as string[]).map((row) => {
        const [id, parentId] = row.split('<');
        return { id, ...(parentId && { parentId }), ...(times[id] && { lastActiveAt: times[id] }) };
      }) as unknown as ForestNode[];
      const served = [...rows];
      expect(newestFirst(rows).map((node) => `${node.id}${node.parentId ? `<${node.parentId}` : ''}`)).toEqual(entry.drawn);
      expect(rows).toEqual(served);
    });
  }
});

describe('the words setup shares with the terminal', () => {
  const go = readFileSync(resolve(process.cwd(), '../internal/onboarding/setup.go'), 'utf8');
  for (const [constant, key] of Object.entries(fixture.shared)) {
    it(`${constant} is ${key}`, () => {
      const declared = new RegExp(`\\b${constant}\\s*=\\s*("(?:[^"\\\\]|\\\\.)*")`).exec(go);
      expect(declared, `${constant} is declared in internal/onboarding/setup.go`).not.toBeNull();
      expect(SETUP_COPY[key]).toBe(JSON.parse(declared![1]));
    });
  }
});

it('asks about new projects in the same words in settings as beside the list', () => {
  const go = readFileSync(resolve(process.cwd(), '../internal/onboarding/stops.go'), 'utf8');
  const declared = /\bNewProjectsLabel\s*=\s*"([^"]*)"/.exec(go);
  expect(declared).not.toBeNull();
  expect(copyOf('daemon.projectMode').label).toBe(declared![1]);
});

it('names the saved steps as the server does', () => {
  const setup = loadModels().setup as unknown as { stops: { key: string; title: string }[] };
  expect(SAVED_STEPS.map(({ id, label }) => ({ id, label }))).toEqual(setup.stops.map(({ key, title }) => ({ id: key, label: title })));
});

it('says what each row holds and when it was last active', () => {
  const said = describeRows(trees.aged.nodes, NOW).flatMap((node) => (node.facts === undefined ? [] : [[node.id, node.facts]]));
  expect(Object.fromEntries(said)).toEqual(fixture.facts);
});

it.each(fixture.ages)('$then read at $now is $says', ({ then, now, says }) => {
  expect(formatAge(new Date(then), new Date(now))).toBe(says);
});

it.each(fixture.folding)('projects of $projects sessions open with $folded closed', ({ projects, folded }) => {
  const nodes = projects.flatMap((held, project) => [
    { id: `p-${project}`, kind: 'project', state: 'none', label: `p-${project}` },
    ...Array.from({ length: held }, (_, row) => ({ id: `s-${project}-${row}`, parentId: `p-${project}`, kind: 'session', state: 'none', label: 'a session' })),
  ]) as unknown as ForestNode[];
  expect(foldedAtFirst(nodes)).toEqual(folded);
});

it('refuses a last-active value it does not define', () => {
  expect(() => LastActive.parse('14')).toThrow('14');
});

it.each(Object.values(Harness))('colours the mark the list draws for %s', (harness) => {
  const css = readFileSync(resolve(process.cwd(), 'src/components/setup/setup.css'), 'utf8');
  const nodes = [{ id: 's', kind: SelectionNodeKind.Session, state: SelectionNodeState.None, label: 'a session', harness }];
  const { container } = render(createElement(SelectionTree, { nodes, value: [], harnessIcons: true }));
  const brand = container.querySelector('.st-mark [data-brand]')?.getAttribute('data-brand');
  expect(harnessMarkColors([harness])).toEqual({ [`--setup-mark-${brand}`]: `var(--${providerAccent(harness)})` });
  expect(css).toContain(`[data-brand='${brand}'] { color: var(--setup-mark-${brand}, currentColor); }`);
});

it.each(fixture.elapsed)('$seconds seconds is $says', ({ seconds, says }) => {
  expect(formatElapsed(seconds)).toBe(says);
});

it.each(fixture.timeLeft)('$read read in $seconds s with $left left: $says', ({ says, ...pace }) => {
  expect(formatTimeLeft(pace)).toBe(says);
});

it.each(fixture.addresses)('the address step=$raw opens the first sessions: $opens', ({ raw, opens }) => {
  expect(opensFirstSessions(raw)).toBe(opens);
});
