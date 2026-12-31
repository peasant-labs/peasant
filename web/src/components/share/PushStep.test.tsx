import { useState } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import YAML from 'yaml';
import pushStepCases from '@/lib/share/testdata/push_step.yaml?raw';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { PublishProvider } from '@/contexts/PublishContext';
import { PushStep, PushStepLabels } from '@/components/share/PushStep';
import type { ShareFooterActions } from '@/components/share/footer-actions';
import { SLOW_AFTER_MS } from '@/lib/share/checkingStage';
import { hiddenDetails } from '@/lib/share/hiddenDetails';
import type { RedactionCache } from '@/lib/share/redactionScan';
import type { ShareSession, ShareStatus } from '@/lib/share/types';
import { unreadPartsLine } from '@/lib/share/unreadParts';

import { SETUP_COPY } from '@/lib/setup/copy';
import { SIGN_IN_SLOW_MS } from '@/lib/kickstart/useVillageSignIn';
interface Case {
  name: string;
  statuses: ShareStatus[];
  tick: string[];
  audience: string;
  button: string;
  expectedAdd: string[];
  response?: {
    new?: number; updated?: number; skipped?: number; errors?: number;
    sessions: { status: string; transcriptUrl?: string; content?: string; error?: string; steps?: { collective: string; outcome: string; reason?: string }[] }[];
  };
  headline?: string;
  rows?: string[];
  notes?: string[];
  links?: string[];
  online: Record<string, string>[];
  readers?: string[];
  public?: boolean[];
  afterwards?: string;
  noAutomatic?: boolean;
  refusal?: { status: number; error: string };
  retry?: { status: number; error: string };
  failure?: string;
}
interface Fixture {
  requiredNames: string[];
  collectives: { id: string; name: string; members: number; mode: string; linked?: string; note: string }[];
  cases: Case[];
}

const fixture = YAML.parse(pushStepCases) as Fixture;
const idOf = (name: string) => fixture.collectives.find((entry) => entry.name === name)!.id;

const COLLECTIVES = fixture.collectives.map((entry) => ({
  group: {
    id: entry.id,
    name: entry.name,
    acceptance_mode: entry.mode,
    created_at: '2026-01-01T00:00:00Z',
    creator: { kind: 'anonymous' },
    data_access: 'members_only',
    description: null,
    display_members: true,
    linked_github_org: null,
    member_count: entry.members,
    member_since: '2026-01-01T00:00:00Z',
    role: 'member',
    transcript_count: 9,
    transcript_deletion_policy: 'user_choice',
    updated_at: '2026-01-01T00:00:00Z',
  },
  ...(entry.linked ? { suggestion: { reason: 'linked_repository', match: entry.linked } } : {}),
}));

function sessionsOf(statuses: ShareStatus[]): ShareSession[] {
  return statuses.map((shareStatus, index) => ({
    id: `sess-${index}`,
    provider: 'claude-code',
    projectName: 'demo-project',
    projectHash: 'ph-1',
    hostSlug: 'host',
    startTime: '2026-02-24T09:00:00Z',
    durationMins: 30,
    totalTokens: 10000,
    conversationTurns: 10,
    model: 'claude-sonnet-4-6',
    shareStatus,
    preview: `demo session ${index}`,
  }));
}

/** The publications read: `online` holds the collectives of each session that is online, by name, and `open` which of them are public. */
function publicationsOf(sessions: ShareSession[], online: Case['online'], open: boolean[] = []) {
  return sessions.map(({ id }, index) => ({
    sessionId: id, autoPublish: false, outsideSelection: false,
    ...(online[index] ? {
      state: 'published', transcriptId: `aaaaaaaa-aaaa-4aaa-8aaa-00000000000${index}`, transcriptUrl: `https://online.example.test/t${index}`, publishedAt: '2026-02-24T10:00:00Z',
      public: Boolean(open[index]),
      audience: Object.entries(online[index]).map(([name, status]) => ({ collectiveId: idOf(name), name, status })),
    } : { state: 'unpublished' }),
  }));
}

function mount(options: { statuses?: ShareStatus[]; collectives?: () => Response; push?: () => Response | Promise<Response>; online?: Case['online']; open?: boolean[]; publications?: () => Response; useMock?: boolean; cache?: RedactionCache; authenticated?: () => boolean } = {}) {
  const sessions = sessionsOf(options.statuses ?? ['new']);
  const ids = new Set(sessions.map((session) => session.id));
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const { pathname } = new URL(String(input), 'http://mounted.test');
    switch (pathname) {
      case LocalRoute.ListVillageCollectives.path(): return (options.collectives ?? (() => Response.json({ collectives: COLLECTIVES })))();
      case LocalRoute.PushSyncSessions.path(): return options.push!();
      case LocalRoute.ListPublications.path(): return options.publications?.() ?? Response.json({ publications: publicationsOf(sessions, options.online ?? [], options.open) });
      case LocalRoute.SyncLogin.path(): return Response.json({ status: 'pending' });
      case LocalRoute.GetSyncAuth.path(): return Response.json(options.authenticated?.() ? { authenticated: true, username: 'demo' } : { authenticated: false });
      default: throw new Error(`unexpected request ${init?.method ?? 'GET'} ${pathname}`);
    }
  });
  vi.stubGlobal('fetch', fetchMock);
  function Harness() {
    const [actions, setActions] = useState<ShareFooterActions | null>(null);
    return <>
      <PushStep sessions={sessions} selectedIds={ids} cache={options.cache} useMock={options.useMock} onFooterActionsChange={setActions} />
      <footer>{actions && <button type="button" disabled={actions.primary.disabled} onClick={actions.primary.onClick}>{actions.primary.label}</button>}</footer>
    </>;
  }
  render(<Harness />, { wrapper: PublishProvider });
  return fetchMock;
}

const pushBodies = (fetchMock: ReturnType<typeof mount>) => fetchMock.mock.calls
  .filter(([input]) => String(input).includes(LocalRoute.PushSyncSessions.path()))
  .map(([, init]) => JSON.parse(String(init!.body)));
const pushBody = (fetchMock: ReturnType<typeof mount>) => pushBodies(fetchMock)[0];
const publish = () => within(screen.getByRole('contentinfo')).getByRole('button');

afterEach(() => { vi.unstubAllGlobals(); vi.unstubAllEnvs(); });

describe('the publish step', () => {
  it('names its fixture cases', () => {
    expect(fixture.cases.map((entry) => entry.name).sort()).toEqual([...fixture.requiredNames].sort());
  });

  it.each(fixture.cases)('$name', async (entry) => {
    const user = userEvent.setup();
    let answers = 0;
    const fetchMock = mount({
      statuses: entry.statuses,
      online: entry.online,
      open: entry.public,
      push: () => {
        answers += 1;
        if (entry.retry && answers > 1) return Response.json({ error: entry.retry.error }, { status: entry.retry.status });
        if (entry.refusal) return Response.json({ error: entry.refusal.error }, { status: entry.refusal.status });
        const answer = entry.response!;
        return Response.json({
          new: answer.new ?? 0, updated: answer.updated ?? 0, skipped: answer.skipped ?? 0, errors: answer.errors ?? 0,
          sessions: answer.sessions.map(({ steps, content, ...session }, index) => ({
            sessionId: `sess-${index}`,
            ...session,
            ...(content ? { steps: [{ step: 'content', outcome: 'skipped', reason: content }] } : {}),
            ...(steps ? { steps: [
              { step: 'content', outcome: 'succeeded' },
              ...steps.map((step) => ({ step: 'add_collective', collectiveId: idOf(step.collective), outcome: step.outcome, ...(step.reason ? { reason: step.reason } : {}) })),
            ] } : {}),
          })),
        });
      },
    });
    for (const collective of fixture.collectives) {
      const box = await screen.findByRole('checkbox', { name: collective.name });
      // Nobody is asked to share: every collective starts unticked.
      expect(box).not.toBeChecked();
      expect(within(box.closest('li')!).getByText(collective.note)).toBeInTheDocument();
      expect(within(box.closest('li')!).getByText(`${collective.members} ${collective.members === 1 ? 'member' : 'members'}`)).toBeInTheDocument();
    }
    for (const name of entry.tick) await user.click(screen.getByRole('checkbox', { name }));
    expect(screen.getByText(entry.audience)).toBeInTheDocument();
    expect(screen.queryByText(/\bpublic\b/)).toBeNull();
    expect(publish()).toHaveTextContent(new RegExp(`^${entry.button}$`));
    await user.click(publish());

    const ids = entry.statuses.map((_, index) => `sess-${index}`);
    await waitFor(() => expect(pushBody(fetchMock)).toEqual({
      sessionIds: ids,
      redactionLevel: 'standard',
      ...(entry.expectedAdd.length ? { collectives: { add: entry.expectedAdd.map(idOf) } } : {}),
    }));
    if (entry.refusal) {
      const alert = await screen.findByRole('alert');
      expect(within(alert).getByText(entry.failure!)).toBeInTheDocument();
      expect(within(alert).getByText(entry.refusal.error)).toBeInTheDocument();
      expect(publish()).toHaveTextContent('try again');
      return;
    }
    expect(await screen.findByRole('heading', { name: entry.headline })).toBeInTheDocument();
    const rowsShown = () => within(screen.getByRole('region', { name: PushStepLabels.Sessions })).getAllByRole('listitem');
    const rows = rowsShown();
    expect(rows.map((row) => row.querySelector('.share-send-state')!.textContent)).toEqual(entry.rows);
    // Who can read it is what peasant online answers, not what was asked of it.
    const region = () => screen.queryByRole('region', { name: PushStepLabels.Readers });
    if (entry.afterwards) await waitFor(() => expect(within(region()!).getByText(entry.afterwards!)).toBeInTheDocument());
    else if (!entry.readers) await waitFor(() => expect(region()).toBeNull());
    await waitFor(() => expect([...region()?.querySelectorAll('li') ?? []].map((row) => `${row.querySelector('.share-send-title')!.textContent}: ${row.querySelector('.share-send-note')!.textContent}`)).toEqual(entry.readers ?? []));
    // One quiet way to automatic publishing, and only once something is online.
    expect(screen.queryAllByRole('link', { name: PushStepLabels.SetUpAutomatic }).map((link) => link.getAttribute('href'))).toEqual(entry.noAutomatic ? [] : ['/settings?section=automatic-publishing']);
    expect(rows.flatMap((row) => [...row.querySelectorAll('.share-send-note')].map((note) => note.textContent))).toEqual(entry.notes ?? []);
    if (entry.links) expect(within(rows[0]).getByRole('link')).toHaveAttribute('href', entry.links[0]);
    // The push is over: no collective can be ticked, and only a failed session leaves anything to do.
    expect(screen.queryAllByRole('checkbox')).toEqual([]);
    if (!entry.response!.errors) {
      expect(within(screen.getByRole('contentinfo')).queryByRole('button')).toBeNull();
      return;
    }
    expect(publish()).toHaveTextContent(/^try again$/);
    await user.click(publish());
    await waitFor(() => expect(pushBodies(fetchMock)).toHaveLength(2));
    const [first, second] = pushBodies(fetchMock);
    expect(second).toEqual(first);
    if (!entry.retry) return;
    const alert = await screen.findByRole('alert');
    expect(within(alert).getByText(entry.failure!)).toBeInTheDocument();
    expect(rowsShown().map((row) => row.querySelector('.share-send-state')!.textContent)).toEqual(entry.rows);
  });

  it('says so when peasant online cannot say who can read it', async () => {
    const user = userEvent.setup();
    let down = true;
    mount({
      push: () => Response.json({ new: 1, updated: 0, skipped: 0, errors: 0, sessions: [{ sessionId: 'sess-0', status: 'new' }] }),
      publications: () => (down ? Response.json({ error: 'no connection' }, { status: 502 }) : Response.json({ publications: publicationsOf(sessionsOf(['new']), [{ 'Acme Platform': 'approved' }]) })),
    });
    await waitFor(() => expect(publish()).toBeEnabled());
    await user.click(publish());
    const who = await screen.findByRole('region', { name: PushStepLabels.Readers });
    expect(await within(who).findByRole('alert')).toHaveTextContent('no connection');
    expect(who.querySelector('li')).toBeNull();
    down = false;
    await user.click(within(who).getByRole('button', { name: PushStepLabels.ReadAgain }));
    await waitFor(() => expect(who.querySelector('li')).toHaveTextContent('Acme Platformcan read'));
  });

  it('keeps the running time out of what a screen reader is told', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      mount({ push: () => new Promise(() => {}) });
      await waitFor(() => expect(screen.getAllByRole('checkbox')).not.toHaveLength(0));
      fireEvent.click(publish());
      await act(async () => { await vi.advanceTimersByTimeAsync(SLOW_AFTER_MS + 2_000); });
      expect(screen.getByText(PushStepLabels.Slow)).toBeInTheDocument();
      for (const status of screen.getAllByRole('status')) expect(status).not.toHaveTextContent(/\d+s\b/);
    } finally { vi.useRealTimers(); }
  });

  it('says how much each session has hidden, and where it goes', async () => {
    vi.stubEnv('NEXT_PUBLIC_COMMONS_URL', 'https://configured.example.test');
    mount({ cache: new Map([['standard:sess-0', { status: 'success', redactions: [], matchCount: 6 }]]) });
    expect(await screen.findByText(hiddenDetails(6))).toBeInTheDocument();
    expect(screen.getByText(/the originals stay on this computer/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'peasant online' })).toHaveAttribute('href', 'https://configured.example.test');
  });

  it('says how many parts are left out of what is sent', async () => {
    mount({ statuses: ['new', 'new'], cache: new Map([
      ['standard:sess-0', { status: 'success', redactions: [], unreadParts: 2 }],
      ['standard:sess-1', { status: 'success', redactions: [], unreadParts: 1 }],
    ]) });
    expect(await screen.findByText(unreadPartsLine([2, 1])!)).toBeInTheDocument();
  });

  it('publishes for someone who is in no collective', async () => {
    mount({ collectives: () => Response.json({ collectives: [] }) });
    expect(await screen.findByText('only you can read it until you add a collective.')).toBeInTheDocument();
    expect(publish()).toBeEnabled();
    expect(publish()).toHaveTextContent(/^publish$/);
  });

  it('logs in from the step, then offers the collectives', async () => {
    let signedIn = false;
    mount({
      authenticated: () => signedIn,
      collectives: () => (signedIn ? Response.json({ collectives: COLLECTIVES }) : Response.json({ error: 'log in first', code: 'village_signed_out' }, { status: 401 })),
    });
    expect(await screen.findByText('log in to peasant online to share your sessions with others.')).toBeInTheDocument();
    expect(publish()).toBeDisabled();
    signedIn = true;
    await userEvent.click(screen.getByRole('button', { name: PushStepLabels.LogIn }));
    expect(await screen.findByRole('checkbox', { name: 'Acme Platform' })).toBeInTheDocument();
    expect(publish()).toBeEnabled();
  });

  it('can stop waiting for a log in, and says when to', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      mount({ collectives: () => Response.json({ error: 'log in first', code: 'village_signed_out' }, { status: 401 }) });
      const logIn = await screen.findByRole('button', { name: PushStepLabels.LogIn });
      expect(screen.queryByRole('button', { name: PushStepLabels.StopWaiting })).toBeNull();
      fireEvent.click(logIn);
      const stop = await screen.findByRole('button', { name: PushStepLabels.StopWaiting });
      expect(screen.queryByText(SETUP_COPY.logInSlow)).toBeNull();
      await act(async () => { await vi.advanceTimersByTimeAsync(SIGN_IN_SLOW_MS); });
      expect(screen.getByText(SETUP_COPY.logInSlow)).toBeInTheDocument();
      fireEvent.click(stop);
      expect(screen.getByRole('button', { name: PushStepLabels.LogIn })).toBeEnabled();
      expect(screen.queryByText(SETUP_COPY.logInSlow)).toBeNull();
    } finally { vi.useRealTimers(); }
  });

  it('still publishes when the collectives cannot be read', async () => {
    let down = true;
    mount({ collectives: () => (down ? Response.json({ error: 'peasant online did not answer', code: 'village_unreachable' }, { status: 502 }) : Response.json({ collectives: COLLECTIVES })) });
    expect(await screen.findByText('peasant online did not answer')).toBeInTheDocument();
    expect(publish()).toBeEnabled();
    down = false;
    await userEvent.click(screen.getByRole('button', { name: PushStepLabels.TryAgain }));
    expect(await screen.findByRole('checkbox', { name: 'Acme Platform' })).toBeInTheDocument();
  });

  it('publishes nothing from example sessions', () => {
    const fetchMock = mount({ useMock: true });
    expect(publish()).toBeDisabled();
    expect(screen.getByText('these are example sessions, so nothing can be published.')).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
