import { afterEach, describe, expect, it } from 'vitest';
import { parse } from 'yaml';
import { HOME_DEVICE_KEY, readHomeDeviceView } from '@/lib/home/deviceView';
import { LIST_COLUMNS_KEY, listColumnsOf, readListColumns, writeListColumns } from './listColumns';
import source from './testdata/list_columns.yaml?raw';

const fixture = parse(source) as { requiredNames: string[]; cases: { name: string; saved?: string; columns: string[] }[] };
/** Columns home saved on this device in 0.45.0. */
const HOME_SAVED = '{"visibleColumns":["session","turns","state"],"columnsChosen":true,"collapsed":["project:a"]}';

afterEach(() => window.localStorage.clear());

describe('the columns of the session lists', () => {
  it('keeps every required case', () => {
    expect(fixture.cases.map(({ name }) => name)).toEqual(fixture.requiredNames);
  });

  it.each(fixture.cases)('$name', ({ saved, columns }) => {
    if (saved !== undefined) window.localStorage.setItem(LIST_COLUMNS_KEY, saved);
    expect(readListColumns().map(({ wire }) => wire)).toEqual(columns);
  });

  it('reads back what it wrote, and leaves the columns home saved alone', () => {
    window.localStorage.setItem(HOME_DEVICE_KEY, HOME_SAVED);
    const home = readHomeDeviceView();
    const chosen = listColumnsOf(['harness', 'inputs']);
    writeListColumns(chosen);
    expect(readListColumns()).toEqual(chosen);
    expect(window.localStorage.getItem(HOME_DEVICE_KEY)).toBe(HOME_SAVED);
    expect(readHomeDeviceView()).toEqual(home);
  });
});
