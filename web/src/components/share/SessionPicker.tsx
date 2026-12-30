'use client';

import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, ChevronRight, SlidersHorizontal } from 'lucide-react';
import { Button, Checkbox, ProviderName, PublishStateLabel } from '@/lib/ft-ui';
import { SearchField } from '@/components/SearchField';
import { ChoiceMenu } from '@/components/ChoiceMenu';
import { formatRelative } from '@/app/review/[[...segments]]/format';
import type { ShareHierarchySession, ShareHelperContext, ShareHelperGroup, ShareSession } from '@/lib/share/types';
import { ALL_CHOOSER_STATUSES, ChooserStatus, chooserPublishState, filterChooserSessions, isSingleBranchProject, parseChooserStatus } from '@/lib/share/chooserFilter';
import { groupShareHierarchy, isSelectable } from '@/lib/share/group';
import { projectNames } from '@/lib/quality/projectNames';
import { decodeProjectPath } from '@/lib/quality/utils';
import { sessionTitle, titleHoldsWords } from '@/lib/share/sessionLabel';
import { HelperGroupTree, type HelperMembersPage } from '@/components/share/HelperGroupTree';
import type { SetShareFooterActions } from '@/components/share/footer-actions';
import { hasTokenCount } from '@/lib/sessions/columns';
import type { ListGeneration } from '@/lib/sessions/listGeneration';
import { conditionalFeedbackMaskProps, feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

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
  /** The helper members read so far, by id: one can be picked, and its tokens count. */
  memberSessions?: ReadonlyMap<string, ShareSession>;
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

const counted = (count: number, one: string, many: string) => (count > 0 ? [`${count.toLocaleString('en-US')} ${count === 1 ? one : many}`] : []);

/** What a project lists: "36 sessions, 3 subagents". A part without any goes unsaid. */
const projectCounts = (sessions: number, subagents: number) => [
  ...counted(sessions, 'session', 'sessions'),
  ...counted(subagents, 'subagent', 'subagents'),
].join(', ');

const SESSION_CHECKBOX = 'select session ';

/** The accessible name of a session's checkbox on the share chooser. */
export function sessionCheckboxLabel(sessionId: string): string {
  return `${SESSION_CHECKBOX}${sessionId}`;
}

/** The words the chooser's own controls and levels carry. */
export const SessionPickerLabels = Object.freeze({
  Chooser: 'choose sessions to publish',
  Search: 'search sessions to publish',
  Filters: 'filters',
  SelectAll: 'select all',
  DeselectAll: 'deselect all',
  Next: 'next: redact',
  NoMatch: 'no session here matches. clear the search or the filter to see them all.',
  /** Any session's checkbox. */
  AnySession: new RegExp(`^${SESSION_CHECKBOX}`),
  project: (name: string) => `select project ${name}`,
  projectRow: (name: string, sessions: number, subagents = 0) => `${name} ${projectCounts(sessions, subagents)}`,
  location: (label: string) => `repository location ${label}`,
  branch: (name: string) => `branch ${name || 'unknown'}`,
} as const);

const SessionRow = memo(function SessionRow({ session, checked, disabled, onToggle }: {
  session: ShareHierarchySession;
  checked: boolean;
  disabled: boolean;
  onToggle: (id: string, checked: boolean) => void;
}) {
  const started = Date.parse(session.startTime);
  const state = chooserPublishState(session.shareStatus);
  return <div className="share-session px-4 py-3">
    <Checkbox checked={checked} disabled={disabled} onChange={(nextChecked) => onToggle(session.id, nextChecked)} aria-label={sessionCheckboxLabel(session.id)} />
    <div className="share-session-name">
      <div className="share-session-title" {...conditionalFeedbackMaskProps(MaskCategory.TranscriptContent, titleHoldsWords(session))}>{sessionTitle(session)}</div>
      <ProviderName harness={session.provider} accent className="share-session-harness" title={session.id} />
    </div>
    <div className="share-session-facts">
      <span className="tabular-nums">{session.conversationTurns.toLocaleString('en-US')} {session.conversationTurns === 1 ? 'turn' : 'turns'}</span>
      {!Number.isNaN(started) && <span>{formatRelative(started)}</span>}
      {state ? <PublishStateLabel state={state} /> : <span>{session.shareStatus}</span>}
    </div>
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
  return <label className="check"><input ref={ref} type="checkbox" className="check-box" checked={checked} data-indeterminate={mixed || undefined} aria-checked={mixed ? 'mixed' : checked} disabled={disabled} onChange={onChange} aria-label={label} /></label>;
}

export function SessionPicker({
  sessions,
  selectedIds,
  onSelectionChange,
  onNext,
  onFooterActionsChange,
  helperContexts,
  memberSessions,
  onMemberToggle,
  loadMembers,
  onScopeExpired,
  listGeneration,
}: SessionPickerProps) {
  const [query, setQuery] = useState('');
  const [status, setStatus] = useState<ChooserStatus>(ChooserStatus.All);
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const filtering = query.trim() !== '' || status !== ChooserStatus.All;
  // Named among every project here, so a search or a filter never renames one.
  const projectName = useMemo(() => projectNames(sessions.map((session) => [session.projectHash, session.projectName])), [sessions]);
  const listed = useMemo(() => filterChooserSessions(sessions, query, status, projectName), [sessions, query, status, projectName]);
  const groups = useMemo(() => groupShareHierarchy(listed), [listed]);
  const toggleProject = (key: string) => setCollapsed((previous) => {
    const next = new Set(previous);
    if (!next.delete(key)) next.add(key);
    return next;
  });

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
  // "select all" acts on the rows the search and the filter list, and on
  // nothing they hide.
  const listedIds = useMemo(() => listed.filter(isSelectable).map((session) => session.id), [listed]);
  const allListedSelected = listedIds.length > 0 && listedIds.every((id) => selectedIds.has(id));
  const toggleListed = () => {
    if (!allListedSelected) { handleChange(new Set([...selectedIds, ...listedIds])); return; }
    if (!filtering) { handleChange(new Set()); return; }
    const unlisted = new Set(selectedIds);
    for (const id of listedIds) unlisted.delete(id);
    handleChange(unlisted);
  };
  // Zero, and so not shown, unless every picked session has a count: a part must not read as the total.
  const selectedTokens = useMemo(() => {
    const picked = [...sessions, ...memberSessions?.values() ?? []].filter((session) => selectedIds.has(session.id));
    const counts = new Map(picked.map((session) => [session.id, session.totalTokens]));
    return counts.size === selectedIds.size && [...counts.values()].every(hasTokenCount) ? [...counts.values()].reduce((total, count) => total + count, 0) : 0;
  }, [sessions, memberSessions, selectedIds]);
  const selectedTokensLabel = selectedTokens >= 1000 ? `${Math.round(selectedTokens / 1000)}k` : String(selectedTokens);

  useLayoutEffect(() => {
    onFooterActionsChange({
      primary: { label: SessionPickerLabels.Next, onClick: onNext, disabled: selectedCount === 0 },
    });
    return () => onFooterActionsChange(null);
  }, [onFooterActionsChange, onNext, selectedCount]);

  // An owner row with collapsed helper groups renders ONE fairtrade helper
  // tree: the ordinary owner row stays the tree's owner (so the project
  // hierarchy's rail and tri-state are unchanged), and the members disclose
  // under it. A session without helper groups renders exactly as before.
  const renderSessionRow = (session: ShareHierarchySession) => {
    const ordinary = (
      <SessionRow key={session.id} session={session} checked={selectedIds.has(session.id)} disabled={!selectableIds.has(session.id)} onToggle={toggleSession} />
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
            <SessionRow session={session} checked={selectedIds.has(session.id)} disabled={!selectableIds.has(session.id)} onToggle={toggleSession} />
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
      <div className="share-choose-toolbar">
        <SearchField label={SessionPickerLabels.Search} placeholder="search sessions" value={query} onChange={setQuery} />
        <ChoiceMenu
          ariaLabel={SessionPickerLabels.Filters}
          trigger={<><SlidersHorizontal aria-hidden="true" />filters{status !== ChooserStatus.All && <><span className="choice-menu-count" aria-hidden="true">1</span><span className="sr-only">, 1 set</span></>}</>}
          groups={[{
            id: 'status',
            caption: 'status',
            value: status.wire,
            items: ALL_CHOOSER_STATUSES.map((member) => ({ value: member.wire, label: member.label })),
            onChoose: (next) => setStatus(parseChooserStatus(next)),
          }]}
        />
        {/* A phone keeps the count and the action on one row: the token total waits for a wider screen. */}
        <div className="share-choose-tally">
          <div className="gms-tally min-w-0 truncate font-mono text-sm tabular-nums" role="status">{selectedCount} selected{hasTokenCount(selectedTokens) && <span className="max-[40rem]:hidden">, {selectedTokensLabel} tokens</span>}</div>
          <Button className="shrink-0" size="sm" variant="ghost" disabled={listedIds.length === 0} pressed={allListedSelected} onClick={toggleListed}>
            {allListedSelected ? SessionPickerLabels.DeselectAll : SessionPickerLabels.SelectAll}
          </Button>
        </div>
      </div>
      <div className="share-choose-list" aria-label={SessionPickerLabels.Chooser}>
        {groups.length === 0 && filtering && <p className="share-choose-empty">{SessionPickerLabels.NoMatch}</p>}
        <div className="share-rows">
        {groups.map((project) => {
          const cleanName = projectName(project.projectName);
          const fullPath = decodeProjectPath(project.projectName);
           const projectKey = projectNodeKey(project.key);
           const projectIds = selectionIndex.eligibleIds.get(projectKey) ?? [];
            const projectState = selectionState(projectKey);
          const open = !collapsed.has(project.key);
          const listId = `share-project-${project.key}`;
          const listed = project.locations.flatMap((location) => location.branches.flatMap((branch) => branch.sessions));
          const subagents = listed.filter((session) => session.subagent).length;
          return <section key={project.key} className="share-project" aria-label={`project ${cleanName}`}>
            <h2 className="share-project-head px-4 py-3" title={fullPath !== cleanName ? fullPath : undefined}>
              <TriStateCheckbox {...projectState} onChange={() => toggleDescendants(projectIds)} label={SessionPickerLabels.project(cleanName)} />
              <button type="button" className="share-project-toggle focus-mono" aria-expanded={open} aria-controls={open ? listId : undefined} onClick={() => toggleProject(project.key)}>
                {open ? <ChevronDown aria-hidden="true" /> : <ChevronRight aria-hidden="true" />}
                <span className="share-project-words">
                  <span className="share-project-name" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{cleanName}</span>
                  <span className="share-project-count tabular-nums">{projectCounts(listed.length - subagents, subagents)}</span>
                </span>
              </button>
            </h2>
            {open && <div id={listId} className="share-subtree">
            {isSingleBranchProject(project)
              ? project.locations[0].branches[0].sessions.map((session) => renderSessionRow(session))
              : project.locations.map((location) => {
               const locationKey = locationNodeKey(project.key, location.repositoryLocationId);
               const locationIds = selectionIndex.eligibleIds.get(locationKey) ?? [];
              return <section key={location.repositoryLocationId} className="share-node" aria-label={SessionPickerLabels.location(location.locationLabel)}>
               <h3 className="px-4 py-2 font-mono text-sm text-ink-2 flex items-center gap-3"><TriStateCheckbox {...selectionState(locationKey)} onChange={() => toggleDescendants(locationIds)} label={`select repository location ${location.locationLabel}`} /><span>in <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{location.locationLabel}</span></span></h3>
              <div className="share-subtree">
              {location.branches.map((branch) => {
                 const branchKey = branchNodeKey(project.key, location.repositoryLocationId, branch.branch);
                 const branchIds = selectionIndex.eligibleIds.get(branchKey) ?? [];
                return <section key={branch.branch} className="share-node" aria-label={SessionPickerLabels.branch(branch.branch)}>
                 <h4 className="px-4 py-2 font-mono text-sm text-ink-3 flex items-center gap-3"><TriStateCheckbox {...selectionState(branchKey)} onChange={() => toggleDescendants(branchIds)} label={`select branch ${branch.branch || 'unknown'}`} /><span>Git branch {branch.branch ? <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{branch.branch}</span> : 'unknown'}</span></h4>
                <div className="share-subtree">
                  {branch.sessions.map((session) => renderSessionRow(session))}
                </div>
              </section>;})}
              </div>
            </section>;})}
            </div>}
          </section>;
        })}
        </div>
        {!filtering && helperContexts && helperContexts.length > 0 && onMemberToggle && loadMembers && onScopeExpired && listGeneration !== undefined ? (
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
