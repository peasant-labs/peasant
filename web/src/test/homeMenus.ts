import { act, fireEvent, screen, within } from '@testing-library/react';
import type { HomeColumn } from '@/components/home/homeColumns';
import type { HomeShow } from '@/lib/home/viewState';

/**
 * Home's two menus, driven the way a person drives them: open the menu from its
 * trigger, then pick a row. The rows of a closed menu are hidden, so
 * a test that only reads them passes `{ hidden: true }` through `choiceRow`.
 */

const VIEW_TRIGGER = 'view';
const FILTERS_TRIGGER = /^filters/;

function menuOf(trigger: HTMLElement): HTMLElement {
  const id = trigger.getAttribute('aria-controls');
  const pop = id ? document.getElementById(id) : null;
  if (!pop) throw new Error(`menu trigger "${trigger.textContent}" controls no menu`);
  return pop;
}

async function pick(trigger: HTMLElement, name: string | RegExp): Promise<void> {
  if (trigger.getAttribute('aria-expanded') !== 'true') await act(async () => { fireEvent.click(trigger); });
  const row = within(menuOf(trigger)).getByRole('menuitemradio', { name });
  await act(async () => { fireEvent.click(row); });
}

/** The `view` button, or null on a page with nothing to choose. */
export const viewTrigger = (): HTMLElement | null => screen.queryByRole('button', { name: VIEW_TRIGGER });

async function openViewMenu(): Promise<HTMLElement> {
  const trigger = await screen.findByRole('button', { name: VIEW_TRIGGER });
  if (trigger.getAttribute('aria-expanded') !== 'true') await act(async () => { fireEvent.click(trigger); });
  return menuOf(trigger);
}

/** The view menu's choice for one of home's views; it opens the menu. */
export async function showChoice(show: HomeShow): Promise<HTMLElement> {
  return within(await openViewMenu()).getByRole('radio', { name: show.label });
}

/** Switches Home to one of its views. */
export async function showView(show: HomeShow): Promise<void> {
  const choice = await showChoice(show);
  await act(async () => { fireEvent.click(choice); });
}

/** Adds a column to the session table, or takes it away. */
export async function toggleColumn(column: HomeColumn): Promise<void> {
  const choice = within(await openViewMenu()).getByRole('checkbox', { name: column.label });
  await act(async () => { fireEvent.click(choice); });
}

/** The columns the view menu offers, in order. */
export async function columnChoices(): Promise<string[]> {
  return within(await openViewMenu()).getAllByRole('checkbox').map((choice) => choice.closest('label')?.textContent ?? '');
}

/** The `filters` trigger; its name counts the filters that are set. */
export function filtersTrigger(): HTMLElement {
  return screen.getByRole('button', { name: FILTERS_TRIGGER });
}

/** Picks a publish-state filter by its label. */
export async function chooseStatus(label: string): Promise<void> {
  await pick(filtersTrigger(), label);
}

/** Picks the project the list is scoped to, by its name (`all projects` clears it). */
export async function chooseProject(name: string): Promise<void> {
  await pick(filtersTrigger(), name);
}

/** The filter rows a group offers, open or not: `status` or `project`. */
export function choiceRows(group: 'status' | 'project'): HTMLElement[] {
  const menu = menuOf(filtersTrigger());
  return within(within(menu).getByRole('group', { name: group, hidden: true })).queryAllByRole('menuitemradio', { hidden: true });
}

/** One project row in the filters menu, open or not, or null. */
export function projectChoice(name: string): HTMLElement | null {
  return choiceRows('project').find((row) => row.textContent?.trim() === name) ?? null;
}
