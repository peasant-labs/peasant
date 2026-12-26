import { closed } from '@peasant-labs/fairtrade/closed-value';
import { HomeColumn } from '@/components/home/homeColumns';

/**
 * The columns of the session lists behind home's view menu and of a project's
 * own page. They share home's members where both have the column, so a column
 * chosen on home reads the same here.
 */
export const ListColumn = Object.freeze({
  Session: HomeColumn.Session,
  Project: HomeColumn.Project,
  Turns: HomeColumn.Turns,
  Duration: HomeColumn.Duration,
  When: HomeColumn.When,
  Tokens: HomeColumn.Tokens,
  Harness: closed('harness', 'harness'),
  Inputs: closed('inputs', 'input submissions'),
  Started: closed('started', 'started'),
} as const);
export type ListColumn = (typeof ListColumn)[keyof typeof ListColumn];

export const ALL_LIST_COLUMNS = Object.freeze([
  ListColumn.Session,
  ListColumn.Project,
  ListColumn.Turns,
  ListColumn.Duration,
  ListColumn.When,
  ListColumn.Tokens,
  ListColumn.Harness,
  ListColumn.Inputs,
  ListColumn.Started,
] as const);

type MissingListColumn = Exclude<ListColumn, (typeof ALL_LIST_COLUMNS)[number]>;
const _allListColumns: MissingListColumn extends never ? true : never = true;

/** The columns a list starts with: home's. The others are the reader's to add. */
export const DEFAULT_LIST_COLUMNS: readonly ListColumn[] = Object.freeze([
  ListColumn.Session,
  ListColumn.Project,
  ListColumn.Turns,
  ListColumn.Duration,
  ListColumn.When,
]);

const COLUMN_BY_WIRE: ReadonlyMap<unknown, ListColumn> = new Map(ALL_LIST_COLUMNS.map((column) => [column.wire, column]));

/** The list columns named by these wires, in table order. The title always shows. Unknown wires name none. */
export function listColumnsOf(wires: readonly unknown[]): readonly ListColumn[] {
  const chosen = new Set(wires.map((wire) => COLUMN_BY_WIRE.get(wire)));
  return ALL_LIST_COLUMNS.filter((column) => column === ListColumn.Session || chosen.has(column));
}

/** Where this device keeps the columns of these lists. Home keeps its own under `peasant.home`. */
export const LIST_COLUMNS_KEY = 'peasant.lists';

function storageOrNull(): Storage | null {
  return typeof window === 'undefined' ? null : window.localStorage;
}

/** The columns this device chose, or the default ones when it chose none. */
export function readListColumns(storage: Pick<Storage, 'getItem'> | null = storageOrNull()): readonly ListColumn[] {
  try {
    const saved: unknown = JSON.parse(storage?.getItem(LIST_COLUMNS_KEY) ?? 'null');
    const wires = typeof saved === 'object' && saved !== null && 'visibleColumns' in saved ? saved.visibleColumns : null;
    return Array.isArray(wires) ? listColumnsOf(wires) : DEFAULT_LIST_COLUMNS;
  } catch {
    return DEFAULT_LIST_COLUMNS;
  }
}

/** Keep the chosen columns on this device. A device that refuses keeps showing them until the page closes. */
export function writeListColumns(columns: readonly ListColumn[], storage: Pick<Storage, 'setItem'> | null = storageOrNull()): void {
  try {
    storage?.setItem(LIST_COLUMNS_KEY, JSON.stringify({ visibleColumns: columns }));
  } catch {
    // Quota or private mode: the choice is a convenience, not a requirement.
  }
}
