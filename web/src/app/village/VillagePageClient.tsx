'use client';

import { useEffect, useState, useSyncExternalStore } from 'react';
import { zLocalContributionEvidenceKind, type LocalContributionEvidenceKind } from '@peasant-labs/schema';
import { VillageObservations } from '@peasant-labs/fairtrade/ui';
import { Button, Input, Skeleton } from '@/lib/ft-ui';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import { fetchVillageAuth } from '@/lib/api/settings';
import { villageAuthFocusReader, type VillageAuthReading } from '@/lib/api/villageAuthFocus';
import { ObservationController } from '@/lib/village/observations';
import { presentObservations } from '@/lib/village/presentation';
import { SignedOut } from './SignedOut';
import './village.css';

/**
 * The page of peasant online on this computer. Logged out, it is the way to log in.
 * While the login is being read nothing is claimed either way. A read that failed
 * keeps the last answer; with none, the saved observations say what is wrong.
 */
export default function VillagePageClient() {
  const [auth, setAuth] = useState<VillageAuthReading | undefined>(undefined);
  // The sign-in is read through the one reader the sidebar shares, so one
  // window focus is at most one read of it however many are mounted.
  useEffect(() => villageAuthFocusReader().subscribe(reading => setAuth(held => reading ?? held ?? null)), []);
  const signedOut = auth !== undefined && auth !== null && !auth.authenticated;
  if (auth !== undefined && !signedOut) return <Observations handle={auth?.username || null} />;
  return <div className="asb-page"><div className="village-page">
    <h1 className="iu-page-title page-title">peasant online</h1>
    {signedOut
      ? <SignedOut onSignedIn={() => { fetchVillageAuth().then(setAuth, () => setAuth(null)); }} />
      : <Skeleton label="checking whether you're logged in" avatar={false} lines={2} />}
  </div></div>;
}

function Observations({ handle }: {
  /** The logged-in account's name, so the page names it instead of its id. */
  handle: string | null;
}) {
  const [controller] = useState(() => new ObservationController());
  const state = useSyncExternalStore(controller.subscribe, controller.getSnapshot, controller.getSnapshot);
  const [view, setView] = useState<'catalog' | 'history'>('catalog');
  const [category, setCategory] = useState<LocalContributionEvidenceKind>('remote-attempts');
  const [filter, setFilter] = useState('');
  const [limit, setLimit] = useState('50');
  useEffect(() => {
    void controller.load();
    // A return from login/logout elsewhere re-reads only the selected LOCAL projection.
    const readSelected = () => { void controller.reselect(); };
    window.addEventListener('focus', readSelected);
    return () => { window.removeEventListener('focus', readSelected); controller.clear(); };
  }, [controller]);
  useEffect(() => { setFilter(''); setLimit('50'); }, [state.catalog?.scope.userId, state.catalog?.scope.villageUrl]);
  useEffect(() => {
    if (view === 'history' && state.catalog && !state.pagers[category].data) void controller.history(category);
    // Selection changes, not report/cache revision changes, initiate an evidence read.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [controller, view, category, state.catalog?.scope.userId, state.catalog?.scope.villageUrl]);
  function selectCategory(id: string) {
    const kind = zLocalContributionEvidenceKind.parse(id);
    setCategory(kind);
    setFilter(state.pagers[kind].collectiveId ?? '');
    setLimit(String(state.pagers[kind].limit));
  }
  return <div className="asb-page village-frame"><div className="village-page">
    <div className="village-page-context">
      <h1 className="iu-page-title page-title">online observations</h1>
    </div>
    <div className="village-page-tools">
      <Button onClick={() => { void controller.load(); }} disabled={state.loading}>reload saved observations</Button>
      {state.fetching && <Button onClick={controller.cancelFetch}>cancel metadata fetch</Button>}
      {view === 'history' && <details className="village-page-filter-tools">
        <summary className="btn btn-secondary btn-sm">filter this category</summary>
        <form className="village-page-filter" onSubmit={event => {
          event.preventDefault();
          void controller.filter(category, filter.trim() || undefined, Number(limit));
        }}>
          <label htmlFor="history-collective">collective id (optional; includes history-only collectives)</label>
          <Input id="history-collective" {...feedbackMaskProps(MaskCategory.SensitiveInputs)} value={filter} onChange={event => setFilter(event.target.value)} />
          <label htmlFor="history-limit">items per page</label>
          <Input id="history-limit" type="number" min={1} max={200} required value={limit} onChange={event => setLimit(event.target.value)} />
          <Button type="submit" disabled={!state.catalog}>apply to this category</Button>
        </form>
      </details>}
    </div>
    {/* Collective names and session titles are all through this view, so all of it is hidden. */}
    <div style={{ display: 'contents' }} {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      <VillageObservations
        key={state.catalog ? JSON.stringify([state.catalog.scope.villageUrl, state.catalog.scope.userId]) : 'unselected'}
        {...presentObservations(state, handle)}
        view={view} categoryId={category}
        onFetch={() => { void controller.fetch(); }}
        onTrack={(id: string, tracking: boolean) => { void controller.track(id, tracking); }}
        onViewChange={setView}
        onCategoryChange={selectCategory}
        onPageChange={(id: string, page: number) => { void controller.history(zLocalContributionEvidenceKind.parse(id), page); }}
        onRestart={(id: string) => { void controller.restart(zLocalContributionEvidenceKind.parse(id)); }}
      />
    </div>
  </div></div>;
}
