import { fireEvent, screen, within } from '@testing-library/react';

/**
 * The places of a mounted session page, opened the way a person opens them:
 * from the bottom bar, from `more` beside it, or from `more graphs` over the
 * graphs. The names are fairtrade's own and it exports no member for them, so
 * the tests keep them here only.
 */
const Names = Object.freeze({
  Bar: 'session views',
  More: 'more views',
  Trace: /^full trace/,
  Graphs: 'graphs',
  MoreGraphs: 'more graphs',
  Filters: /^expand filters/,
  Unverified: 'not verified',
  Recorded: 'show where it was recorded',
});

export const TranscriptGraph = Object.freeze({ Flow: 'flow' });

const startsWith = (label: string) => new RegExp(`^${label}\\b`);

function place(name: string | RegExp): HTMLElement {
  return within(screen.getByRole('tablist', { name: Names.Bar })).getByRole('tab', { name });
}

/** The `full trace` place. */
export const tracePlace = (): HTMLElement => place(Names.Trace);

/** The `graphs` place. */
export const graphsPlace = (): HTMLElement => place(Names.Graphs);

export function openTrace(): void {
  fireEvent.click(tracePlace());
}

export function openGraphs(): void {
  fireEvent.click(graphsPlace());
}

/** Opens one of the graphs that wait behind `more graphs`; the graphs are open. */
export async function openGraph(label: string): Promise<void> {
  fireEvent.click(await screen.findByRole('button', { name: Names.MoreGraphs }));
  fireEvent.click(screen.getByRole('menuitem', { name: label }));
}

/** Opens the filters; their closed rail also says how many are on. */
export async function openFilters(): Promise<void> {
  fireEvent.click(await screen.findByRole('button', { name: Names.Filters }));
}

/** Goes from the one detected pull request to the call that recorded it. */
export function showWhereRecorded(): void {
  fireEvent.click(pullRequestEvidence());
  fireEvent.click(screen.getByRole('menuitem', { name: Names.Recorded }));
}

/** The button beside a detected pull request that says what is known about it. */
export const pullRequestEvidence = (): HTMLElement => screen.getByRole('button', { name: Names.Unverified });

/** Opens a list beside the transcript: its tab in the bar, or its row behind `more`. */
export function openList(label: string): void {
  const name = startsWith(label);
  const tab = within(screen.getByRole('tablist', { name: Names.Bar })).queryByRole('tab', { name });
  if (tab) {
    fireEvent.click(tab);
    return;
  }
  fireEvent.click(screen.getByRole('button', { name: Names.More }));
  fireEvent.click(screen.getByRole('menuitem', { name }));
}
