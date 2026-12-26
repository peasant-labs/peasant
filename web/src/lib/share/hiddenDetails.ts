/**
 * How the publish screens count what the scan hides. A detail is one text one
 * rule matched in one session: a text that appears many times counts once, as
 * it is one row in the review. Counts of several sessions add up.
 */
export const HiddenDetailUnit = Object.freeze({ one: 'detail', many: 'details' } as const);

/** The unit of the review step, whose summary line has no words of its own around the count. */
export const HiddenDetailSummaryUnit = Object.freeze({ one: 'detail hidden', many: 'details hidden' } as const);

export const HiddenDetailLabels = Object.freeze({ CountsOnce: 'a detail that appears many times counts once.' } as const);

/** "4 details hidden". */
export function hiddenDetails(count: number): string {
  return `${count.toLocaleString('en-US')} ${count === 1 ? HiddenDetailSummaryUnit.one : HiddenDetailSummaryUnit.many}`;
}
