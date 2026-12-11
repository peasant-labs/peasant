'use client';

import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Button, Checkbox } from '@/lib/ft-ui';
import type { ShareSession, ShareHierarchySession, ShareHelperContext, ShareHelperGroup } from '@/lib/share/types';
import { groupShareHierarchy, isSelectable } from '@/lib/share/group';
import { decodeProjectPath, displayProject } from '@/lib/quality/utils';
import { sessionDay, sessionPreviewTitle, shortSessionId } from '@/lib/share/sessionLabel';
import { HelperGroupTree, type HelperMembersPage } from '@/components/share/HelperGroupTree';
import type { SetShareFooterActions } from '@/components/share/footer-actions';
import type { ListGeneration } from '@/lib/sessions/listGeneration';
import { conditionalFeedbackMaskProps, feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

/**
 * Secondary metadata for one session row, shown in the item's `meta` slot.
 * Token totals are rendered alongside this metadata in the mounted hierarchy.
 * The share-lifecycle status is shown only when it is
 * something other than the default (`new`), and the heuristic outcome only when
 * one was computed — so a clean, newly-discovered session reads as `id · date`.
 */
function sessionMeta(s: ShareSession): string {
  const parts = [shortSessionId(s.id), sessionDay(s.startTime)].filter(Boolean);
  if (s.outcome) parts.push(s.outcome);
  if (s.shareStatus !== 'new') parts.push(s.shareStatus);
  return parts.join(' · ');
}

// ---------------------------------------------------------------------------
// Session picker — project → repository location → branch → session hierarchy.
// Selection remains an eligible session-id Set; project controls preserve the
// prior tri-state cascade while nested rows explain repository identity.
// ---------------------------------------------------------------------------

interface SessionPickerProps {
  sessions: ShareHierarchySession[];
  selectedIds: Set<string>;
  onSelectionChange: (ids: Set<string>) => void;
  onNext: () => void;
  onFooterActionsChange: SetShareFooterActions;
  /** Helper-only grouped results with no ordinary owner row. */
  helperContexts?: ShareHelperContext[];
  /** Toggle exactly one helper member's transcript id. */
  onMemberToggle?: (id: string, checked: boolean) => void;
  /** Fetch one authorized helper member page for an exact scope. */
  loadMembers?: (group: ShareHelperGroup, page: number, limit: number) => Promise<HelperMembersPage>;
  /** Refresh the originating grouped list after a refused scope. */
  onScopeExpired?: () => void;
  /**
   * The list read the helper groups came from. Helper trees render only when
   * it is given with the member callbacks above, so a refreshed list always
   * starts each group's members from nothing.
   */
  listGeneration?: ListGeneration;
}

interface DescendantSelectionState {
  eligibleIds: string[];
  checked: boolean;
  mixed: boolean;
  disabled: boolean;
}

function descendantSelectionState(eligibleIds: string[], selectedCount: number): DescendantSelectionState {
  return {
    eligibleIds,
    checked: eligibleIds.length > 0 && selectedCount === eligibleIds.length,
    mixed: selectedCount > 0 && selectedCount < eligibleIds.length,
    disabled: eligibleIds.length === 0,
  };
}

interface SelectionIndex {
  eligibleIds: Map<string, string[]>;
  selectedCounts: Map<string, number>;
}

const projectNodeKey = (projectKey: string) => `p:${projectKey}`;
const locationNodeKey = (projectKey: string, locationId: string) => `l:${projectKey}:${locationId}`;
const branchNodeKey = (projectKey: string, locationId: string, branch: string) => `b:${projectKey}:${locationId}:${branch}`;

/** The accessible name of a session's checkbox on the share chooser. */
export function sessionCheckboxLabel(sessionId: string): string {
  return `select session ${sessionId}`;
}

const SessionRow = memo(function SessionRow({ session, checked, disabled, setRowElement, onToggle }: {
  session: ShareHierarchySession;
  checked: boolean;
  disabled: boolean;
  setRowElement: (key: string, element: HTMLElement | null) => void;
  onToggle: (id: string, checked: boolean) => void;
}) {
  const rowRef = useCallback((element: HTMLDivElement | null) => setRowElement(`s:${session.id}`, element), [session.id, setRowElement]);
  return <div ref={rowRef} className="flex items-center gap-3 px-4 py-3">
    <Checkbox checked={checked} disabled={disabled} onChange={(nextChecked) => onToggle(session.id, nextChecked)} aria-label={sessionCheckboxLabel(session.id)} />
    <div className="min-w-0"><div {...conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, Boolean(session.preview?.trim()))}>{sessionPreviewTitle(session.preview, session.id)}</div><div className="font-mono text-xs text-ink-3 tabular-nums">{sessionMeta(session)} · {session.totalTokens.toLocaleString()} tokens</div></div>
  </div>;
});

function TriStateCheckbox({ checked, mixed, disabled, onChange, label }: {
  checked: boolean;
  mixed: boolean;
  disabled: boolean;
  onChange: () => void;
  label: string;
}) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = mixed;
  }, [mixed]);
  return <label className="check share-hierarchy-check"><input ref={ref} type="checkbox" className="check-box" checked={checked} data-indeterminate={mixed || undefined} aria-checked={mixed ? 'mixed' : checked} disabled={disabled} onChange={onChange} aria-label={label} />{mixed && <span className="share-hierarchy-check__mixed" aria-hidden="true" />}</label>;
}

// ---------------------------------------------------------------------------
// Single-line hierarchy connector — one continuous Railway-style trace.
//
// The visible hierarchy is flattened into ordered rows carrying a typed depth
// (project 0 → repository location 1 → branch 2 → session 3). ONE continuous SVG
// path, measured from the mounted checkbox anchors, is traced through every row
// in document order: it stays vertical at the current depth column and takes a
// single square step at the deeper of two adjacent rows — in when descending,
// out when ascending — so at any y there is exactly one vertical segment. The
// step always lands in an indentation gutter, never across a row's label.
// Measuring the live anchors (instead of assuming row heights) keeps the trace
// continuous when rows wrap on a narrow viewport.
// ---------------------------------------------------------------------------

const RAIL_DEPTH = { project: 0, location: 1, branch: 2, session: 3 } as const;
/** Length (px) of the single start/end terminal cap of the trace. */
const RAIL_CAP = 6;

interface RailRow {
  key: string;
  depth: number;
}

interface RailAnchor {
  x: number;
  y: number;
  depth: number;
}

/**
 * Compose one continuous path from the ordered anchors. Between adjacent rows
 * the lone horizontal step sits at the DEEPER row's y (always an indentation
 * gutter), and the vertical changes column exactly once. The path opens and
 * closes with a single vertical cap collinear with the first/last segment, so
 * there is never a second line at any y.
 */
function buildRailPath(anchors: RailAnchor[]): string {
  if (anchors.length === 0) return '';
  const first = anchors[0];
  const parts = [`M ${first.x} ${first.y - RAIL_CAP}`, `L ${first.x} ${first.y}`];
  for (let i = 1; i < anchors.length; i++) {
    const prev = anchors[i - 1];
    const cur = anchors[i];
    if (cur.x === prev.x) {
      parts.push(`L ${cur.x} ${cur.y}`);
    } else if (cur.depth > prev.depth) {
      // Descending: fall at the parent column to the child row, then step in.
      parts.push(`L ${prev.x} ${cur.y}`, `L ${cur.x} ${cur.y}`);
    } else {
      // Ascending: step out at the deeper (previous) row, then fall to the row.
      parts.push(`L ${cur.x} ${prev.y}`, `L ${cur.x} ${cur.y}`);
    }
  }
  const last = anchors[anchors.length - 1];
  parts.push(`L ${last.x} ${last.y + RAIL_CAP}`);
  return parts.join(' ');
}

export function SessionPicker({
  sessions,
  selectedIds,
  onSelectionChange,
  onNext,
  onFooterActionsChange,
  helperContexts,
  onMemberToggle,
  loadMembers,
  onScopeExpired,
  listGeneration,
}: SessionPickerProps) {
  const groups = useMemo(() => groupShareHierarchy(sessions), [sessions]);

  // Flattened, ordered rows with typed depth — the spine the single rail traces.
  const orderedRows = useMemo<RailRow[]>(() => {
    const rows: RailRow[] = [];
    for (const project of groups) {
      rows.push({ key: `p:${project.key}`, depth: RAIL_DEPTH.project });
      for (const location of project.locations) {
        rows.push({ key: `l:${project.key}:${location.repositoryLocationId}`, depth: RAIL_DEPTH.location });
        for (const branch of location.branches) {
          rows.push({ key: `b:${project.key}:${location.repositoryLocationId}:${branch.branch}`, depth: RAIL_DEPTH.branch });
          for (const session of branch.sessions) {
            rows.push({ key: `s:${session.id}`, depth: RAIL_DEPTH.session });
          }
        }
      }
    }
    return rows;
  }, [groups]);

  const containerRef = useRef<HTMLDivElement>(null);
  const rowRefs = useRef(new Map<string, HTMLElement>());
  const setRowElement = useCallback((key: string, el: HTMLElement | null) => {
    if (el) rowRefs.current.set(key, el);
    else rowRefs.current.delete(key);
  }, []);
  const setRowRef = useCallback((key: string) => (el: HTMLElement | null) => setRowElement(key, el), [setRowElement]);
  const [railPath, setRailPath] = useState('');

  useEffect(() => {
    const container = containerRef.current;
    if (!container) return;
    let frame = 0;
    const measure = () => {
      const containerRect = container.getBoundingClientRect();
      const anchors: RailAnchor[] = [];
      for (const row of orderedRows) {
        const el = rowRefs.current.get(row.key);
        const input = el?.querySelector('input[type="checkbox"]') as HTMLElement | null;
        if (!input) return; // not laid out yet — a later observer tick retries
        const rect = input.getBoundingClientRect();
        anchors.push({
          x: rect.left + rect.width / 2 - containerRect.left,
          y: rect.top + rect.height / 2 - containerRect.top,
          depth: row.depth,
        });
      }
      if (anchors.length === 0) { setRailPath(''); return; }
      // Snap each depth to one column (its median x) so every vertical at a
      // given depth is exactly aligned — one provably single line per column.
      const byDepth = new Map<number, number[]>();
      for (const anchor of anchors) {
        const list = byDepth.get(anchor.depth) ?? [];
        list.push(anchor.x);
        byDepth.set(anchor.depth, list);
      }
      const column = new Map<number, number>();
      for (const [depth, xs] of byDepth) {
        const sorted = xs.slice().sort((a, b) => a - b);
        column.set(depth, sorted[Math.floor(sorted.length / 2)]);
      }
      for (const anchor of anchors) anchor.x = column.get(anchor.depth)!;
      setRailPath(buildRailPath(anchors));
    };
    const schedule = () => {
      if (typeof cancelAnimationFrame === 'function') cancelAnimationFrame(frame);
      frame = typeof requestAnimationFrame === 'function' ? requestAnimationFrame(measure) : (measure(), 0);
    };
    schedule();
    const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(schedule) : null;
    if (observer) {
      observer.observe(container);
      for (const el of rowRefs.current.values()) observer.observe(el);
    }
    window.addEventListener('resize', schedule);
    return () => {
      if (typeof cancelAnimationFrame === 'function') cancelAnimationFrame(frame);
      observer?.disconnect();
      window.removeEventListener('resize', schedule);
    };
  }, [orderedRows]);

  // The hierarchy shows every session so its counts stay honest. Every row,
  // project, evidence, and select-all action is intersected with this set.
  const selectableIds = useMemo(
    () => new Set(sessions.filter(isSelectable).map((s) => s.id)),
    [sessions],
  );

  // Descendant membership changes only with hierarchy/selectability. Selection
  // counts are then accumulated once per session instead of filtering every
  // ancestor's descendants during render.
  const descendantIds = useMemo(() => {
    const ids = new Map<string, string[]>();
    for (const project of groups) {
      const projectIds: string[] = [];
      for (const location of project.locations) {
        const locationIds: string[] = [];
        for (const branch of location.branches) {
          const branchIds = branch.sessions.filter((session) => selectableIds.has(session.id)).map((session) => session.id);
          ids.set(branchNodeKey(project.key, location.repositoryLocationId, branch.branch), branchIds);
          locationIds.push(...branchIds);
        }
        ids.set(locationNodeKey(project.key, location.repositoryLocationId), locationIds);
        projectIds.push(...locationIds);
      }
      ids.set(projectNodeKey(project.key), projectIds);
    }
    return ids;
  }, [groups, selectableIds]);

  const selectionIndex = useMemo<SelectionIndex>(() => {
    const selectedCounts = new Map<string, number>();
    for (const project of groups) {
      for (const location of project.locations) {
        for (const branch of location.branches) {
          const keys = [
            projectNodeKey(project.key),
            locationNodeKey(project.key, location.repositoryLocationId),
            branchNodeKey(project.key, location.repositoryLocationId, branch.branch),
          ];
          for (const session of branch.sessions) {
            if (!selectableIds.has(session.id) || !selectedIds.has(session.id)) continue;
            for (const key of keys) selectedCounts.set(key, (selectedCounts.get(key) ?? 0) + 1);
          }
        }
      }
    }
    return { eligibleIds: descendantIds, selectedCounts };
  }, [descendantIds, groups, selectableIds, selectedIds]);

  const selectionState = useCallback((key: string) => {
    const eligibleIds = selectionIndex.eligibleIds.get(key) ?? [];
    return descendantSelectionState(eligibleIds, selectionIndex.selectedCounts.get(key) ?? 0);
  }, [selectionIndex]);

  const ordinaryIds = useMemo(() => new Set(sessions.map((session) => session.id)), [sessions]);
  const handleChange = useCallback(
    (next: Set<string>) => {
      const filtered = new Set<string>();
      for (const id of next) {
        // A disabled ordinary row is never selectable. An id that is not an
        // ordinary discovery row at all (a lazily loaded helper member) is kept:
        // toggling the ordinary hierarchy must never silently drop an explicit
        // helper pick.
        if (ordinaryIds.has(id) && !selectableIds.has(id)) continue;
        filtered.add(id);
      }
      onSelectionChange(filtered);
    },
    [ordinaryIds, selectableIds, onSelectionChange],
  );
  const selectedIdsRef = useRef(selectedIds);
  selectedIdsRef.current = selectedIds;
  const toggleSession = useCallback((id: string, checked: boolean) => {
    const next = new Set(selectedIdsRef.current);
    if (checked) next.add(id); else next.delete(id);
    handleChange(next);
  }, [handleChange]);

  const toggleDescendants = useCallback((ids: string[]) => {
    let selectedCount = 0;
    for (const id of ids) if (selectedIds.has(id)) selectedCount++;
    const state = descendantSelectionState(ids, selectedCount);
    const next = new Set(selectedIds);
    for (const id of state.eligibleIds) state.checked ? next.delete(id) : next.add(id);
    handleChange(next);
  }, [handleChange, selectedIds]);

  const selectedCount = selectedIds.size;
  const selectedTokens = useMemo(() => sessions.reduce((total, session) => selectedIds.has(session.id) ? total + session.totalTokens : total, 0), [sessions, selectedIds]);
  const selectedTokensLabel = selectedTokens >= 1000 ? `${Math.round(selectedTokens / 1000)}k` : String(selectedTokens);

  useLayoutEffect(() => {
    onFooterActionsChange({
      primary: { label: 'Continue', onClick: onNext, disabled: selectedCount === 0 },
    });
    return () => onFooterActionsChange(null);
  }, [onFooterActionsChange, onNext, selectedCount]);

  // An owner row with collapsed helper groups renders ONE fairtrade helper
  // tree: the ordinary owner row stays the tree's owner (so the project
  // hierarchy's rail and tri-state are unchanged), and the members disclose
  // under it. A session without helper groups renders exactly as before.
  const renderSessionRow = (session: ShareHierarchySession) => {
    const ordinary = (
      <SessionRow key={session.id} session={session} checked={selectedIds.has(session.id)} disabled={!selectableIds.has(session.id)} setRowElement={setRowElement} onToggle={toggleSession} />
    );
    if (!session.helperGroups?.length || !onMemberToggle || !loadMembers || !onScopeExpired || listGeneration === undefined) {
      return ordinary;
    }
    return (
      <div className="share-helper-tree-scroll">
        <HelperGroupTree
          key={session.id}
          groups={session.helperGroups}
          listGeneration={listGeneration}
          owner={
            <SessionRow session={session} checked={selectedIds.has(session.id)} disabled={!selectableIds.has(session.id)} setRowElement={setRowElement} onToggle={toggleSession} />
          }
          selectedIds={selectedIds}
          onMemberToggle={onMemberToggle}
          loadMembers={loadMembers}
          onScopeExpired={onScopeExpired}
        />
      </div>
    );
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="border border-rule bg-surface" aria-label="choose sessions to contribute">
        <div className="share-choose-toolbar px-4 py-3 border-b border-rule flex items-center justify-between gap-3">
          {/* A phone keeps the count and the action on one row: the token total waits for a wider screen. */}
          <div className="gms-tally min-w-0 truncate font-mono text-sm tabular-nums">{selectedCount} selected<span className="max-[40rem]:hidden"> · {selectedTokensLabel} tokens</span></div>
          <Button className="shrink-0" size="sm" variant="ghost" pressed={selectedCount === selectableIds.size && selectableIds.size > 0} onClick={() => handleChange(selectedCount === selectableIds.size ? new Set() : new Set(selectableIds))}>
            {selectedCount === selectableIds.size && selectableIds.size > 0 ? 'deselect all' : 'select all'}
          </Button>
        </div>
        <div ref={containerRef} className="relative">
          <svg className="share-rail" aria-hidden="true">
            {railPath && <path className="share-rail__path" d={railPath} shapeRendering="crispEdges" strokeLinecap="square" />}
          </svg>
          <div className="share-rail-rows">
        {groups.map((project) => {
          const cleanName = displayProject(project.projectName);
          const fullPath = decodeProjectPath(project.projectName);
           const projectKey = projectNodeKey(project.key);
           const projectIds = selectionIndex.eligibleIds.get(projectKey) ?? [];
            const projectState = selectionState(projectKey);
          return <section key={project.key} className="border-b border-rule last:border-b-0" aria-label={`project ${cleanName}`}>
            <h2 ref={setRowRef(`p:${project.key}`)} className="px-4 py-3 font-mono font-semibold flex items-center gap-3" title={fullPath !== cleanName ? fullPath : undefined}>
               <TriStateCheckbox {...projectState} onChange={() => toggleDescendants(projectIds)} label={`select project ${cleanName}`} />
              <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{cleanName}</span>
            </h2>
            <div className="share-subtree">
            {project.locations.map((location) => {
               const locationKey = locationNodeKey(project.key, location.repositoryLocationId);
               const locationIds = selectionIndex.eligibleIds.get(locationKey) ?? [];
              return <section key={location.repositoryLocationId} className="share-node" aria-label={`repository location ${location.locationLabel}`}>
               <h3 ref={setRowRef(locationKey)} className="px-4 py-2 font-mono text-sm text-ink-2 flex items-center gap-3"><TriStateCheckbox {...selectionState(locationKey)} onChange={() => toggleDescendants(locationIds)} label={`select repository location ${location.locationLabel}`} /><span>repository location · <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{location.locationLabel}</span></span></h3>
              <div className="share-subtree">
              {location.branches.map((branch) => {
                 const branchKey = branchNodeKey(project.key, location.repositoryLocationId, branch.branch);
                 const branchIds = selectionIndex.eligibleIds.get(branchKey) ?? [];
                return <section key={branch.branch} className="share-node" aria-label={`branch ${branch.branch || 'unknown'}`}>
                 <h4 ref={setRowRef(branchKey)} className="px-4 py-2 font-mono text-sm text-ink-3 flex items-center gap-3"><TriStateCheckbox {...selectionState(branchKey)} onChange={() => toggleDescendants(branchIds)} label={`select branch ${branch.branch || 'unknown'}`} /><span>branch · {branch.branch ? <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{branch.branch}</span> : 'unknown'}</span></h4>
                <div className="share-subtree">
                  {branch.sessions.map((session) => renderSessionRow(session))}
                </div>
              </section>;})}
              </div>
            </section>;})}
            </div>
          </section>;
        })}
          </div>
        </div>
        {helperContexts && helperContexts.length > 0 && onMemberToggle && loadMembers && onScopeExpired && listGeneration !== undefined ? (
          <div className="share-helper-contexts border-t border-rule" aria-label="helpers without a visible owner">
            <div className="px-4 py-3 border-b border-rule font-mono text-sm">helpers without a visible owner</div>
            {helperContexts.map((context) => (
              <div className="share-helper-tree-scroll" key={context.groupId}>
                <HelperGroupTree
                  groups={context.helperGroups}
                  listGeneration={listGeneration}
                  ownerStatus={context.ownerStatus}
                  selectedIds={selectedIds}
                  onMemberToggle={onMemberToggle}
                  loadMembers={loadMembers}
                  onScopeExpired={onScopeExpired}
                />
              </div>
            ))}
          </div>
        ) : null}
      </div>
    </div>
  );
}
