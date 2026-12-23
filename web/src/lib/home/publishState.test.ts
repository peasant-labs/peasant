import { LocalPublicationState, SyncStatus } from '@peasant-labs/schema';
import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { automaticGroups, rowPublishState, type RootSessionRow } from './publishState';
import source from './testdata/automatic-groups.yaml?raw';

interface GroupCase {
  name: string;
  sessions: Array<[group: string, automatic: boolean, published: boolean]>;
  groups: string[];
  labels: string[];
}

const fixture = parse(source) as { requiredNames: string[]; cases: GroupCase[] };

function rowOf([group, autoPublish, published]: GroupCase['sessions'][number], index: number): RootSessionRow & { group: string } {
  return {
    group,
    sync: { id: `s${index}`, syncStatus: SyncStatus.Synced } as RootSessionRow['sync'],
    publication: {
      sessionId: `s${index}`,
      autoPublish,
      outsideSelection: false,
      state: published ? LocalPublicationState.Published : LocalPublicationState.Unpublished,
    } as RootSessionRow['publication'],
  };
}

describe('groups that publish on their own', () => {
  it('names every required case', () => {
    expect(fixture.cases.map((entry) => entry.name)).toEqual(fixture.requiredNames);
  });

  it.each(fixture.cases)('$name', ({ sessions, groups, labels }) => {
    const rows = sessions.map(rowOf);
    const automatic = automaticGroups(rows, (row) => row.group);
    expect([...automatic]).toEqual(groups);
    expect(rows.map((row) => rowPublishState(row, automatic.has(row.group)))).toEqual(labels);
  });
});
