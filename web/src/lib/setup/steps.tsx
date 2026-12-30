import { KICKSTART_ROUTE } from '@/lib/kickstart/entry';

/** The id of the optional step on the rail and in the address. The server's steps use their own keys. */
export const FIRST_SESSIONS_STEP = 'first-sessions';

/**
 * Where in setup a page address opens. The three steps have no address of their
 * own: their answers live in one session on the server, and a reload joins it
 * from the start. The choice of first sessions has one, because by then setup is
 * saved and a reload must not ask the three steps again.
 */
export const SETUP_STEP_PARAM = 'step';
export const FIRST_SESSIONS_HREF = `${KICKSTART_ROUTE}?${SETUP_STEP_PARAM}=${FIRST_SESSIONS_STEP}`;

/** Whether an address opens the first sessions. Any other value opens setup from the start. */
export function opensFirstSessions(raw: string | null | undefined): boolean {
  return raw === FIRST_SESSIONS_STEP;
}

/**
 * The optional step as the rail draws it, after the server's steps. Its dashed
 * mark shows that it is optional. The mark is not spoken, so the name says it,
 * and the drawn label keeps to one line like the steps before it.
 */
export const FIRST_SESSIONS_RAIL_STEP = Object.freeze({
  id: FIRST_SESSIONS_STEP,
  label: <>first sessions<span className="sr-only"> (optional)</span></>,
  optional: true,
});

/** The rail while the server's steps are not in hand: after the save, on a reload. */
export const SAVED_STEPS = Object.freeze([
  { id: 'village', label: "how you'll use" },
  { id: 'import-privacy', label: 'import & privacy' },
  { id: 'review', label: 'review & save' },
] as const);
