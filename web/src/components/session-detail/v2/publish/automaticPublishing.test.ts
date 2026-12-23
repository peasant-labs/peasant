import { afterEach, describe, expect, it, vi } from 'vitest';
import YAML from 'yaml';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { enableAutomaticPublishing } from './automaticPublishing';
import source from './testdata/automatic-cancel.yaml?raw';

type Call = 'save' | 'install' | 'remove';
const fixture = YAML.parse(source) as { requiredNames: string[]; cases: { name: string; after?: Call; remove?: number; requests: Call[]; error?: string }[] };

const REPOSITORY = '/work/ledger';
const CALLS = new Map<string, Call>([
  [LocalRoute.SaveAutoPublishRule.method, 'save'],
  [LocalRoute.InstallAutoPublishHooks.method, 'install'],
  [LocalRoute.DeleteAutoPublishRule.method, 'remove'],
]);

afterEach(() => vi.unstubAllGlobals());

describe('a cancel while automatic publishing is set up', () => {
  it('names its fixture cases', () => expect(fixture.cases.map(({ name }) => name)).toEqual(fixture.requiredNames));

  it.each(fixture.cases)('$name', async ({ after, remove, requests, error }) => {
    const asked: Call[] = [];
    const repository = { path: REPOSITORY, hooks: [{ event: 'pre-push', status: 'installed' }] };
    const answers: Record<Call, () => Response> = {
      save: () => Response.json({ id: 'rule-1', kind: 'folder', match: REPOSITORY, events: ['pre-push'], collectives: [], repositories: [repository] }),
      install: () => Response.json(repository),
      remove: () => (remove === 200 ? Response.json({ id: 'rule-1', repositories: [repository] }) : Response.json({ error: 'the config is read-only' }, { status: remove })),
    };
    vi.stubGlobal('fetch', async (_: RequestInfo | URL, init?: RequestInit) => {
      const call = CALLS.get(init?.method ?? '');
      if (!call) throw new Error(`unexpected request ${init?.method}`);
      asked.push(call);
      return answers[call]();
    });
    const setup = enableAutomaticPublishing('rule-1', 'sess-1', [], () => after !== undefined && asked.includes(after));
    if (error) await expect(setup).rejects.toThrow(error);
    else await setup;
    expect(asked).toEqual(requests);
  });
});
