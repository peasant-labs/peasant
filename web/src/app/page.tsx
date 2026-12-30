"use client";

import { LocalSyncPublicationFilter as SchemaLocalSyncPublicationFilter } from '@peasant-labs/schema';
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { Layers, SlidersHorizontal } from 'lucide-react';
import { Button, FeedbackPanel, ViewMenu, ViewMenuMany, ViewMenuOne } from '@/lib/ft-ui';
import { SkeletonList } from '@/lib/skeleton';
import { RootSessionList } from '@/components/home/RootSessionList';
import { NotFoundState } from '@/components/NotFoundState';
import { SearchField } from '@/components/SearchField';
import { ChoiceMenu, type ChoiceGroup, type ChoiceItem } from '@/components/ChoiceMenu';
import { GroupedLocalVariant } from '@/lib/api/grouped';
import { GroupedSessionsLabels, GroupedSessionsSection, SessionTotalsLine, type SessionTotals } from '@/components/sessions/GroupedSessionsSection';
import { useListColumns } from '@/components/sessions/useListColumns';
import { listColumnsOf } from '@/lib/sessions/listColumns';
import { useHomeSessions } from '@/hooks/useHomeSessions';
import { usePublishState } from '@/contexts/PublishContext';
import type { LocalSyncProjectOption } from '@/lib/api/home';
import { discoveryErrorMessage } from '@/lib/selectionGuidance';
import { SHARE_CHOOSE_LABEL, SHARE_CHOOSE_ROUTE } from '@/lib/share/entry';
import { recordedProject } from '@/lib/quality/projectNames';
import { useProjectNames } from '@/hooks/useProjectNames';
import { newProjectHash, type ProjectHash } from '@peasant-labs/schema';
import { clearHomeCollapsedGroups, readHomeDeviceView, writeHomeDeviceView, type HomeDeviceView } from '@/lib/home/deviceView';
import {
  ALL_HOME_COLUMNS,
  DEFAULT_HOME_COLUMNS,
  HomeColumn,
  HomeGroupBy,
  parseHomeColumn,
  type HomeSavedView,
} from '@/components/home/homeColumns';
import {
  ALL_HOME_SHOWS,
  BrowseView,
  decodeHomeViewState,
  encodeHomeViewState,
  homeShowOf,
  homeShowView,
  isPublishFilter,
  PUBLISH_FILTERS,
  PUBLISH_FILTER_LABELS,
  type HomeViewState,
} from '@/lib/home/viewState';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import './home.css';
import { FaultText, ServerText } from '@/components/ServerText';

const LegacyHomeBrowse = lazy(() => import('@/components/home/LegacyHomeBrowse'));

const ALL_PROJECTS = '';

/** What the search box of a retained view looks through. The sessions with helper threads have none. */
const LIST_SEARCH: ReadonlyMap<BrowseView, string> = new Map<BrowseView, string>([
  [BrowseView.Projects, 'search projects'],
  [BrowseView.Flat, 'search sessions'],
]);

/**
 * The local server answers an address it has no page for with this page (its
 * nearest index.html), so Home checks the address it was opened at: anything
 * but the root shows the not-found state rather than a session list that
 * hides the mistake. Read after mount, so the exported HTML and hydration
 * agree; nothing renders, and nothing is read, until the address is known.
 */
// A project choice reads as the table does: its short name, with the remote or
// the folder it stands for as a quieter line under it when the two differ.
function projectChoice(value: string, projectName: string, name: string): ChoiceItem {
  const maskedName = <span {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{name}</span>;
  return {
    value,
    name,
    keepCase: true,
    label: name === projectName ? maskedName : (
      <span className="choice-menu-project">
        {maskedName}
        <span className="choice-menu-path" title={projectName} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>{projectName}</span>
      </span>
    ),
  };
}

/**
 * The columns the view menu offers. The title always shows, so it is no choice,
 * and the project is one only when nothing groups the rows by it.
 */
function columnChoices(groupBy: HomeGroupBy) {
  return ALL_HOME_COLUMNS
    .filter((column) => column !== HomeColumn.Session && !(column === HomeColumn.Project && groupBy === HomeGroupBy.Project))
    .map(({ wire, label }) => ({ value: wire, label }));
}

function readInitialView(): HomeViewState {
  return decodeHomeViewState(typeof window === 'undefined' ? '' : window.location.search);
}

function sameView(a: HomeViewState, b: HomeViewState): boolean {
  return a.browse === b.browse
    && a.publication === b.publication
    && a.project === b.project
    && a.query === b.query
    && a.pageSize === b.pageSize
    && a.page === b.page
    && a.groupBy === b.groupBy;
}

export default function HomePage() {
  const [address, setAddress] = useState<'unread' | 'home' | 'unknown'>('unread');
  useEffect(() => {
    const path = window.location.pathname.replace(/\/index\.html$/, '/').replace(/\/+$/, '');
    setAddress(path === '' ? 'home' : 'unknown');
  }, []);
  if (address === 'unread') return null;
  return address === 'unknown' ? <NotFoundState /> : <HomeView />;
}

function HomeView() {
  const [view, setView] = useState<HomeViewState>(readInitialView);
  // The device half is read once, outside the URL memo: a device change is not
  // a URL change, and a static export must not hydrate a different value.
  const [deviceView, setDeviceView] = useState<HomeDeviceView>(() => readHomeDeviceView());
  const viewRef = useRef(view);
  viewRef.current = view;
  const [queryInput, setQueryInput] = useState(view.query);
  const { settled } = usePublishState();
  // What the retained views add to the same toolbar: a search each, their columns, and the helper view's counts.
  const [listQuery, setListQuery] = useState({ browse: view.browse, text: '' });
  const listText = listQuery.browse === view.browse ? listQuery.text : '';
  const listColumns = useListColumns();
  const [totals, setTotals] = useState<SessionTotals | null>(null);

  // The URL owns the data view, the page, the size, and the grouping. A scope,
  // size, or grouping change starts at page one; a page change keeps the scope.
  const commit = useCallback((patch: Partial<HomeViewState>, mode: 'push' | 'replace' = 'push') => {
    const current = viewRef.current;
    let next: HomeViewState = { ...current, ...patch };
    const scopeChanged = (patch.browse !== undefined && patch.browse !== current.browse)
      || (patch.publication !== undefined && patch.publication !== current.publication)
      || (patch.project !== undefined && patch.project !== current.project)
      || (patch.query !== undefined && patch.query !== current.query)
      || (patch.pageSize !== undefined && patch.pageSize !== current.pageSize);
    const groupingChanged = patch.groupBy !== undefined && patch.groupBy !== current.groupBy;
    if ((scopeChanged || groupingChanged) && patch.page === undefined) next = { ...next, page: 1 };
    if (sameView(next, current)) return;
    if (groupingChanged) {
      // The grouping is URL-owned; the open groups are device-owned. A new
      // grouping names different groups, so its collapsed set returns to the
      // default (all open).
      clearHomeCollapsedGroups();
      setDeviceView(readHomeDeviceView());
    }
    viewRef.current = next;
    setView(next);
    if (typeof window === 'undefined') return;
    const search = encodeHomeViewState(next);
    const url = `${window.location.pathname}${search ? `?${search}` : ''}`;
    window.history[mode === 'push' ? 'pushState' : 'replaceState']({}, '', url);
  }, []);

  // Back and forward restore the prior view and page from the URL.
  useEffect(() => {
    const onPop = () => {
      const next = decodeHomeViewState(window.location.search);
      viewRef.current = next;
      setView(next);
      setQueryInput(next.query);
    };
    window.addEventListener('popstate', onPop);
    return () => window.removeEventListener('popstate', onPop);
  }, []);

  // The settled search query lives in the URL. Typing is local until it settles.
  useEffect(() => {
    const settledQuery = queryInput.trim();
    if (settledQuery === viewRef.current.query) return;
    const timer = setTimeout(() => { commit({ query: settledQuery }, 'replace'); }, settledQuery ? 250 : 0);
    return () => clearTimeout(timer);
  }, [queryInput, commit]);
  useEffect(() => { setQueryInput(view.query); }, [view.query]);

  const onServedPage = useCallback((page: number) => { commit({ page }, 'replace'); }, [commit]);
  const home = useHomeSessions({
    publication: view.publication,
    projectHash: view.project,
    browse: view.browse,
    query: view.query,
    page: view.page,
    pageSize: view.pageSize,
    onServedPage,
  }, settled);

  const projectOptions = home.projects ?? [];
  const currentProject = view.project === null
    ? null
    : projectOptions.find(option => option.projectHash === view.project)
      ?? ({ projectHash: view.project, projectName: view.project } satisfies LocalSyncProjectOption);
  useEffect(() => {
    const project = view.project;
    if (project === null || home.projects === null) return;
    if (!home.projects.some(option => option.projectHash === project)) commit({ project: null }, 'replace');
  }, [home.projects, view.project, commit]);

  // The table receives one saved view: the URL-owned grouping composed with the
  // device-owned columns and closed groups. The view menu changes the first two;
  // the table reports only a group the reader closed.
  const shownColumns = useMemo<readonly HomeColumn[]>(() => deviceView.visibleColumns === null
    ? DEFAULT_HOME_COLUMNS
    : deviceView.visibleColumns
      .map((wire) => parseHomeColumn(wire))
      .filter((column): column is HomeColumn => column !== null), [deviceView.visibleColumns]);
  const tableState = useMemo<HomeSavedView>(() => ({
    groupBy: view.groupBy,
    visibleColumns: shownColumns,
    collapsed: deviceView.collapsed ?? [],
  }), [view.groupBy, shownColumns, deviceView.collapsed]);
  const keepOnDevice = useCallback((patch: Partial<HomeDeviceView>) => {
    writeHomeDeviceView({ ...readHomeDeviceView(), ...patch });
    setDeviceView(readHomeDeviceView());
  }, []);

  const rows = useMemo(() => {
    const seen = new Set<string>();
    return (home.rootPage?.items ?? []).filter(row => {
      if (seen.has(row.sync.id)) return false;
      seen.add(row.sync.id);
      return true;
    });
  }, [home.rootPage]);
  const children = useMemo(() => new Map([...home.children].map(([id, group]) => [id, [...new Map(group.pages.flatMap(page => page.items).map(row => [row.sync.id, row])).values()]])), [home.children]);
  const allRows = [...rows, ...[...children.values()].flat()];
  const titles = new Map(allRows.map(row => [row.sync.id, row.title]));
  const previews = new Map(allRows.map(row => [row.sync.id, row.preview]));

  // Every project the page has met: the rows, the ones around them and the filter's choices.
  const projectName = useProjectNames([
    ...[...allRows, ...home.rootPage?.nextItems ?? [], ...home.previousPage?.items ?? []].map(({ sync }) => sync),
    ...projectOptions,
  ].map(({ projectHash, projectName: project }) => recordedProject({ projectHash, project })));

  // The filters: the server-owned publish-state filter and the project the
  // list is scoped to. Each set filter counts once on the trigger.
  const filterCount = (view.publication !== SchemaLocalSyncPublicationFilter.All ? 1 : 0) + (view.project ? 1 : 0);
  const projectChoices = currentProject && !projectOptions.some(option => option.projectHash === currentProject.projectHash)
    ? [currentProject, ...projectOptions]
    : projectOptions;
  const filterGroups: ChoiceGroup[] = [
    {
      id: 'status',
      caption: 'status',
      value: view.publication,
      items: PUBLISH_FILTERS.map(option => ({ value: option, label: PUBLISH_FILTER_LABELS[option] })),
      onChoose: next => { if (isPublishFilter(next)) commit({ publication: next }); },
    },
    {
      id: 'project',
      caption: 'project',
      value: view.project ?? ALL_PROJECTS,
      items: [
        { value: ALL_PROJECTS, label: 'all projects' },
        ...projectChoices.map(option => projectChoice(option.projectHash, option.projectName, projectName(option.projectName))),
      ],
      onChoose: hash => commit({ project: hash === ALL_PROJECTS ? null : newProjectHash(hash) }),
      note: home.projectsLoading ? 'loading project choices…' : home.projectError == null ? undefined : home.projectFault ? <FaultText fault={home.projectFault} /> : <ServerText>{discoveryErrorMessage(home.projectError)}</ServerText>,
      retry: home.projectError != null ? { label: 'retry project choices', onSelect: () => { void home.loadProjects(); } } : undefined,
    },
  ];

  // The table's controls sit on its header: search, then the filters and the
  // view menu. Search and filters act on the session table only.
  const show = homeShowOf(view);
  const viewMenu = <ViewMenu alignEnd iconOnPhone icon={Layers}>
    <ViewMenuOne
      label="show"
      value={show.wire}
      options={ALL_HOME_SHOWS.map(({ wire, label }) => ({ value: wire, label }))}
      onChange={(wire) => {
        const chosen = ALL_HOME_SHOWS.find((member) => member.wire === wire);
        if (chosen) commit(homeShowView(chosen));
      }}
    />
    {view.browse === BrowseView.Sessions && <ViewMenuMany
      label="columns"
      value={shownColumns.map(({ wire }) => wire)}
      options={columnChoices(view.groupBy)}
      onChange={(wires) => keepOnDevice({ visibleColumns: ALL_HOME_COLUMNS.map(({ wire }) => wire).filter((wire) => wires.includes(wire)) })}
    />}
    {view.browse === BrowseView.Grouped && listColumns.choices(true)}
    {view.browse === BrowseView.Flat && listColumns.choices(false)}
  </ViewMenu>;

  const sessionsView = view.browse === BrowseView.Sessions;
  const searching = sessionsView && view.query !== '';
  const listSearch = LIST_SEARCH.get(view.browse);
  return <div className="asb-page home-page" data-home-bounded="true">
    <header className="home-head" data-tour="home">
      <h1 className="iu-page-title page-title">sessions</h1>
      <Link className="btn btn-secondary btn-sm" href={SHARE_CHOOSE_ROUTE}>{SHARE_CHOOSE_LABEL}</Link>
    </header>
    {home.error != null && <div className="flex flex-col items-start gap-3">
      <FeedbackPanel variant="error">{home.fault ? <FaultText fault={home.fault} /> : <ServerText>{discoveryErrorMessage(home.error)}</ServerText>}</FeedbackPanel>
      <Button variant="secondary" size="sm" onClick={() => home.retry()}>retry the session list</Button>
    </div>}
    <div className="home-board">
      <div className="home-toolbar" data-home-toolbar="true">
        {sessionsView && <SearchField label="search your sessions" placeholder="search messages and tool output" value={queryInput} onChange={setQueryInput} onClear={() => { setQueryInput(''); commit({ query: '' }, 'replace'); }} />}
        {listSearch && <SearchField key={view.browse.wire} label={listSearch} placeholder={listSearch} value={listText} onChange={(text) => setListQuery({ browse: view.browse, text })} />}
        {view.browse === BrowseView.Grouped && <SessionTotalsLine totals={totals} />}
        <div className="home-toolbar-menus">
          {sessionsView && !searching && <ChoiceMenu
            ariaLabel="filters"
            className="home-filters-menu"
            align="end"
            closeOnChoose={false}
            onOpen={() => { if (home.projectError == null) void home.loadProjects(); }}
            trigger={<><SlidersHorizontal aria-hidden="true" /><span className="home-filters-word">filters</span>{filterCount > 0 && <><span className="choice-menu-count" aria-hidden="true">{filterCount}</span><span className="sr-only">, {filterCount} set</span></>}</>}
            groups={filterGroups}
            actions={[{ label: 'clear filters', disabled: filterCount === 0, onSelect: () => commit({ publication: 'all', project: null }) }]}
          />}
          {viewMenu}
        </div>
      </div>
      {sessionsView ? <>
        {searching ? <GroupedSessionsSection key={view.query} variant={GroupedLocalVariant.Search} query={view.query} invalidationKey={home.revision} label={GroupedSessionsLabels.Found} columns={listColumnsOf(shownColumns.map(({ wire }) => wire))} />
          : home.error != null && home.rootPage === null ? null
          : <RootSessionList
            rows={rows}
            childGroups={children}
            titles={titles}
            previews={previews}
            home={home}
            projectName={projectName}
            filter={view.publication}
            page={view.page}
            pageSize={view.pageSize}
            total={home.total}
            viewState={tableState}
            onCollapsedChange={(collapsed) => keepOnDevice({ collapsed })}
            onPageChange={next => commit({ page: next })}
            onPageSizeChange={size => commit({ pageSize: size, page: 1 })}
            loading={home.loading && home.rootPage === null}
          />}
      </> : <div id={`home-browse-${view.browse.wire}`}>
        <Suspense fallback={<SkeletonList rows={4} />}><LegacyHomeBrowse view={view.browse.wire as 'projects' | 'grouped' | 'flat'} query={listText} columns={listColumns.columns} onTotals={setTotals} /></Suspense>
      </div>}
    </div>
  </div>;
}
