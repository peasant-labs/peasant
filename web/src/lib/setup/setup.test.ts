import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import YAML from 'yaml';
import type { KickstartTree } from '@/lib/kickstart/model';
import { loadCases, loadModels, loadTrees } from '@/test/fixtures/kickstart';
import { SETUP_COPY } from './copy';
import { viewForest, type ForestView } from './forest';
import { formatElapsed, formatTimeLeft } from './format';
import { opensFirstSessions, SAVED_STEPS } from './steps';

const PATH = 'src/lib/setup/testdata/setup.yaml';
const fixture = YAML.parse(readFileSync(resolve(process.cwd(), PATH), 'utf8')) as {
  elapsed: { seconds: number; says: string }[];
  timeLeft: { read: number; seconds: number; left: number; says: string | null }[];
  shared: Record<string, keyof typeof SETUP_COPY>;
  addresses: { raw: string; opens: boolean }[];
};
const trees = loadTrees() as unknown as Record<string, KickstartTree>;

describe('the rows the first-sessions step draws', () => {
  for (const entry of loadCases(PATH, 'forest')) {
    it(entry.name, () => {
      const { nodes } = trees[entry.tree as string];
      const drawn = viewForest(nodes, entry.view as unknown as ForestView);
      if (entry.same === true) {
        expect(drawn).toBe(nodes);
        return;
      }
      expect(drawn.map((node) => `${node.id}${node.parentId ? `<${node.parentId}` : ''}:${node.state}`)).toEqual(entry.rows);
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

it('names the saved steps as the server does', () => {
  const setup = loadModels().setup as unknown as { stops: { key: string; title: string }[] };
  expect(SAVED_STEPS.map(({ id, label }) => ({ id, label }))).toEqual(setup.stops.map(({ key, title }) => ({ id: key, label: title })));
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
