import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import fixtureSource from './testdata/chooser-restart.yaml?raw';
import { buildGroupedSyncResponse, type GroupedSyncSessionSpec } from './testdata/grouped-sync';
import { GROUPED_SYNC_RESTART_LIMIT, ShareWizardClient } from './ShareWizardClient';
import { PublishProvider } from '@/contexts/PublishContext';
import * as useMockConfig from '@/hooks/useMockConfig';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { sessionCheckboxLabel } from '@/components/share/SessionPicker';
import { DISCOVERY_PATH } from '@/lib/api/discovery';
import { parseStrictYAML, requireExactFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';

vi.mock('@/hooks/useMockConfig');
vi.mock('next/navigation', () => ({ useSearchParams: () => new URLSearchParams() }));

interface ScriptedPage {
  page: number;
  revision: string;
  items: string[];
  next: string[];
}

interface RestartCase {
  name: string;
  responses: ScriptedPage[];
  pages: number[];
  offered?: string[];
  error?: string;
}

const LABEL = 'chooser restart fixture';

function stringList(value: unknown, path: string): string[] {
  if (!Array.isArray(value) || value.some((entry) => typeof entry !== 'string')) throw new Error(`${path} must be a list of strings`);
  return value as string[];
}

function loadRestartCases(): RestartCase[] {
  const root = requireRecord(parseStrictYAML(fixtureSource, LABEL), LABEL);
  requireExactFields(root, ['requiredNames', 'cases'], LABEL);
  if (!Array.isArray(root.cases)) throw new Error(`${LABEL} needs a cases list`);
  const required = stringList(root.requiredNames, `${LABEL}.requiredNames`);
  const records = root.cases.map((row, index) => requireRecord(row, `${LABEL}.cases[${index}]`));
  requireUniqueNames(records, `${LABEL}.cases`);
  const cases = records.map((record, index) => {
    const path = `${LABEL}.cases[${index}]`;
    requireExactFields(record, ['name', 'why', 'responses', 'pages', 'offered', 'error'], path);
    if (typeof record.why !== 'string' || record.why === '') throw new Error(`${path}.why must say what the case protects`);
    if (('offered' in record) === ('error' in record)) throw new Error(`${path} must name exactly one of offered and error`);
    if (!Array.isArray(record.responses) || !Array.isArray(record.pages)) throw new Error(`${path} needs responses and pages lists`);
    const responses = record.responses.map((row, at) => {
      const response = requireRecord(row, `${path}.responses[${at}]`);
      requireExactFields(response, ['page', 'revision', 'items', 'next'], `${path}.responses[${at}]`);
      if (typeof response.page !== 'number' || typeof response.revision !== 'string') throw new Error(`${path}.responses[${at}] needs a page number and a revision string`);
      return { page: response.page, revision: response.revision, items: stringList(response.items, `${path}.responses[${at}].items`), next: stringList(response.next, `${path}.responses[${at}].next`) };
    });
    if (record.pages.some((page) => typeof page !== 'number')) throw new Error(`${path}.pages must be page numbers`);
    return {
      name: String(record.name),
      responses,
      pages: record.pages as number[],
      offered: 'offered' in record ? stringList(record.offered, `${path}.offered`) : undefined,
      error: 'error' in record ? String(record.error) : undefined,
    };
  });
  const names = cases.map((row) => row.name);
  if (JSON.stringify(names) !== JSON.stringify(required)) {
    throw new Error(`${LABEL} must list exactly its required names, in order; a case is missing, renamed or reordered`);
  }
  return cases;
}

function spec(id: string): GroupedSyncSessionSpec {
  return { id, harness: 'codex', startTime: '2026-08-12T07:00:00Z', durationMins: 1, totalTokens: 10, turnCount: 1, project: 'alpha', projectHash: 'alpha', preview: id };
}

const cases = loadRestartCases();

const answer = (body: unknown) => ({ ok: true, status: 200, json: async () => body, text: async () => '' });
const unscripted = (error: string) => ({ ok: false, status: 500, json: async () => ({ error }), text: async () => '' });

describe('mounted Share chooser restarts when the library changes between pages', () => {
  beforeEach(() => {
    vi.mocked(useMockConfig.useMockConfig).mockReturnValue({ config: { enabled: false, web: [], tui: [] }, loading: false, error: null, refetch: vi.fn() });
  });
  afterEach(() => { vi.unstubAllGlobals(); vi.clearAllMocks(); });

  it('bounds the never-settling case at the restart limit', () => {
    const neverSettles = cases.find((row) => row.error !== undefined);
    expect(neverSettles?.pages).toHaveLength(2 * (GROUPED_SYNC_RESTART_LIMIT + 1));
  });

  for (const tc of cases) {
    it(tc.name, async () => {
      const script = [...tc.responses];
      const requested: number[] = [];
      const ids = new Set(tc.responses.flatMap((response) => [...response.items, ...response.next]));
      vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://mounted.test');
        if (url.pathname === LocalRoute.ListSyncSessionsGrouped.path()) {
          const page = Number(url.searchParams.get('page'));
          requested.push(page);
          const scripted = script.shift();
          if (!scripted || scripted.page !== page) {
            return unscripted(`unscripted request for page ${page}`);
          }
          const body = buildGroupedSyncResponse(scripted.items.map(spec), [], { page: scripted.page, revision: scripted.revision, nextSessions: scripted.next.map(spec), total: ids.size });
          return answer(body);
        }
        if (url.pathname === DISCOVERY_PATH) {
          const items = [...ids].map((sessionId) => ({ sessionId, locationLabel: 'workspace', repositoryLocationId: 'rl_workspace', branch: 'main', selectionStatus: 'selected' }));
          return answer({ items });
        }
        throw new Error(`unexpected restart fetch: ${url.pathname}`);
      }));
      render(<PublishProvider><ShareWizardClient /></PublishProvider>);

      if (tc.error !== undefined) {
        expect(await screen.findByText(new RegExp(tc.error.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))).toBeInTheDocument();
      } else {
        // Each scripted session is looked up by its checkbox; a session offered
        // twice makes the lookup throw, and a skipped one is missing.
        const offered = [...(tc.offered ?? [])].sort();
        await waitFor(() => expect([...ids].filter((id) => screen.queryByRole('checkbox', { name: sessionCheckboxLabel(id) }) !== null).sort()).toEqual(offered));
      }
      expect(requested).toEqual(tc.pages);
    });
  }
});
