import { useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { HelperGroupSummary } from '@peasant-labs/schema';
import { fetchHelperGroupMembers, isGroupScopeExpired, type GroupedMemberRow } from '@/lib/api/grouped';
import { firstHelperMemberPage, withHelperMemberTotal, type HelperMemberPaging } from '@/lib/sessions/helperGroups';
import { helperGroupStateKey, type ListGeneration } from '@/lib/sessions/listGeneration';

/** One group of helper threads: open or closed, and the page of it that was read. */
export interface HelperGroupState {
  readonly expanded: boolean;
  readonly paging: HelperMemberPaging;
  /** Null until a page was read. */
  readonly members: readonly GroupedMemberRow[] | null;
  readonly loading: boolean;
  readonly error: unknown;
  /** The list this group came from changed: its threads stay hidden until the list is read again. */
  readonly scopeExpired: boolean;
}

const CLOSED: HelperGroupState = Object.freeze({ expanded: false, paging: firstHelperMemberPage(), members: null, loading: false, error: null, scopeExpired: false });

export interface HelperGroups {
  readonly of: (group: HelperGroupSummary) => HelperGroupState;
  readonly toggle: (group: HelperGroupSummary) => void;
  readonly read: (group: HelperGroupSummary, page: number) => void;
}

/**
 * The helper groups of one grouped list. Each keeps its own page, and its
 * threads are read only when it opens, with the scope the list issued. The
 * state belongs to one read of the list, so a list read again starts every
 * group closed, also when it hands back the same scope.
 */
export function useHelperGroups(generation: ListGeneration): HelperGroups {
  const [states, setStates] = useState<ReadonlyMap<string, HelperGroupState>>(new Map());
  const latest = useRef(states);
  const current = useRef(generation);

  const patch = useCallback((key: string, change: Partial<HelperGroupState> | ((before: HelperGroupState) => Partial<HelperGroupState>)) => {
    const before = latest.current.get(key) ?? CLOSED;
    latest.current = new Map(latest.current).set(key, { ...before, ...(typeof change === 'function' ? change(before) : change) });
    setStates(latest.current);
  }, []);

  // Before the new list can be clicked: later, this would close a group that was just opened.
  useLayoutEffect(() => {
    if (current.current === generation) return;
    current.current = generation;
    latest.current = new Map();
    setStates(latest.current);
  }, [generation]);

  const read = useCallback((group: HelperGroupSummary, page: number) => {
    const key = helperGroupStateKey(generation, group.groupId);
    const before = latest.current.get(key) ?? CLOSED;
    if (before.loading) return;
    patch(key, { loading: true, error: null });
    const settle = (change: Parameters<typeof patch>[1]) => { if (current.current === generation) patch(key, change); };
    fetchHelperGroupMembers({ groupId: group.groupId, scope: group.memberScope, page, perPage: before.paging.perPage })
      .then((answer) => settle(({ paging }) => ({ loading: false, members: answer.members, paging: withHelperMemberTotal(paging, answer) })))
      .catch((error: unknown) => settle(isGroupScopeExpired(error) ? { loading: false, scopeExpired: true, members: null } : { loading: false, error }));
  }, [generation, patch]);

  const toggle = useCallback((group: HelperGroupSummary) => {
    const key = helperGroupStateKey(generation, group.groupId);
    const before = latest.current.get(key) ?? CLOSED;
    patch(key, { expanded: !before.expanded });
    if (!before.expanded && !before.scopeExpired && before.members === null) read(group, before.paging.page);
  }, [generation, patch, read]);

  const of = useCallback((group: HelperGroupSummary) => states.get(helperGroupStateKey(generation, group.groupId)) ?? CLOSED, [states, generation]);
  return useMemo(() => ({ of, toggle, read }), [of, toggle, read]);
}
