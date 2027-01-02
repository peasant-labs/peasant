import { SelectionNodeKind, SelectionNodeState } from '@/lib/ft-ui';
import { harnessName } from '@/lib/harnessName';
import type { KickstartTree } from '@/lib/kickstart/model';
import { daysSince, formatAge, formatCount } from './format';
import { LastActive } from './lastActive';

/**
 * Projections of the served forest for the first-sessions step: search, the
 * harness and last-active filters, and grouping by Git branch. They choose which rows are drawn.
 * They never decide what is selected: a session row keeps the state the server
 * gave it, and the ids sent back are session ids only.
 *
 * A group row whose children changed is restated from the session rows drawn
 * under it, so its checkbox acts on what the reader sees. An untouched forest is
 * returned as it came, the same array.
 */
export type ForestNode = KickstartTree['nodes'][number];

export interface ForestView {
  readonly query: string;
  /** A harness as served, or null for every harness. */
  readonly harness: string | null;
  readonly lastActive: LastActive;
  readonly byBranch: boolean;
}

const isSession = (node: ForestNode) => node.kind === SelectionNodeKind.Session.wire;

export function sessionRows(nodes: readonly ForestNode[]): readonly ForestNode[] {
  return nodes.filter(isSession);
}

/** The harness of a row: its own, or the nearest one above it. */
function harnessOf(node: ForestNode, byId: ReadonlyMap<string, ForestNode>): string | null {
  const seen = new Set<string>();
  for (let at: ForestNode | undefined = node; at !== undefined && !seen.has(at.id); at = at.parentId ? byId.get(at.parentId) : undefined) {
    seen.add(at.id);
    if (at.harness) return at.harness;
  }
  return null;
}

/** The harnesses the forest holds sessions of, in the order they first appear. */
export function harnessesOf(nodes: readonly ForestNode[]): readonly string[] {
  const byId = new Map(nodes.map((node) => [node.id, node]));
  const found = new Set<string>();
  for (const node of nodes) {
    if (!isSession(node)) continue;
    const harness = harnessOf(node, byId);
    if (harness !== null) found.add(harness);
  }
  return [...found];
}

function ancestorsOf(node: ForestNode, byId: ReadonlyMap<string, ForestNode>): ForestNode[] {
  const chain: ForestNode[] = [];
  const seen = new Set([node.id]);
  let at = node.parentId ? byId.get(node.parentId) : undefined;
  while (at !== undefined && !seen.has(at.id)) {
    seen.add(at.id);
    chain.push(at);
    at = at.parentId ? byId.get(at.parentId) : undefined;
  }
  return chain;
}

/** Whether a session was active recently enough. One with no served time is drawn only under any time. */
function activeWithin(node: ForestNode, { days }: LastActive, now: Date): boolean {
  return days === null || (node.lastActiveAt !== undefined && daysSince(new Date(node.lastActiveAt), now) <= days);
}

/** Whether the query is the start of the harness's name. A word inside it is not enough: "cli" is in many titles. */
function namesHarness(harness: string | null, query: string): boolean {
  return harness !== null && harnessName(harness).toLowerCase().startsWith(query);
}

export function viewForest(nodes: readonly ForestNode[], view: ForestView, now: Date): readonly ForestNode[] {
  const query = view.query.trim().toLowerCase();
  if (query === '' && view.harness === null && view.lastActive === LastActive.AnyTime && view.byBranch) return nodes;

  const byId = new Map(nodes.map((node) => [node.id, node]));
  // A row of the project, branch or session that names the query keeps the sessions under it.
  const matches = (node: ForestNode) => query === '' || node.label.toLowerCase().includes(query);
  const kept = new Set<string>();
  for (const node of nodes) {
    if (!isSession(node)) continue;
    const above = ancestorsOf(node, byId);
    if (view.harness !== null && harnessOf(node, byId) !== view.harness) continue;
    if (!activeWithin(node, view.lastActive, now)) continue;
    if (!matches(node) && !above.some(matches) && !namesHarness(harnessOf(node, byId), query)) continue;
    kept.add(node.id);
    for (const row of above) kept.add(row.id);
  }

  const drawn = (node: ForestNode) => kept.has(node.id) && (view.byBranch || node.kind !== SelectionNodeKind.Branch.wire);
  const rows: ForestNode[] = [];
  for (const node of nodes) {
    if (!drawn(node)) continue;
    const parent = ancestorsOf(node, byId).find(drawn);
    const { parentId: _servedParent, ...rest } = node;
    rows.push(parent === undefined ? rest : { ...rest, parentId: parent.id });
  }
  return restateGroups(rows);
}

/** Group rows with the count and state of the rows now drawn under them. */
function restateGroups(rows: readonly ForestNode[]): readonly ForestNode[] {
  const byId = new Map(rows.map((node) => [node.id, node]));
  const children = new Map<string, number>();
  const states = new Map<string, Set<string>>();
  for (const node of rows) {
    if (node.parentId) children.set(node.parentId, (children.get(node.parentId) ?? 0) + 1);
    if (!isSession(node)) continue;
    for (const row of ancestorsOf(node, byId)) {
      const seen = states.get(row.id) ?? new Set<string>();
      seen.add(node.state);
      states.set(row.id, seen);
    }
  }
  return rows.map((node) => {
    if (isSession(node)) return node;
    const seen = states.get(node.id);
    const state = seen === undefined || seen.size === 0 ? node.state : seen.size === 1 ? ([...seen][0] as ForestNode['state']) : (SelectionNodeState.Some.wire as ForestNode['state']);
    return { ...node, state, childCount: children.get(node.id) ?? 0 };
  });
}

/**
 * These rows with the most recently active first at every level. A group stands
 * where its newest drawn session puts it, so the order agrees with the ages
 * {@link describeRows} says. Rows with no served time go last, and rows that tie
 * keep the server's order. Other screens read the forest in that order, so only
 * this list is sorted.
 */
export function newestFirst(rows: readonly ForestNode[]): readonly ForestNode[] {
  const byId = new Map(rows.map((node) => [node.id, node]));
  const latest = new Map<string, number>();
  const under = new Map<string | undefined, ForestNode[]>();
  for (const node of rows) {
    const parent = node.parentId && byId.has(node.parentId) ? node.parentId : undefined;
    const siblings = under.get(parent);
    if (siblings === undefined) under.set(parent, [node]);
    else siblings.push(node);
    if (node.lastActiveAt === undefined) continue;
    const at = Date.parse(node.lastActiveAt);
    for (const row of [node, ...ancestorsOf(node, byId)]) latest.set(row.id, Math.max(latest.get(row.id) ?? at, at));
  }
  const sorted: ForestNode[] = [];
  const add = (parent: string | undefined) => {
    const siblings = under.get(parent) ?? [];
    for (const node of siblings.sort((a, b) => (latest.get(b.id) ?? 0) - (latest.get(a.id) ?? 0))) {
      sorted.push(node);
      add(node.id);
    }
  };
  add(undefined);
  return sorted;
}

/** Above this many sessions the list opens as projects only: about what one screen holds. */
export const FOLD_ABOVE = 20;

/**
 * The rows that are closed before the reader folds or opens any. A short list is
 * open. In a long one every group is closed, except a project that is alone: it
 * would leave one row on the page.
 */
export function foldedAtFirst(rows: readonly ForestNode[]): readonly string[] {
  if (sessionRows(rows).length <= FOLD_ABOVE) return [];
  const roots = rows.filter((node) => !node.parentId);
  const folded = foldableIds(rows);
  return roots.length === 1 ? folded.filter((id) => id !== roots[0].id) : folded;
}

/** The rows that hold other rows: what "collapse all" folds. */
export function foldableIds(rows: readonly ForestNode[]): readonly string[] {
  const parents = new Set(rows.map((node) => node.parentId));
  return rows.filter((node) => parents.has(node.id)).map((node) => node.id);
}

const counted = (count: number, one: string, many: string) => `${formatCount(count)} ${count === 1 ? one : many}`;

/**
 * These rows with their facts in words. A group says what it holds and when any of
 * it was last active, "2 Git branches, 24 sessions, yesterday"; a session says when
 * it was last active. A time that was not served is not said.
 */
export function describeRows(rows: readonly ForestNode[], now: Date): readonly (ForestNode & { readonly facts?: string })[] {
  const byId = new Map(rows.map((node) => [node.id, node]));
  const held = new Map<string, { branches: number; sessions: number; latest: string | undefined }>();
  for (const node of rows) {
    const branch = node.kind === SelectionNodeKind.Branch.wire;
    if (!branch && !isSession(node)) continue;
    for (const row of ancestorsOf(node, byId)) {
      const sum = held.get(row.id) ?? { branches: 0, sessions: 0, latest: undefined };
      if (branch) sum.branches += 1;
      else sum.sessions += 1;
      if (node.lastActiveAt !== undefined && (sum.latest === undefined || Date.parse(node.lastActiveAt) > Date.parse(sum.latest))) sum.latest = node.lastActiveAt;
      held.set(row.id, sum);
    }
  }
  return rows.map((node) => {
    const sum = held.get(node.id);
    if (isSession(node)) return node.lastActiveAt === undefined ? node : { ...node, facts: formatAge(new Date(node.lastActiveAt), now) };
    if (sum === undefined) return node;
    const facts = [counted(sum.sessions, 'session', 'sessions')];
    if (sum.branches > 0) facts.unshift(counted(sum.branches, 'Git branch', 'Git branches'));
    if (sum.latest !== undefined) facts.push(formatAge(new Date(sum.latest), now));
    return { ...node, facts: facts.join(', ') };
  });
}

/** The ids a "select all" over these rows can act on. A locked row cannot be changed here. */
export function selectableIds(rows: readonly ForestNode[]): readonly string[] {
  const byId = new Map(rows.map((node) => [node.id, node]));
  return rows.filter((node) => isSession(node) && !node.locked && !ancestorsOf(node, byId).some((row) => row.locked)).map((node) => node.id);
}
