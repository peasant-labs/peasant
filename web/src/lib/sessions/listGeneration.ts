/**
 * List generations: which read of a grouped list a helper group's loaded
 * member state belongs to.
 *
 * A grouped list read hands back the same member scope for a group it has
 * already scoped under the same filters, so a refreshed list can carry exactly
 * the scopes the previous read did. Member state keyed on the scope would then
 * survive a refresh: the members fetched before it would stay on screen, and a
 * member re-selected after it would never be fetched again. The host instead
 * advances the generation every time it commits a freshly read list, and keys
 * each group's member state on the generation and the group, so every refresh
 * starts each group from nothing.
 */

declare const listGenerationBrand: unique symbol;

/** One committed read of a grouped list. Only this module makes one. */
export type ListGeneration = number & { readonly [listGenerationBrand]: true };

/** The generation a host holds before its first list read commits. */
export const INITIAL_LIST_GENERATION = 0 as ListGeneration;

/** The generation of the next committed list read. */
export function nextListGeneration(previous: ListGeneration): ListGeneration {
  return (previous + 1) as ListGeneration;
}

/** The key one helper group's member state is held under for one list read. */
export function helperGroupStateKey(generation: ListGeneration, groupId: string): string {
  return `${generation}:${groupId}`;
}
