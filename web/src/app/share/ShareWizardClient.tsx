'use client';
import { SessionListItemKind as SchemaSessionListItemKind, SessionOrigin as SchemaSessionOrigin } from '@peasant-labs/schema';

import { displayedTurnCount } from '@/lib/sessions/displayedTurnCount';
import { useCallback, useState, useEffect, useMemo, useRef } from 'react';
import Link from 'next/link';
import { useSearchParams } from 'next/navigation';
import { CircleAlert, GitBranch, RotateCcw } from 'lucide-react';
import type {
  HelperGroupSummary,
  LocalSessionListItem,
  LocalSessionListPayload,
  LocalSessionRow,
  SessionSummary,
} from '@peasant-labs/schema';
import { Breadcrumbs } from '@/components/Breadcrumbs';
import { DocsLink } from '@/components/DocsLink';
import { ReportProblem } from '@/components/feedback/ReportProblem';
import { HarnessList } from '@/components/HarnessList';
import {
  Button,
  Skeleton,
  StepIndicator,
  type WizardStep as FtWizardStep,
} from '@/lib/ft-ui';
import { SessionPicker } from '@/components/share/SessionPicker';
import { RedactionStep } from '@/components/share/RedactionStep';
import { PushStep } from '@/components/share/PushStep';
import { usePublishState } from '@/contexts/PublishContext';
import { everyScanPassed } from '@/lib/share/redactionScan';
import type { ShareDiscoveryResult, ShareSession, ShareHierarchySession, ShareHelperContext, ShareHelperGroup } from '@/lib/share/types';
import { HelperScopeExpiredError, type HelperMembersPage } from '@/components/share/HelperGroupTree';
import { sessionTitle } from '@/lib/share/sessionLabel';
import {
  DEFAULT_REDACTION_LEVEL,
  type SelectableRedactionLevel,
} from '@/lib/share/redactions';
import { SELECTION_ROUTE } from '@/lib/kickstart/entry';
import { isSelectable, isSelectableStatus } from '@/lib/share/group';
import { fetchMockSessions } from '@/lib/share/mock-data';
import { useMockConfig } from '@/hooks/useMockConfig';
import { getApiBaseUrl } from '@/lib/api/base';
import { decodeGroupedSyncList, decodeHelperMembers } from '@/lib/api/grouped-sync';
import { PageSize } from '@peasant-labs/schema';
import { fetchDiscovery, requireDiscoveryItem } from '@/lib/api/discovery';
import { INITIAL_LIST_GENERATION, nextListGeneration } from '@/lib/sessions/listGeneration';
import type { ShareFooterActions } from '@/components/share/footer-actions';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

// Prior-version Contribute wizard: a deprecation candidate. A single transcript
// is published from its own page, through the publish popup; this wizard stays
// reachable for publishing several sessions at once and for the evidence exits
// (?sessions=) the changes and code-map pages link here.

/**
 * The session fields the chooser reads from the sessions route. Their types
 * are the contract's; only `shareStatus` is this route's own addition.
 */
type BackendSessionSummary = Pick<
  SessionSummary,
  | 'id' | 'harness' | 'startTime' | 'durationMins' | 'totalTokens'
  | 'turnCount' | 'conversationTurnCount' | 'toolCallCount' | 'inputSubmissionCount'
  | 'project' | 'projectHash' | 'preview' | 'outcome'
  | 'sessionOrigin' | 'parentSessionId' | 'parentUnresolved'
> & {
  shareStatus?: ShareSession['shareStatus'];
};

/**
 * Map the sync route's status menu onto the chooser's contribution status.
 * Only new/updated are contributable; every other value, including an
 * unrecognized one, is held so the chooser never offers a row it cannot
 * honestly call contributable.
 */
function shareStatusFromSync(status: string | undefined): ShareSession['shareStatus'] {
  switch (status) {
    case 'new': return 'new';
    case 'updated': return 'updated';
    case 'synced': return 'shared';
    case 'held': return 'held';
    default: return 'held';
  }
}

function mapHelperGroups(groups: HelperGroupSummary[] | null | undefined): ShareHelperGroup[] | undefined {
  if (!groups || groups.length === 0) return undefined;
  return groups.map((group) => ({
    groupId: group.groupId,
    helperThreadCount: group.helperThreadCount,
    memberScope: group.memberScope,
  }));
}

/**
 * A program started the session, and it has a parent. A scripted run and a
 * review thread that names no parent have none: the lists count both as sessions.
 */
function isSubagent({ sessionOrigin, parentSessionId, parentUnresolved }: BackendSessionSummary): boolean {
  return sessionOrigin === SchemaSessionOrigin.Agent && (parentSessionId != null || parentUnresolved === true);
}

function mapBackendToShareSession(backend: BackendSessionSummary): ShareSession {
  const projectHash = backend.projectHash?.trim();
  if (!projectHash) {
    throw new Error(`Share chooser cannot safely group session ${JSON.stringify(backend.id)} because the sessions response omitted projectHash. Refresh the page; if this repeats, update or restart Peasant.`);
  }
  return {
    id: backend.id,
    provider: backend.harness as ShareSession['provider'],
    projectName: backend.project ?? 'Unknown Project',
    projectHash,
    hostSlug: '',
    startTime: backend.startTime,
    durationMins: Math.round(backend.durationMins),
    totalTokens: backend.totalTokens,
    conversationTurns: displayedTurnCount(backend),
    model: '',
    shareStatus: backend.shareStatus ?? 'new',
    preview: backend.preview ?? '',
    outcome: backend.outcome,
    subagent: isSubagent(backend),
  };
}

/** Map one grouped sync transcript row onto the chooser's session shape. */
function mapGroupedToShareSession(row: LocalSessionRow): ShareSession {
  const backend = row.session;
  const projectHash = (row.sync?.projectHash ?? backend.projectHash)?.trim();
  if (!projectHash) {
    throw new Error(`Share chooser cannot safely group sync session ${JSON.stringify(backend.id)} because the grouped sync response omitted projectHash. Refresh the page; if this repeats, update or restart Peasant.`);
  }
  return {
    id: backend.id,
    provider: backend.harness as ShareSession['provider'],
    projectName: row.sync?.projectName ?? backend.project ?? 'Unknown Project',
    projectHash,
    hostSlug: row.sync?.hostSlug ?? '',
    startTime: backend.startTime,
    durationMins: Math.round(backend.durationMins),
    totalTokens: backend.totalTokens,
    conversationTurns: displayedTurnCount(backend),
    model: row.sync?.model ?? '',
    shareStatus: shareStatusFromSync(row.sync?.syncStatus),
    preview: backend.preview ?? '',
    title: row.title,
    outcome: backend.outcome,
    subagent: isSubagent(backend),
  };
}

function countByStatus(sessions: ShareSession[]): Record<ShareSession['shareStatus'], number> {
  const counts: Record<ShareSession['shareStatus'], number> = { new: 0, updated: 0, shared: 0, held: 0, error: 0, pushing: 0 };
  for (const s of sessions) counts[s.shareStatus]++;
  return counts;
}

async function fetchSessionSummaries(requestUrl: string, failure: string): Promise<BackendSessionSummary[]> {
  const response = await fetch(requestUrl);
  if (!response.ok) {
    let detail = `the server returned HTTP ${response.status} without an actionable response body`;
    try {
      const payload = await response.json() as { error?: string };
      if (payload.error) detail = payload.error;
    } catch {
      const body = await response.text().catch(() => '');
      if (body.trim()) detail = body.trim();
    }
    throw new Error(`${failure}: ${detail}`);
  }
  const payload = await response.json();
  return payload.sessions ?? [];
}

/**
 * How many times the chooser restarts its page loop when the library changes
 * between two page reads. A change while ingest is writing is expected; one
 * that outlasts this many restarts is reported instead of read forever.
 */
export const GROUPED_SYNC_RESTART_LIMIT = 3;

async function fetchGroupedSyncSessions(): Promise<LocalSessionListPayload> {
  // The grouped sync list answers one page at a time. The chooser must offer
  // every publishable session, so it follows the grouped pager to the last
  // page and unions the pages rather than silently dropping later units. It
  // reads the largest page the contract offers, so a library takes the fewest
  // round trips.
  //
  // Every page carries a store revision that bounds the state its rows show;
  // the server decides it (internal/api groupedListCandidates). Two pages with
  // one revision show the same library only when each page is asked for after
  // the previous one answered, so the pages are read one after another. A page
  // whose revision differs from page 1's was cut from a different library: its
  // rows can have shifted, so the union could skip a session or offer one
  // twice. The chooser then reads again from page 1, up to the restart limit.
  for (let restarts = 0; restarts <= GROUPED_SYNC_RESTART_LIMIT; restarts++) {
    const read = await readGroupedSyncPages();
    if (read) return read;
  }
  throw new Error(`Session discovery stopped while loading the Share chooser because the session library changed while its pages were read, ${GROUPED_SYNC_RESTART_LIMIT + 1} times in a row. No chooser was rendered, because pages read across a change can skip or repeat a session. Wait for Peasant to finish ingesting, then retry.`);
}

/**
 * Read every grouped sync page once. Returns the union, or null when a page
 * was cut from a different store revision than page 1, so the caller restarts.
 */
async function readGroupedSyncPages(): Promise<LocalSessionListPayload | null> {
  const first = await fetchGroupedSyncPage(1);
  const items = [...first.items];
  const seenPages = new Set<number>([first.page]);
  let page = first.page;
  let next = first.nextItems;
  while (next.length > 0) {
    const requested = page + 1;
    const following = await fetchGroupedSyncPage(requested);
    if (following.revision !== first.revision) return null;
    if (following.items.length === 0) break;
    if (seenPages.has(following.page)) {
      throw new Error('Session discovery stopped while loading the Share chooser because the grouped sync pager repeated a page. No chooser was rendered, because a looping page cannot prove every publishable session was offered. Confirm the server pager and retry.');
    }
    items.push(...following.items);
    seenPages.add(following.page);
    page = following.page;
    next = following.nextItems;
    if (seenPages.size > 1000) {
      throw new Error('Session discovery stopped while loading the Share chooser because the grouped sync pager did not converge after 1000 pages. No chooser was rendered, because a partial list would hide publishable sessions. Confirm the server pager and retry.');
    }
  }
  return { ...first, items, nextItems: [], page: 1, perPage: first.perPage, total: first.total };
}

async function fetchGroupedSyncPage(page: number): Promise<LocalSessionListPayload> {
  const path = `/api/v1/sync/sessions?view=grouped&page=${page}&perPage=${PageSize.P100}`;
  const response = await fetch(`${getApiBaseUrl()}${path}`);
  if (!response.ok) {
    let detail = `the server returned HTTP ${response.status} without an actionable response body`;
    try {
      const payload = await response.json() as { error?: string };
      if (payload.error) detail = payload.error;
    } catch {
      const body = await response.text().catch(() => '');
      if (body.trim()) detail = body.trim();
    }
    throw new Error(`Session discovery failed while loading the Share chooser: ${detail}`);
  }
  return decodeGroupedSyncList(await response.json(), path);
}

/**
 * Load the chooser's sessions from the grouped sync route.
 *
 * The sync route is the pushable-session set with its contribution status, and
 * its opt-in grouped view carries each owner's collapsed helper groups plus the
 * opaque member scope that expansion replays. The project/location/branch
 * hierarchy metadata still comes from GET /api/v1/web/discovery, which lists
 * every stored session.
 *
 * When the URL carried linked identifiers, they are resolved separately through
 * GET /api/v1/session-summaries?ids=, which applies no discovery scope, and the
 * two results are unioned by id. A linked session can be absent from the grouped
 * sync list for a non-selection reason (for example, it is not pushable in this
 * build), so the link still resolves it explicitly.
 */
async function fetchRealSessions(linkedIds: readonly string[]): Promise<ShareDiscoveryResult<ShareHierarchySession>> {
  // Read the grouped list first: its network fault must surface as the
  // discovery error, not be masked by a dependent hierarchy read.
  const grouped = await fetchGroupedSyncSessions();
  const [linked, metadata] = await Promise.all([
    linkedIds.length > 0
      ? fetchSessionSummaries(
          `${getApiBaseUrl()}/api/v1/session-summaries?ids=${encodeURIComponent(linkedIds.join(','))}`,
          'Linked session resolution failed while loading the Share chooser',
        )
      : Promise.resolve([] as BackendSessionSummary[]),
    fetchDiscovery(),
  ]);
  const byId = new Map<string, ShareHierarchySession>();
  const helperContexts: ShareHelperContext[] = [];
  const groupedItems: LocalSessionListItem[] = grouped.items;
  for (const item of groupedItems) {
    if (item.kind === SchemaSessionListItemKind.ContextContainer) {
      if (!item.context) continue;
      helperContexts.push({
        groupId: item.context.groupId,
        ownerStatus: item.context.ownerStatus,
        helperGroups: mapHelperGroups(item.helperGroups) ?? [],
      });
      continue;
    }
    if (!item.transcript) continue;
    const session = mapGroupedToShareSession(item.transcript);
    if (byId.has(session.id)) continue;
    const meta = requireDiscoveryItem(metadata, session.id, 'mounted Share chooser');
    byId.set(session.id, {
      ...session,
      helperGroups: mapHelperGroups(item.helperGroups),
      locationLabel: meta.locationLabel,
      repositoryLocationId: meta.repositoryLocationId,
      branch: meta.branch,
    });
  }
  // The browsable list comes first, so its ordering survives and a linked
  // session already offered there is not duplicated.
  for (const summary of linked) {
    if (byId.has(summary.id)) continue;
    const session = mapBackendToShareSession(summary);
    const meta = requireDiscoveryItem(metadata, session.id, 'mounted Share chooser');
    byId.set(session.id, { ...session, locationLabel: meta.locationLabel, repositoryLocationId: meta.repositoryLocationId, branch: meta.branch });
  }
  const sessions = [...byId.values()];
  return {
    sessions,
    counts: countByStatus(sessions),
    helperContexts,
  };
}

/**
 * Fetch one authorized helper member page for an exact scope. A refused scope
 * (409 group_scope_expired) is surfaced as a typed error so the tree can hide
 * its members and offer ONLY an originating-list refresh, never a broader load.
 * Any other 409 is a plain failure: it never masquerades as a refresheable
 * scope. Paging and totals come from the decoded contract, never a fabricated
 * fallback.
 */
async function loadHelperMembers(group: ShareHelperGroup, page: number, perPage: number): Promise<HelperMembersPage> {
  const path = `/api/v1/session-groups/${encodeURIComponent(group.groupId)}/members`;
  const url = `${getApiBaseUrl()}${path}?scope=${encodeURIComponent(group.memberScope)}&page=${page}&perPage=${perPage}`;
  const response = await fetch(url);
  if (response.status === 409) {
    let code: string | undefined;
    try {
      const payload = await response.json() as { code?: unknown };
      if (typeof payload.code === 'string') code = payload.code;
    } catch {
      // A 409 without a decodable body is still a refusal, never a refreshable
      // scope; the fall-through below reports it as an actionable failure.
    }
    if (code === 'group_scope_expired') {
      throw new HelperScopeExpiredError();
    }
    throw new Error(`Helper members for group ${group.groupId} could not be listed because the server refused the saved helper scope with HTTP 409 (${code ?? 'no error code'}). No members were returned and nothing broader was requested. Refresh the share chooser and retry.`);
  }
  if (!response.ok) {
    let detail = `the server returned HTTP ${response.status} without an actionable response body`;
    try {
      const payload = await response.json() as { error?: string };
      if (payload.error) detail = payload.error;
    } catch {
      // Keep the status-only detail; the member request is still refused.
    }
    throw new Error(`Helper members for group ${group.groupId} could not be listed because ${detail}. No members were returned. Refresh the share chooser and retry.`);
  }
  const payload = decodeHelperMembers(await response.json(), path);
  const members = payload.members.map((item) => {
    const row = item.transcript;
    const session = mapGroupedToShareSession(row);
    return {
      id: session.id,
      title: sessionTitle(session),
      provider: session.provider,
      inputSubmissionCount: row.session.inputSubmissionCount,
      turnCount: session.conversationTurns,
      selectable: isSelectableStatus(session.shareStatus),
      session,
      // A member may itself anchor saved helper groups. They are carried through
      // verbatim so the tree can mount each nested scope independently; the
      // scope is an opaque replay token, never an access grant.
      helperGroups: mapHelperGroups(item.helperGroups),
    };
  });
  return { members, total: payload.total, page: payload.page, perPage: payload.perPage };
}


// Local step-id union — the three visible wizard steps.
type WizardStep = 'select' | 'redact' | 'submit';

// Step descriptors for the fairtrade StepIndicator rail.
// Title-case labels render lowercase in the browser via CSS (swz-label text-transform).
/** The rail's step names, for the tests that press them. */
export const WizardRailLabels = Object.freeze({ Redact: /redact/i, Publish: /publish/i } as const);

const WIZARD_STEPS: FtWizardStep[] = [
  { id: 'select', label: 'choose' },
  { id: 'redact', label: 'redact' },
  { id: 'submit', label: 'publish' },
];

// Deep-link contract. Three visible steps; legacy step names keep working by
// mapping onto the current ones.
const STEP_ALIASES: Record<string, WizardStep> = {
  select: 'select',
  // The labels step is gone: the push never sent the labels it asked for. Its
  // old names open the chooser, the step it followed.
  annotations: 'select',
  labels: 'select',
  redact: 'redact',
  // "push"/"contribute" both meant the final step — now Submit.
  push: 'submit',
  contribute: 'submit',
  submit: 'submit',
};

function resolveDeepLinkStep(raw: string | null): WizardStep | null {
  if (raw === null) return null;
  return STEP_ALIASES[raw] ?? null;
}

// Linear advance order for the visible step machine.
const STEP_ORDER: WizardStep[] = ['select', 'redact', 'submit'];

/** While the sessions load no step is done and none can be opened. */
const NO_STEPS: ReadonlySet<string> = new Set();
const noJump = () => {};
const PLACEHOLDER_ROWS = [1, 2, 3, 4, 5] as const;

export function ShareWizardClient() {
  const { config, loading, error: configError } = useMockConfig();
  const searchParams = useSearchParams();

  // Deep-link contract: /share?sessionId={id}&step={select|redact|push|contribute}
  // Legacy step names (annotations, labels, push) still resolve. Both params
  // are optional and silently ignored when invalid. A sessionId with no step
  // never reaches this wizard: the share page opens that transcript's publish
  // popup instead (see SharePageClient).
  const deepLinkSessionId = searchParams?.get('sessionId') ?? null;
  const deepLinkStep = resolveDeepLinkStep(searchParams?.get('step') ?? null);

  // Evidence-set entry: /share?sessions=<id,id,…> arrives from
  // the publish action in Review or on a Map node. The Choose
  // list is FILTERED to those sessions, with a one-click "select both"
  // affordance — filtered, NOT preselected, so the opt-in posture
  // holds. Cold entry (no param) is unchanged: everything listed, nothing
  // selected.
  const evidenceParam = searchParams?.get('sessions') ?? null;
  const linkedIds = useMemo<string[]>(() => {
    if (!evidenceParam) return [];
    return evidenceParam
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
  }, [evidenceParam]);
  const evidenceIds = useMemo<Set<string> | null>(
    () => (linkedIds.length > 0 ? new Set(linkedIds) : null),
    [linkedIds],
  );

  // Wizard navigation — visible steps: Choose → Redact → Submit.
  const [step, setStep] = useState<WizardStep>('select');
  const [footerActions, setFooterActions] = useState<ShareFooterActions | null>(null);

  // Track explicitly completed steps for the rail's olive+check markers.
  // A step enters this set when its registered footer action advances (goNext).
  // Deep-linking into a mid-flow step does not retroactively mark earlier
  // steps complete — the user hasn't reviewed them.
  const [completed, setCompleted] = useState<Set<WizardStep>>(new Set());

  // Redaction is safe-by-default (everything flagged is redacted unless the
  // user opts an item out), so there is no explicit approval gate anymore.
  // Submit is reachable as soon as a non-empty selection exists.

  // Config-aware data fetching
  const [discovery, setDiscovery] = useState<ShareDiscoveryResult<ShareHierarchySession> | null>(null);
  // Every committed list read advances the generation, so each helper group's
  // loaded members belong to the read that rendered the group.
  const [listGeneration, setListGeneration] = useState(INITIAL_LIST_GENERATION);
  const [fetchError, setFetchError] = useState<string | null>(null);
  const [retryCount, setRetryCount] = useState(0);

  // Whether session data (and, by extension, the redaction scan) should come
  // from mock. Mirrors the same toggle used for session discovery.
  const useMock = useMemo(
    () => !!config && config.enabled && !!config.web?.includes('sessions'),
    [config],
  );

  useEffect(() => {
    if (loading) return;

    if (configError) {
      setDiscovery(null);
      setSelectedIds(new Set());
      setFetchError(configError);
      return;
    }

    if (config) {
      if (useMock) {
        setFetchError(null);
        const result = fetchMockSessions();
        setDiscovery({ ...result, sessions: result.sessions.map((session) => ({ ...session, locationLabel: 'mock repository', repositoryLocationId: `mock:${session.projectHash || session.projectName}`, branch: 'main' })) });
        setListGeneration(nextListGeneration);
      } else {
        fetchRealSessions(linkedIds)
          .then((result) => {
            setFetchError(null);
            setDiscovery(result);
            setListGeneration(nextListGeneration);
          })
          .catch((err) => {
            setDiscovery(null);
            setSelectedIds(new Set());
            setFetchError(err instanceof Error ? err.message : 'Failed to fetch sessions');
          });
      }
    }
  }, [config, loading, configError, retryCount, useMock, linkedIds]);

  // Selection is session-ids (Redaction/Push keep their props). The
  // Choose starts empty so the user opts in. A ?sessionId= deep-link
  // is the only thing that preselects, and only that one session.
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());

  // Helper members are fetched lazily by the tree. The chooser keeps the ones
  // it has seen so the downstream steps can resolve a selected member by its
  // explicit transcript id instead of dropping it.
  const [memberSessions, setMemberSessions] = useState<Map<string, ShareSession>>(() => new Map());

  const allSessions = useMemo<ShareSession[]>(() => {
    if (!discovery) return [];
    if (memberSessions.size === 0) return discovery.sessions;
    const merged: ShareSession[] = [...discovery.sessions];
    const seen = new Set(merged.map((session) => session.id));
    for (const session of memberSessions.values()) {
      if (seen.has(session.id)) continue;
      seen.add(session.id);
      merged.push(session);
    }
    return merged;
  }, [discovery, memberSessions]);

  const selectableIds = useMemo(
    () => new Set(allSessions.filter(isSelectable).map((session) => session.id)),
    [allSessions],
  );

  // The deep-link preselect is applied ONCE per linked identifier. It must not
  // be re-applied when the chooser later accumulates lazily loaded helper
  // members, or opening any helper page would silently reset the selection to
  // the linked session.
  const appliedDeepLinkRef = useRef<string | null>(null);
  useEffect(() => {
    if (!discovery || !deepLinkSessionId) return;
    if (appliedDeepLinkRef.current === deepLinkSessionId) return;
    const linked = discovery.sessions.find((s) => s.id === deepLinkSessionId);
    if (!linked || !isSelectable(linked)) return;
    appliedDeepLinkRef.current = deepLinkSessionId;
    // The deep-link is a drill-in: select exactly that one session, not its
    // whole project.
    setSelectedIds(new Set([linked.id]));
  }, [discovery, deepLinkSessionId]);

  // Reconciliation runs ONLY when a new originating-list revision arrives
  // (initial load or an explicit refresh). Accumulating member pages is not a
  // list revision, so it never prunes; a refreshed list prunes ids it can no
  // longer confirm rather than pushing them blindly.
  const reconciledListRef = useRef<ShareDiscoveryResult<ShareHierarchySession> | null>(null);
  useEffect(() => {
    if (!discovery) return;
    if (reconciledListRef.current === discovery) return;
    reconciledListRef.current = discovery;
    setSelectedIds((previous) => {
      if (previous.size === 0) return previous;
      const confirmed = new Set(discovery.sessions.map((s) => s.id));
      const next = new Set([...previous].filter((id) => confirmed.has(id)));
      return next.size === previous.size ? previous : next;
    });
  }, [discovery]);

  useEffect(() => {
    if (deepLinkStep) setStep(deepLinkStep);
  }, [deepLinkStep]);

  // Explicit per-helper selection: a member toggle adds or removes exactly that
  // transcript id. It never widens to the owner, a sibling, or another group,
  // and the chooser has no group or owner aggregate control.
  const toggleMember = useCallback((id: string, checked: boolean) => {
    setSelectedIds((previous) => {
      const next = new Set(previous);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);

  // A refused member scope refreshes the ORIGINATING grouped list. The refresh
  // re-runs the loader and deliberately invalidates every member page fetched
  // before it: the fresh list advances the list generation, so every helper
  // group starts empty and fetches its members again even when the server
  // hands back the same scope. The reconciliation effect above then prunes the
  // selection to ids the fresh list confirms, so a stale or ineligible id is
  // never pushed.
  const refreshSessions = useCallback(() => {
    setMemberSessions(new Map());
    setRetryCount((count) => count + 1);
  }, []);

  // Fetch one member page and remember the member sessions it returned, so the
  // downstream steps can resolve a selected member by its transcript id.
  const loadMembersForWizard = useCallback(async (group: ShareHelperGroup, page: number, perPage: number): Promise<HelperMembersPage> => {
    const result = await loadHelperMembers(group, page, perPage);
    setMemberSessions((previous) => {
      const next = new Map(previous);
      for (const member of result.members) next.set(member.id, member.session);
      return next;
    });
    return result;
  }, []);

  // Redaction level. It starts - and stays - at the single level this version
  // offers.
  //
  // It used to start at 'maximum', described here as stripping every detected
  // pattern. Two things were wrong with that. The claim was a completeness claim
  // pattern matching cannot deliver, and the level itself is one the local API now
  // refuses outright, so the wizard opened at a setting whose very first scan
  // request answered 400. Both endpoints reject it, so this was not a preference
  // to dial down but a dead end to walk into.
  const [redactionLevel, setRedactionLevel] =
    useState<SelectableRedactionLevel>(DEFAULT_REDACTION_LEVEL);

  // The (level, session) scan cache is app-level, shared with the publish
  // popup, so a scan outlives this wizard as well as its steps. Entries include
  // failures so revisiting Redact cannot turn an honest warning into all-clear.
  const { redactionCache, updateRedactionCache } = usePublishState();

  // Advance to the next step and mark the current step as complete in the
  // rail (olive + check). Each step's registered footer action calls this.
  const goNext = useCallback(() => {
    setCompleted((prev) => {
      const next = new Set(prev);
      next.add(step);
      return next;
    });
    setStep((prev) => {
      const i = STEP_ORDER.indexOf(prev);
      return i >= 0 && i < STEP_ORDER.length - 1 ? STEP_ORDER[i + 1] : prev;
    });
  }, [step]);

  // Navigate back one step. Completed markers are preserved so the rail still
  // shows the checkmark for the step we've returned from.
  const goBack = useCallback(() => {
    setStep((prev) => {
      const i = STEP_ORDER.indexOf(prev);
      return i > 0 ? STEP_ORDER[i - 1] : prev;
    });
  }, []);

  // Which steps the StepIndicator allows jumping to. Choose is always
  // reachable, Redact needs a selection, and Submit needs a passed scan of
  // every selected session.
  const scansPassed = useMemo(() => everyScanPassed(redactionCache, redactionLevel, [...selectedIds].map((id) => ({ id }))), [redactionCache, redactionLevel, selectedIds]);
  const reachable = useMemo<Set<WizardStep>>(() => {
    const r = new Set<WizardStep>(['select']);
    if (selectedIds.size > 0) {
      r.add('redact');
      if (scansPassed) r.add('submit');
    }
    return r;
  }, [scansPassed, selectedIds]);

  // Submit without a selection (e.g. a stale deep-link) goes back to Choose,
  // and without a passed scan to Redact.
  useEffect(() => {
    if (step !== 'submit') return;
    if (selectedIds.size === 0) setStep('select');
    else if (!scansPassed) setStep('redact');
  }, [scansPassed, step, selectedIds]);

  const stepIndex = STEP_ORDER.indexOf(step);

  // Show loading while config is being fetched
  if (loading || (!discovery && !fetchError)) {
    return (
      <div className="asb-page share-page wizard-page">
        <Breadcrumbs items={[{ label: 'home', href: '/' }, { label: 'publish' }]} />
        <h1 className="iu-page-title page-title">publish</h1>
        <section className="swz share-wizard wizard-host" aria-label="publish online" aria-busy="true">
          <div className="swz-head">
            <StepIndicator steps={WIZARD_STEPS} current={step} completed={NO_STEPS} reachable={NO_STEPS} onJump={noJump} aria-label="publish progress" />
          </div>
          <div className="swz-body">
            <p className="sr-only" role="status">loading sessions…</p>
            <div className="share-loading" aria-hidden="true">
              {PLACEHOLDER_ROWS.map((row) => (
                <Skeleton key={row} avatar lines={0} />
              ))}
            </div>
          </div>
        </section>
      </div>
    );
  }

  // Show error UI when fetch failed (no mock fallback)
  if (fetchError) {
    return (
      <div className="asb-page share-page wizard-page">
        <Breadcrumbs items={[{ label: 'home', href: '/' }, { label: 'publish' }]} />
        <h1 className="iu-page-title page-title">publish</h1>
        <div className="share-load-failed" role="alert">
          <h2 className="share-load-failed-title"><CircleAlert aria-hidden="true" />couldn’t list your sessions</h2>
          <p>nothing was sent, and your sessions are safe. try again, and if it repeats, the details below say what stopped it.</p>
          <div className="share-ways">
            <Button
              icon={RotateCcw}
              onClick={() => {
                setFetchError(null);
                setRetryCount((c) => c + 1);
              }}
            >
              try again
            </Button>
            <ReportProblem />
          </div>
          <details className="share-load-failed-details">
            <summary>technical details</summary>
            <p {...feedbackMaskProps(MaskCategory.SensitiveInputs)}>{fetchError}</p>
          </details>
        </div>
      </div>
    );
  }

  // discovery is guaranteed non-null past the guards above.
  const disc = discovery!;

  // The Choose list, filtered to the evidence set when one rode in on the
  // URL. Redact/Submit keep the full list — the selection (which only
  // ever contains visible Choose rows) is what scopes them.
  // The unioned list already carries the linked sessions the grouped list did
  // not offer, so filtering it resolves an evidence link instead of falling
  // through to the none-were-found state.
  const evidenceSessions = evidenceIds
    ? disc.sessions.filter((s) => evidenceIds.has(s.id))
    : null;
  const chooseSessions = evidenceSessions ?? disc.sessions;

  return (
    <div className="asb-page share-page wizard-page animate-fade-up">
      <Breadcrumbs items={[{ label: 'home', href: '/' }, { label: 'publish' }]} />
      <h1 className="iu-page-title page-title">publish</h1>

      {/* Wizard shell: steps register their actions; the shell renders those tools
          with back and progress in the persistent footer. */}
        <section className="swz share-wizard wizard-host" aria-label="publish online" data-tour="share-nav">

        {/* Step rail — completed = olive+check, current = amber, locked = dim/disabled. */}
        <div className="swz-head">
          <StepIndicator
            steps={WIZARD_STEPS}
            current={step}
            completed={completed}
            reachable={reachable}
            onJump={(id) => setStep(id as WizardStep)}
            aria-label="publish progress"
          />
        </div>

        {/* Per-step body. The rail above names the step; the content components
            own their own internal layout. */}
        <div className="swz-body">
          {/* Evidence-set strip — only when ?sessions= filtered the Choose list.
              One click selects the whole set; nothing is preselected. */}
          {step === 'select' && evidenceSessions && (
            <div className="share-evidence">
              <GitBranch className="share-evidence-icon" aria-hidden="true" />
              <p className="share-evidence-text">
                {evidenceSessions.length > 0
                  ? <>only the <strong className="tabular-nums">{evidenceSessions.length} {evidenceSessions.length === 1 ? 'session' : 'sessions'}</strong> behind this change</>
                  : <>none of the linked sessions are indexed on this computer.</>}
              </p>
              <Link href="/share" className="share-evidence-all focus-mono">show all sessions</Link>
              {evidenceSessions.length > 0 && (
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => setSelectedIds(new Set(evidenceSessions.map((s) => s.id).filter((id) => selectableIds.has(id))))}
                >
                  {evidenceSessions.length === 1 ? 'select it' : evidenceSessions.length === 2 ? 'select both' : `select all ${evidenceSessions.length}`}
                </Button>
              )}
            </div>
          )}

          {/* Step 1 — Choose (projects). Starts empty + select-all. */}
          {/* Nothing indexed yet: what can be indexed, and the page that does it. */}
          {step === 'select' && !evidenceSessions && disc.sessions.length === 0 && !disc.helperContexts?.length && (
            <div className="share-empty">
              <h2>nothing to publish yet</h2>
              <p>index sessions from any of these harnesses, then come back to publish them.</p>
              <HarnessList />
              <div className="share-ways">
                <Link href={SELECTION_ROUTE} className="btn btn-primary">index your sessions</Link>
                <DocsLink topic="record">how indexing works</DocsLink>
              </div>
            </div>
          )}
          {step === 'select' && (evidenceSessions || disc.sessions.length > 0 || !!disc.helperContexts?.length) && (
            <SessionPicker
              sessions={chooseSessions}
              selectedIds={selectedIds}
              onSelectionChange={setSelectedIds}
              onNext={goNext}
              onFooterActionsChange={setFooterActions}
              helperContexts={disc.helperContexts}
              memberSessions={memberSessions}
              onMemberToggle={toggleMember}
              loadMembers={loadMembersForWizard}
              onScopeExpired={refreshSessions}
              listGeneration={listGeneration}
            />
          )}

          {/* Step 2 — Redact. Safe-by-default: everything flagged is redacted
              unless the user opts an item out. */}
          {step === 'redact' && (
            <RedactionStep
              sessions={allSessions}
              selectedIds={selectedIds}
              redactionLevel={redactionLevel}
              onLevelChange={setRedactionLevel}
              onNext={goNext}
              onFooterActionsChange={setFooterActions}
              cache={redactionCache}
              onCacheChange={updateRedactionCache}
              useMock={useMock}
            />
          )}

          {/* Step 3 — Submit. Mounted only when every selected session has a
              passed scan. */}
          {step === 'submit' && selectedIds.size > 0 && scansPassed && (
            <PushStep
              sessions={allSessions}
              selectedIds={selectedIds}
              redactionLevel={redactionLevel}
              cache={redactionCache}
              useMock={useMock}
              onFooterActionsChange={setFooterActions}
            />
          )}
        </div>

        {/* Persistent normal-flow tools: back, progress, and step-owned actions. */}
        <div className="swz-foot">
          <Button
            variant="ghost"
            onClick={goBack}
            disabled={stepIndex === 0}
          >
            back
          </Button>
          <span className="swz-count" aria-hidden="true">
            step <span className="tnum">{stepIndex + 1}</span>{' '}
            /{' '}
            <span className="tnum">{STEP_ORDER.length}</span>
          </span>
          <div className="share-footer-actions flex items-center justify-end gap-2">
            {footerActions?.secondary && (
              <Button
                variant="secondary"
                onClick={footerActions.secondary.onClick}
                disabled={footerActions.secondary.disabled}
                title={footerActions.secondary.title}
              >
                {footerActions.secondary.label}
              </Button>
            )}
            {footerActions?.primary && (
              <Button
                variant="primary"
                onClick={footerActions.primary.onClick}
                disabled={footerActions.primary.disabled}
                title={footerActions.primary.title}
              >
                {footerActions.primary.label}
              </Button>
            )}
          </div>
        </div>

      </section>
    </div>
  );
}
