'use client';

import { Role, type HelperGroupSummary, type SearchResult } from '@peasant-labs/schema';
import { Button, HelperGroupListItem } from '@/lib/ft-ui';
import { ServerText } from '@/components/ServerText';
import { MatchedText } from '@/components/sessions/MatchedText';
import { SessionFamily } from '@/components/sessions/sessionRow';
import type { SessionTableRow } from '@/components/sessions/SessionTable';
import type { HelperGroups, HelperGroupState } from '@/components/sessions/useHelperGroups';
import type { LocalSessionListItem, LocalSessionRow } from '@/lib/api/grouped';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { discoveryErrorMessage } from '@/lib/selectionGuidance';
import { sessionName } from '@/lib/sessionName';
import { helperMemberPageWindow } from '@/lib/sessions/helperGroups';
import { HelperThreadWord } from '@/lib/sessions/helperThreadWords';

export const HelperThreadsLabels = Object.freeze({
  Expired: `the list changed since it was read. refresh it to see these ${HelperThreadWord.Many}.`,
  Refresh: 'refresh list',
  Retry: 'try again',
  Empty: `no ${HelperThreadWord.One} to list here.`,
  Loading: `loading ${HelperThreadWord.Many}…`,
} as const);

/**
 * The bare project keys one grouped item belongs to. Helper threads whose own
 * session is not in the list name no project.
 */
export function itemProjectKeys(item: LocalSessionListItem): readonly string[] {
  const hash = item.transcript?.session.projectHash;
  return hash ? [hash] : [];
}

const familyId = ({ groupId }: HelperGroupSummary) => `helper-threads-${groupId}`;

/** A button that leaves once it is pressed gives the focus to the one that opened the group. */
function focusDisclosure(group: HelperGroupSummary) {
  document.querySelector<HTMLElement>(`[aria-controls="${familyId(group)}"]`)?.focus();
}

const ReadError = ({ error }: { error: unknown }) => <span className="home-session-note" role="alert"><ServerText>{discoveryErrorMessage(error)}</ServerText></span>;

/** How the read of an open group is going. The threads are the rows that follow. */
function HelperThreads({ group, state, onRead, onRefreshList }: {
  group: HelperGroupSummary;
  state: HelperGroupState;
  onRead: (page: number) => void;
  onRefreshList: () => void;
}) {
  const { paging, members, loading, error, scopeExpired } = state;
  if (scopeExpired) return (
    <div className="session-family-pages">
      <span className="home-session-note" role="status">{HelperThreadsLabels.Expired}</span>
      <Button variant="secondary" size="sm" onClick={() => { focusDisclosure(group); onRefreshList(); }}>{HelperThreadsLabels.Refresh}</Button>
    </div>
  );
  if (members !== null && members.length > 0) return null;
  if (error !== null) return (
    <div className="session-family-pages">
      <ReadError error={error} />
      <Button variant="secondary" size="sm" onClick={() => { focusDisclosure(group); onRead(paging.page); }}>{HelperThreadsLabels.Retry}</Button>
    </div>
  );
  return <span className="home-session-note" role="status">{members === null ? loading && HelperThreadsLabels.Loading : HelperThreadsLabels.Empty}</span>;
}

/** The pages of an open group, below its threads. A page that could not be read says so there, and its button tries again. */
function HelperPages({ group, state: { paging, loading, error }, onRead }: {
  group: HelperGroupSummary;
  state: HelperGroupState;
  onRead: (page: number) => void;
}) {
  const { pageCount, hasPrevious, hasNext } = helperMemberPageWindow(paging);
  const turn = (by: number) => () => { if (!loading) onRead(paging.page + by); };
  return (
    <div className="session-family-pages" role="group" aria-label={`pages of ${HelperThreadWord.Many}`} data-helper-member-paging={group.groupId}>
      <span className="home-session-note tabular-nums" role="status">page {paging.page} of {pageCount}</span>
      <Button variant="secondary" size="sm" disabled={!hasPrevious} onClick={turn(-1)}>previous</Button>
      <Button variant="secondary" size="sm" disabled={!hasNext} onClick={turn(1)}>next</Button>
      {error !== null && <ReadError error={error} />}
    </div>
  );
}

/** The match a row quotes: its best one. A match on the session's id has no text to quote. */
function quotedMatch(row: LocalSessionRow | null | undefined): SearchResult | null {
  const best = row?.matches?.[0];
  return best?.snippet.trim() ? best : null;
}

/** The text a search matched, with who said it. */
function Snippet({ match, query }: { match: SearchResult; query: string }) {
  return (
    <p className="session-snippet" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      <span className="session-snippet-role">{match.role === Role.User ? 'you' : match.role}: </span><MatchedText text={match.snippet} query={query} />
    </p>
  );
}

/**
 * The lines of a grouped list: each session, then the threads of its open
 * groups one step in, as home lists subagents. A thread can have groups of its
 * own. A group whose session is not in the list gets a line that says why.
 * `query` is the search the items answer, for the words to mark.
 */
export function groupedRows(items: readonly LocalSessionListItem[], groups: HelperGroups, onRefreshList: () => void, query = ''): SessionTableRow[] {
  const rows: SessionTableRow[] = [];
  const walk = (item: LocalSessionListItem, depth: number, groupKey: string | null, under: string) => {
    const { transcript, context } = item;
    const quoted = quotedMatch(transcript);
    if (!transcript && under) {
      throw new Error('A helper thread could not be listed because the answer names no session for it. Nothing was shown in its place. Confirm the Peasant server and @peasant-labs/schema contract versions match, then reload the page.');
    }
    const families = (item.helperGroups ?? []).map((group) => {
      const state = groups.of(group);
      return { group, state, members: state.expanded ? state.members ?? [] : [] };
    });
    const paged = ({ state, members }: (typeof families)[number]) => members.length > 0 && helperMemberPageWindow(state.paging).pageCount > 1;
    const pagesKey = ({ groupId }: HelperGroupSummary) => `${groupId}/pages`;
    const memberKey = ({ groupId }: HelperGroupSummary, member: LocalSessionListItem) => `${groupId}/${member.transcript?.session.id ?? ''}`;
    rows.push({
      key: under || (transcript?.session.id ?? context?.groupId ?? ''),
      depth,
      groupKey,
      session: transcript?.session ?? null,
      standIn: transcript ? undefined : <HelperGroupListItem ownerStatus={context?.ownerStatus}>{null}</HelperGroupListItem>,
      name: transcript ? sessionName(transcript.title, transcript.session.preview) : null,
      turn: quoted?.entryIndex,
      more: (quoted !== null || families.length > 0) && (
        <>
          {quoted && <Snippet match={quoted} query={query} />}
          {families.map((family) => {
            const { group, state, members } = family;
            return <SessionFamily
              key={group.groupId}
              id={familyId(group)}
              data-helper-family={group.groupId}
              word={HelperThreadWord.Many}
              count={group.helperThreadCount}
              rows={[...members.map((member) => memberKey(group, member)), ...(paged(family) ? [pagesKey(group)] : [])]}
              expanded={state.expanded}
              onToggle={() => groups.toggle(group)}
            >
              <HelperThreads group={group} state={state} onRead={(page) => groups.read(group, page)} onRefreshList={onRefreshList} />
            </SessionFamily>;
          })}
        </>
      ),
    });
    for (const family of families) {
      const { group, state, members } = family;
      for (const member of members) walk(member, depth + 1, groupKey, memberKey(group, member));
      if (paged(family)) rows.push({
        key: pagesKey(group),
        depth: depth + 1,
        groupKey,
        session: null,
        standIn: <HelperPages group={group} state={state} onRead={(page) => groups.read(group, page)} />,
        name: null,
      });
    }
  };
  for (const item of items) walk(item, 0, itemProjectKeys(item)[0] ?? null, '');
  return rows;
}
