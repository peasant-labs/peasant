import { describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { projectFolder, projectHeadings, projectNames } from './projectNames';
import source from './testdata/project_names.yaml?raw';

type Names = Record<string, string>;
const fixture = parse(source) as { requiredNames: string[]; cases: { name: string; names: Names; headings?: Names }[] };

describe('the names of the projects in a list', () => {
  it('keeps every required case', () => {
    expect(fixture.cases.map(({ name }) => name)).toEqual(fixture.requiredNames);
  });

  it.each(fixture.cases)('$name', ({ names, headings = names }) => {
    const projects = Object.keys(names);
    for (const [rule, wanted] of [[projectNames, names], [projectHeadings, headings]] as const) {
      const nameOf = rule(projects.map((project) => [project, project]));
      expect(Object.fromEntries(projects.map((project) => [project, nameOf(project)]))).toEqual(wanted);
      expect(new Set(Object.values(wanted)).size).toBe(projects.length);
    }
  });

  it('has one name for one project, whatever it was recorded with', () => {
    const nameOf = projectNames([['a', '/home/wren/work/orchard'], ['a', '/home/wren/copy/orchard'], ['b', 'github.com:hale/grain-mill']]);
    expect(['/home/wren/work/orchard', '/home/wren/copy/orchard'].map(nameOf)).toEqual(['orchard', 'orchard']);
  });

  it('says the folder only of a project that is named by one', () => {
    expect(projectFolder('/home/wren/work/orchard')).toBe('/home/wren/work/orchard');
    expect(projectFolder('github.com:wren/orchard')).toBeNull();
    expect(projectFolder('orchard')).toBeNull();
  });
});
