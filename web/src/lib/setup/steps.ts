import { closed } from '@peasant-labs/fairtrade/closed-value';
import { KICKSTART_ROUTE } from '@/lib/kickstart/entry';

/**
 * Where in setup a page address opens. The three steps have no address of their
 * own: their answers live in one session on the server, and a reload joins it
 * from the start. The choice of first sessions has one, because by then setup is
 * saved and a reload must not ask the three steps again.
 */
export const SETUP_ENTRY_PARAM = 'step';

export const SetupEntry = Object.freeze({
  /** After the first save on this computer: nothing is chosen until the person chooses. */
  FirstSessions: closed('first-sessions', 'first sessions'),
  /** After a later save: the saved choice is the starting point. */
  Sessions: closed('sessions', 'sessions'),
} as const);
export type SetupEntry = (typeof SetupEntry)[keyof typeof SetupEntry];
export const ALL_SETUP_ENTRIES = Object.freeze([SetupEntry.FirstSessions, SetupEntry.Sessions] as const);
type MissingSetupEntry = Exclude<SetupEntry, (typeof ALL_SETUP_ENTRIES)[number]>;
const _allSetupEntries: MissingSetupEntry extends never ? true : never = true;
void _allSetupEntries;

const ENTRY_BY_WIRE = new Map<string, SetupEntry>(ALL_SETUP_ENTRIES.map((entry) => [entry.wire, entry]));

/** The entry an address names. A missing or unknown one opens setup from the start. */
export function parseSetupEntry(raw: string | null | undefined): SetupEntry | null {
  return raw === null || raw === undefined ? null : ENTRY_BY_WIRE.get(raw) ?? null;
}

export function setupEntryHref(entry: SetupEntry): string {
  return `${KICKSTART_ROUTE}?${SETUP_ENTRY_PARAM}=${entry.wire}`;
}

/** The id of the optional step on the rail. The server's steps use their own keys. */
export const FIRST_SESSIONS_STEP = 'first-sessions';

/** The rail while the server's steps are not in hand: after the save, on a reload. */
export const SAVED_STEPS = Object.freeze([
  { id: 'village', label: "how you'll use" },
  { id: 'import-privacy', label: 'import & privacy' },
  { id: 'review', label: 'review & save' },
] as const);
