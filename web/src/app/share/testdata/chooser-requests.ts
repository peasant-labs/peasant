import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { closed } from '@peasant-labs/fairtrade/closed-value';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';

/** The chooser's request manifest, shared with the Go route test. */
const CHOOSER_REQUESTS_PATH = 'src/app/share/testdata/chooser-requests.yaml';

/** The kinds of request the manifest lists. The Go route test reads the same wire values. */
const ChooserRequestKind = Object.freeze({
  List: closed('list', 'grouped sync list read'),
  Members: closed('members', 'helper group member expansion'),
} as const);
type ChooserRequestKind = (typeof ChooserRequestKind)[keyof typeof ChooserRequestKind];
const ALL_CHOOSER_REQUEST_KINDS = Object.freeze([ChooserRequestKind.List, ChooserRequestKind.Members] as const);
type MissingChooserRequestKind = Exclude<ChooserRequestKind, (typeof ALL_CHOOSER_REQUEST_KINDS)[number]>;
const _allChooserRequestKinds: MissingChooserRequestKind extends never ? true : never = true;
void _allChooserRequestKinds;

const CHOOSER_REQUEST_KIND_BY_WIRE: Readonly<Record<string, ChooserRequestKind>> = Object.freeze(
  Object.fromEntries(ALL_CHOOSER_REQUEST_KINDS.map((kind) => [kind.wire, kind])),
);

function parseChooserRequestKind(value: unknown, label: string): ChooserRequestKind {
  if (typeof value !== 'string' || !Object.hasOwn(CHOOSER_REQUEST_KIND_BY_WIRE, value)) {
    throw new Error(`${label} must be one of ${ALL_CHOOSER_REQUEST_KINDS.map(String).join(', ')}`);
  }
  return CHOOSER_REQUEST_KIND_BY_WIRE[value];
}

const GROUP_ID_PLACEHOLDER = '{groupId}';
const SCOPE_PLACEHOLDER = '{scope}';

export interface ChooserRequests {
  /** The grouped sync reads the chooser sends while it drains two pages, in order. */
  listPaths: string[];
  /** The first member page the chooser requests for one helper group. */
  memberPath(groupId: string, scope: string): string;
}

/**
 * Load the chooser's request manifest. The Go route test sends these same paths
 * to the real sync and member routes, so a request the server refuses cannot
 * pass both tests.
 */
export function loadChooserRequests(): ChooserRequests {
  const label = 'share chooser requests';
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), CHOOSER_REQUESTS_PATH), 'utf8'), label),
    label,
  );
  requireExactRequiredFields(root, ['requiredNames', 'cases'], label);
  if (!Array.isArray(root.requiredNames) || !Array.isArray(root.cases)) throw new Error(`${label} needs requiredNames and cases lists`);
  const records = root.cases.map((row, index) => {
    const record = requireRecord(row, `${label}.cases[${index}]`);
    requireExactRequiredFields(record, ['name', 'kind', 'path'], `${label}.cases[${index}]`);
    return record;
  });
  requireUniqueNames(records, `${label}.cases`);
  const cases = records.map((record, index) => {
    if (typeof record.path !== 'string' || record.path === '') throw new Error(`${label}.cases[${index}].path must be a non-empty string`);
    return { name: String(record.name), kind: parseChooserRequestKind(record.kind, `${label}.cases[${index}].kind`), path: record.path };
  });
  const names = cases.map((row) => row.name);
  if (JSON.stringify(names) !== JSON.stringify(root.requiredNames)) {
    throw new Error(`${label} must list exactly its required names, in order; a case is missing, renamed or reordered`);
  }
  const listPaths = cases.filter((row) => row.kind === ChooserRequestKind.List).map((row) => row.path);
  const members = cases.filter((row) => row.kind === ChooserRequestKind.Members);
  if (members.length !== 1) throw new Error(`${label} must name exactly one member expansion`);
  const template = members[0].path;
  if (!template.includes(GROUP_ID_PLACEHOLDER) || !template.includes(SCOPE_PLACEHOLDER)) {
    throw new Error(`${label} member expansion must carry the ${GROUP_ID_PLACEHOLDER} and ${SCOPE_PLACEHOLDER} placeholders`);
  }
  return {
    listPaths,
    memberPath: (groupId, scope) => template
      .replace(GROUP_ID_PLACEHOLDER, encodeURIComponent(groupId))
      .replace(SCOPE_PLACEHOLDER, encodeURIComponent(scope)),
  };
}
