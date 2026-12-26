import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { projectFolder, projectNames } from './projectNames';
import source from './testdata/project_names.yaml?raw';

const fixture = parse(source) as { requiredNames: string[]; cases: { name: string; projects: Record<string, string> }[] };

describe('the names of the projects in a list', () => {
  it('keeps every required case', () => {
    expect(fixture.cases.map(({ name }) => name)).toEqual(fixture.requiredNames);
  });

  it.each(fixture.cases)('$name', ({ projects }) => {
    const nameOf = projectNames(Object.keys(projects));
    expect(Object.fromEntries(Object.keys(projects).map((project) => [project, nameOf(project)]))).toEqual(projects);
    expect(new Set(Object.values(projects)).size).toBe(Object.keys(projects).length);
  });

  it('says the folder only of a project that is named by one', () => {
    expect(projectFolder('/home/wren/work/orchard')).toBe('/home/wren/work/orchard');
    expect(projectFolder('github.com:wren/orchard')).toBeNull();
    expect(projectFolder('orchard')).toBeNull();
  });
});
