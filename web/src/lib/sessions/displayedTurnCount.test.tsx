import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Harness } from '@peasant-labs/schema';
import type { SessionSummary } from '@/types/messages';
import type { LocalSessionListPayload } from '@/lib/api/grouped';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { metricsSessions } from '@/lib/adapters/metrics';
import { AllSessions } from '@/components/sessions/AllSessions';
import { GroupedSessionsSection } from '@/components/sessions/GroupedSessionsSection';
import { ProjectRail } from '@/app/map/[[...segments]]/MapRail';
import type { ProjectHash } from '@/lib/navigation/projectRoutes';
import { displayedTurnCount } from './displayedTurnCount';

const DIR = 'src/lib/sessions/testdata';
const read = (name: string) => requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), DIR, name), 'utf8'), name), name);
const fixture = read('displayed_turn_count.yaml');
const manifest = read('displayed_turn_count.manifest.yaml');
requireExactRequiredFields(fixture, ['cases'], 'displayed_turn_count.yaml');
requireExactRequiredFields(manifest, ['requiredNames'], 'displayed_turn_count.manifest.yaml');

type CountCase = {
  name: string;
  turnCount: number;
  conversationTurnCount: number | 'absent';
  want: number;
  printed: string;
  notPrinted: string | null;
};
const cases = (fixture.cases as unknown[]).map((row, index) => {
  const record = requireRecord(row, `cases[${index}]`);
  requireExactRequiredFields(record, ['name', 'turnCount', 'conversationTurnCount', 'want', 'printed', 'notPrinted'], `cases[${index}]`);
  return record as unknown as CountCase;
});
requireUniqueNames(cases as unknown as Record<string, unknown>[], 'cases');

/** The two wire counts of a row, with an unmeasured conversation count left off. */
function counts(row: CountCase): { turnCount: number; conversationTurnCount?: number } {
  return row.conversationTurnCount === 'absent'
    ? { turnCount: row.turnCount }
    : { turnCount: row.turnCount, conversationTurnCount: row.conversationTurnCount };
}

const PROJECT_HASH = 'a'.repeat(64);
// Tokens and duration are chosen so no other cell can print a fixture count.
function summary(row: CountCase): SessionSummary {
  return {
    id: 'count-r1',
    harness: Harness.ClaudeCode,
    startTime: '2026-08-12T14:20:00.000Z',
    durationMins: 1,
    toolCallCount: 0,
    totalTokens: 28_600,
    project: 'tmp',
    projectHash: PROJECT_HASH,
    ...counts(row),
  } as SessionSummary;
}

/** A count beside its unit, as the helper rows and the code-map rail print it. */
const turnsLabel = (count: number) => `${count} ${count === 1 ? 'turn' : 'turns'}`;

function cellTexts(): string[] {
  const row = screen.getAllByRole('row').find((candidate) => within(candidate).queryAllByRole('cell').length > 0);
  if (!row) throw new Error('the session list rendered no body row');
  return within(row).getAllByRole('cell').map((cell) => cell.textContent?.trim() ?? '');
}

describe('the turn count a session list prints', () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it('holds every required fixture row', () => {
    const names = cases.map((row) => row.name);
    expect((manifest.requiredNames as string[]).filter((name) => !names.includes(name))).toEqual([]);
  });

  describe.each(cases.map((row) => [row.name, row] as const))('%s', (_name, row) => {
    it('resolves the displayed count', () => {
      expect(displayedTurnCount(counts(row))).toBe(row.want);
    });

    it('prints it in the flat session list and in the row label', () => {
      render(<AllSessions sessions={[summary(row)]} />);
      const cells = cellTexts();
      expect(cells).toContain(row.printed);
      if (row.notPrinted != null) expect(cells).not.toContain(row.notPrinted);
      expect(screen.getByRole('link', { name: new RegExp(`, ${row.want} turns, `) })).toBeInTheDocument();
    });

    it('prints it in the grouped session list', async () => {
      const payload = {
        page: 1, perPage: 25, total: 1, nextItems: [], revision: '0', ordinarySessionTotal: 1, helperThreadTotal: 0,
        items: [{ kind: 'transcript', transcript: { session: summary(row) }, helperGroups: [] }],
      } as unknown as LocalSessionListPayload;
      vi.stubGlobal('fetch', vi.fn(() => Promise.resolve({ ok: true, json: async () => payload } as Response)));
      render(<GroupedSessionsSection variant="sessions" heading="all sessions" />);
      await screen.findByText('count-r1');
      // The row states its turns once, in its own facts. No column repeats them.
      const facts = [...document.querySelectorAll('[data-thread-id="count-r1"] .helper-thread-facts > span')].map((fact) => fact.textContent?.trim() ?? '');
      expect(facts).toContain(turnsLabel(row.want));
      if (row.notPrinted != null) expect(facts).not.toContain(turnsLabel(row.turnCount));
      expect(screen.getAllByRole('columnheader').map((header) => header.textContent?.trim())).not.toContain('turns');
    });

    it('prints it on a grouped helper row', async () => {
      // The owner's own counts are equal and unlike every fixture count, so
      // only the helper member can print the number under test.
      const owner = { ...summary(row), id: 'count-owner', turnCount: 3, conversationTurnCount: 3 };
      const list = {
        page: 1, perPage: 25, total: 1, nextItems: [], revision: '0', ordinarySessionTotal: 1, helperThreadTotal: 1,
        items: [{
          kind: 'transcript',
          transcript: { session: owner },
          helperGroups: [{ groupId: 'hg_count', purpose: 'helper_review', helperThreadCount: 1, memberScope: 'scope-count' }],
        }],
      };
      const members = { members: [{ kind: 'transcript', transcript: { session: summary(row) } }], nextItems: [], page: 1, perPage: 25, total: 1, revision: '0' };
      vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => Promise.resolve({
        ok: true,
        json: async () => (new URL(String(input)).pathname.endsWith('/members') ? members : list),
      } as Response)));
      render(<GroupedSessionsSection variant="sessions" heading="all sessions" />);
      await userEvent.click(await screen.findByText('1 helper thread'));
      await waitFor(() => expect(document.querySelector('[data-thread-id="count-r1"]')).not.toBeNull());
      const facts = [...document.querySelectorAll('[data-thread-id="count-r1"] .helper-thread-facts > span')].map((fact) => fact.textContent?.trim() ?? '');
      expect(facts).toContain(turnsLabel(row.want));
      if (row.notPrinted != null) expect(facts).not.toContain(turnsLabel(row.turnCount));
    });

    it('prints it in the code-map conversation list', () => {
      render(
        <ProjectRail
          projectHash={PROJECT_HASH as ProjectHash}
          projectName="tmp"
          sessions={[summary(row)]}
          coverage={null}
          recentTasks={[]}
          recentTasksError={null}
          nowMs={Date.parse('2026-08-12T15:00:00.000Z')}
        />,
      );
      const link = screen.getByRole('link', { name: 'Open the session count-r1' });
      const facts = [...link.querySelectorAll('span > span')].map((fact) => fact.textContent?.trim() ?? '');
      expect(facts).toContain(turnsLabel(row.want));
      if (row.notPrinted != null) expect(facts).not.toContain(turnsLabel(row.turnCount));
    });

    it('feeds it to the metrics page', () => {
      expect(metricsSessions([summary(row)], [])[0]?.turnCount).toBe(row.want);
    });
  });
});
