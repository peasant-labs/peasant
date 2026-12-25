'use client';

import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';
import { useCallback, useState, type ReactNode } from 'react';
import {
  HelperGroup,
  HelperGroupListItem,
  HelperThreadRow,
  type HelperThreadRowProps,
} from '@/lib/ft-ui';
import {
  fetchHelperGroupMembers,
  isGroupScopeExpired,
  type GroupedMemberRow,
  type LocalSessionListItem,
  type LocalSessionRow,
} from '@/lib/api/grouped';
import { parseProjectHash, transcriptHref } from '@/lib/navigation/projectRoutes';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import {
  firstHelperMemberPage,
  helperMemberPageWindow,
  withHelperMemberTotal,
  type HelperMemberPaging,
} from '@/lib/sessions/helperGroups';
import { helperGroupStateKey, type ListGeneration } from '@/lib/sessions/listGeneration';
import { ArtifactIdentityLine } from '@/lib/identity/ArtifactIdentityLine';
import { ArtifactIdentityRole, listedOwner } from '@/lib/identity/artifactIdentity';
import { ServerText } from '@/components/ServerText';
import { discoveryErrorMessage } from '@/lib/selectionGuidance';

/**
 * Explicit, host-owned per-member selection.
 *
 * Selecting one member adds or removes EXACTLY that member's identity: the
 * owner row and the owner's other helpers are never implied, so a selection can
 * never widen to a parent, a sibling or a pulled transcript. A host that draws
 * per-member checkboxes supplies this; a browse-only mount omits it.
 */
export interface GroupedSelection {
  selectedIds: ReadonlySet<string>;
  onSelect(id: string, selected: boolean): void;
}

/** Short, stable handle for a session id when no title or preview exists. */
function shortId(id: string): string {
  return id.length > 8 ? id.slice(0, 8) : id;
}

/**
 * Display title for one session row: the stored title the grouped page carries,
 * the redaction-safe preview, then the short id. The grouped list and sync
 * routes set the stored title; the search variant omits it because its match
 * rows already carry the matched content.
 */
export function groupedRowTitle(row: LocalSessionRow): string {
  const stored = row.title?.trim();
  if (stored) return stored;
  const preview = row.session.preview?.trim();
  if (preview) return preview;
  return shortId(row.session.id);
}

/** The individual identity of one item, or null for a context container. */
function itemSessionId(item: LocalSessionListItem): string | null {
  return item.transcript?.session.id ?? null;
}

/** The stable key for one item's rendered row. */
export function itemKey(item: LocalSessionListItem): string {
  return itemSessionId(item) ?? item.context?.groupId ?? JSON.stringify(item);
}

/**
 * The bare project keys one grouped item belongs to. A context container has no
 * transcript and so names no group: it renders in the table's ungrouped bucket
 * rather than inventing a project key.
 */
export function itemProjectKeys(item: LocalSessionListItem): readonly string[] {
  const hash = item.transcript?.session.projectHash;
  return hash ? [hash] : [];
}

/** The row's own facts. The table names the harness in its column, so the row leaves it out. */
function rowPresentation(
  row: LocalSessionRow,
): Pick<HelperThreadRowProps, 'id' | 'title' | 'inputSubmissionCount' | 'turnCount' | 'href'> {
  const projectHash = parseProjectHash(row.session.projectHash);
  return {
    id: row.session.id,
    title: groupedRowTitle(row),
    inputSubmissionCount: row.session.inputSubmissionCount,
    turnCount: displayedTurnCount(row.session),
    href: projectHash ? transcriptHref(projectHash, row.session.id) : undefined,
  };
}

/**
 * Render one session row. A helper member may itself own helpers, so the same
 * presenter recurses through `HelperGroupListItem` when the row carries its own
 * groups — the immediate-owner grouping is preserved rather than flat-mapped.
 */
function SessionRow({
  row,
  groups,
  listGeneration,
  selection,
  onRefreshList,
  rowDetail,
}: {
  row: LocalSessionRow;
  groups: NonNullable<LocalSessionListItem['helperGroups']>;
  listGeneration: ListGeneration;
  selection?: GroupedSelection;
  onRefreshList: () => void;
  rowDetail?: (row: LocalSessionRow) => ReactNode;
}) {
  const presentation = rowPresentation(row);
  const selected = selection?.selectedIds.has(row.session.id) ?? false;
  const rowElement = (
    <div style={{ display: 'contents' }} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      <HelperThreadRow
        {...presentation}
        selected={selection ? selected : undefined}
        onSelect={selection ? (id, next) => selection.onSelect(id, next) : undefined}
      >
        <ArtifactIdentityLine
          role={ArtifactIdentityRole.Owner}
          identity={listedOwner(row.session.owner)}
          className="block font-mono text-xs text-ink-3"
        />
        {rowDetail?.(row)}
      </HelperThreadRow>
    </div>
  );
  if (groups.length === 0) return rowElement;
  return (
    <HelperGroupListItem owner={rowElement}>
      {groups.map((group) => (
        <MountedHelperGroup
          key={helperGroupStateKey(listGeneration, group.groupId)}
          groupId={group.groupId}
          memberScope={group.memberScope}
          helperThreadCount={group.helperThreadCount}
          listGeneration={listGeneration}
          selection={selection}
          onRefreshList={onRefreshList}
          rowDetail={rowDetail}
        />
      ))}
    </HelperGroupListItem>
  );
}

/**
 * One expanded helper group: it owns ITS OWN member paging state, so two
 * rendered groups never share a page, a page size or a loaded member set. The
 * host keys it on the list read and the group, so a refreshed list mounts it
 * afresh even when the read hands back the same scope.
 *
 * Members are fetched lazily when the disclosure opens, using the opaque scope
 * the list issued — never a widened query. An expired scope fails closed: the
 * members stay hidden and only an originating-list refresh is offered.
 */
function MountedHelperGroup({
  groupId,
  memberScope,
  helperThreadCount,
  listGeneration,
  selection,
  onRefreshList,
  rowDetail,
}: {
  groupId: string;
  memberScope: string;
  helperThreadCount: number;
  listGeneration: ListGeneration;
  selection?: GroupedSelection;
  onRefreshList: () => void;
  rowDetail?: (row: LocalSessionRow) => ReactNode;
}) {
  const [expanded, setExpanded] = useState(false);
  const [paging, setPaging] = useState<HelperMemberPaging>(() => firstHelperMemberPage());
  const [members, setMembers] = useState<GroupedMemberRow[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [scopeExpired, setScopeExpired] = useState(false);

  const load = useCallback(
    async (page: number) => {
      setLoading(true);
      setError(null);
      try {
        const payload = await fetchHelperGroupMembers({
          groupId,
          scope: memberScope,
          page,
          perPage: paging.perPage,
        });
        setMembers(payload.members);
        setPaging((current) =>
          withHelperMemberTotal(current, { page: payload.page, total: payload.total }),
        );
      } catch (cause) {
        if (isGroupScopeExpired(cause)) {
          setScopeExpired(true);
          setMembers(null);
        } else {
          setError(cause);
        }
      } finally {
        setLoading(false);
      }
    },
    [groupId, memberScope, paging.perPage],
  );

  const handleExpandedChange = useCallback(
    (next: boolean) => {
      setExpanded(next);
      if (next && !scopeExpired && members === null && !loading) void load(paging.page);
    },
    [scopeExpired, members, loading, load, paging.page],
  );

  const pageWindow = helperMemberPageWindow(paging);
  const memberRows = members ?? [];
  const isMemberSelected =
    selection === undefined ? undefined : (row: unknown) => {
      const item = row as GroupedMemberRow;
      const id = itemSessionId(item);
      return id !== null && selection.selectedIds.has(id);
    };

  let footer: ReactNode = null;
  if (expanded && !scopeExpired && members !== null) {
    footer = (
      <div
        className="flex flex-wrap items-center justify-between gap-3 px-3 py-2"
        data-helper-member-paging="true"
      >
        <span className="font-mono text-xs text-ink-4 tabular-nums whitespace-nowrap">
          page {paging.page} of {pageWindow.pageCount}
        </span>
        <span className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => void load(paging.page - 1)}
            disabled={!pageWindow.hasPrevious || loading}
            className="btn btn-secondary btn-sm"
          >
            previous
          </button>
          <button
            type="button"
            onClick={() => void load(paging.page + 1)}
            disabled={!pageWindow.hasNext || loading}
            className="btn btn-secondary btn-sm"
          >
            next
          </button>
        </span>
      </div>
    );
  }

  return (
    <>
      <HelperGroup
        groupId={groupId}
        memberScope={memberScope}
        helperThreadCount={helperThreadCount}
        members={memberRows}
        getMemberKey={(row: unknown) => itemKey(row as GroupedMemberRow)}
        renderMember={(row: unknown) => {
          const member = (row as GroupedMemberRow).transcript;
          if (!member) {
            throw new Error(
              'The grouped helper member could not be rendered because the member item in renderMember is not a transcript row. No member was displayed, because a non-transcript member would misstate the saved helper identity. Refetch the member page; if it repeats, confirm the Peasant server and @peasant-labs/schema contract versions match.',
            );
          }
          return (
            <SessionRow
              row={member}
              groups={(row as GroupedMemberRow).helperGroups ?? []}
              listGeneration={listGeneration}
              selection={selection}
              onRefreshList={onRefreshList}
              rowDetail={rowDetail}
            />
          );
        }}
        expanded={expanded}
        onExpandedChange={handleExpandedChange}
        scopeExpired={scopeExpired}
        onRefreshList={onRefreshList}
        isMemberSelected={isMemberSelected}
        memberFooter={footer}
      />
      {error !== null && (
        <p role="alert" className="px-3 py-2 text-xs text-danger">
          <ServerText>{discoveryErrorMessage(error)}</ServerText>
        </p>
      )}
    </>
  );
}

/**
 * One grouped item as one shared-table row's session cell. An ordinary
 * transcript keeps its saved helpers collapsed underneath; an owner outside the
 * result becomes an explicit context container rather than a fake row.
 */
export function GroupedItemCell({
  item,
  listGeneration,
  selection,
  onRefreshList,
  rowDetail,
}: {
  item: LocalSessionListItem;
  /** The list read this item came from; its helper groups' state is held per read. */
  listGeneration: ListGeneration;
  selection?: GroupedSelection;
  onRefreshList: () => void;
  rowDetail?: (row: LocalSessionRow) => ReactNode;
}) {
  if (item.transcript) {
    return (
      <SessionRow
        row={item.transcript}
        groups={item.helperGroups ?? []}
        listGeneration={listGeneration}
        selection={selection}
        onRefreshList={onRefreshList}
        rowDetail={rowDetail}
      />
    );
  }
  return (
    <HelperGroupListItem ownerStatus={item.context?.ownerStatus}>
      {(item.helperGroups ?? []).map((group) => (
        <MountedHelperGroup
          key={helperGroupStateKey(listGeneration, group.groupId)}
          groupId={group.groupId}
          memberScope={group.memberScope}
          helperThreadCount={group.helperThreadCount}
          listGeneration={listGeneration}
          selection={selection}
          onRefreshList={onRefreshList}
          rowDetail={rowDetail}
        />
      ))}
    </HelperGroupListItem>
  );
}
