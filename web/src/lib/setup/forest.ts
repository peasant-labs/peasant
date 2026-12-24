import { SelectionNodeKind, SelectionNodeState } from '@/lib/ft-ui';
import type { KickstartTree } from '@/lib/kickstart/model';
import { formatCount } from './format';

/**
 * Projections of the served forest for the first-sessions step: search, the
 * harness filter and grouping by Git branch. They choose which rows are drawn.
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

export function viewForest(nodes: readonly ForestNode[], view: ForestView): readonly ForestNode[] {
  const query = view.query.trim().toLowerCase();
  if (query === '' && view.harness === null && view.byBranch) return nodes;

  const byId = new Map(nodes.map((node) => [node.id, node]));
  // A row of the project, branch or session that names the query keeps the sessions under it.
  const matches = (node: ForestNode) => query === '' || node.label.toLowerCase().includes(query);
  const kept = new Set<string>();
  for (const node of nodes) {
    if (!isSession(node)) continue;
    const above = ancestorsOf(node, byId);
    if (view.harness !== null && harnessOf(node, byId) !== view.harness) continue;
    if (!matches(node) && !above.some(matches)) continue;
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

/** The rows that hold other rows: what "collapse all" folds. */
export function foldableIds(rows: readonly ForestNode[]): readonly string[] {
  const parents = new Set(rows.map((node) => node.parentId));
  return rows.filter((node) => parents.has(node.id)).map((node) => node.id);
}

const counted = (count: number, one: string, many: string) => `${formatCount(count)} ${count === 1 ? one : many}`;

/** A group row of these rows with what it holds, in words: "2 Git branches, 24 sessions". */
export function describeGroups(rows: readonly ForestNode[]): readonly (ForestNode & { readonly facts?: string })[] {
  const byId = new Map(rows.map((node) => [node.id, node]));
  const held = new Map<string, { branches: number; sessions: number }>();
  for (const node of rows) {
    const branch = node.kind === SelectionNodeKind.Branch.wire;
    if (!branch && !isSession(node)) continue;
    for (const row of ancestorsOf(node, byId)) {
      const sum = held.get(row.id) ?? { branches: 0, sessions: 0 };
      if (branch) sum.branches += 1;
      else sum.sessions += 1;
      held.set(row.id, sum);
    }
  }
  return rows.map((node) => {
    const sum = held.get(node.id);
    if (isSession(node) || sum === undefined) return node;
    const sessions = counted(sum.sessions, 'session', 'sessions');
    return { ...node, facts: sum.branches === 0 ? sessions : `${counted(sum.branches, 'Git branch', 'Git branches')}, ${sessions}` };
  });
}

/** The ids a "select all" over these rows can act on. A locked row cannot be changed here. */
export function selectableIds(rows: readonly ForestNode[]): readonly string[] {
  const byId = new Map(rows.map((node) => [node.id, node]));
  return rows.filter((node) => isSession(node) && !node.locked && !ancestorsOf(node, byId).some((row) => row.locked)).map((node) => node.id);
}
