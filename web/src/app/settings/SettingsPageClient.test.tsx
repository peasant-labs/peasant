import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DOCS } from '@/lib/docs';
import { StrictMode } from 'react';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { LocalSettingKind, type AutoPublishRule, type LocalSetting, type LocalSettingsResponse, type SyncAuthResponse } from '@peasant-labs/schema';
import { LOCAL_CLAIM_PRIMARY_LABEL } from '@/components/LocalClaimPrompt';
import { LOCAL_OWNER_CLAIM_PATH, LOCAL_OWNER_STATUS_PATH } from '@/lib/api/localOwner';
import { claimResultFor, dueLocalOwnerStatus, notApplicableLocalOwnerStatus, settledLocalOwnerStatus } from '@/test/fixtures/localOwner';
import SettingsPageClient from './SettingsPageClient';
import { SettingKeyRow } from '@/components/settings/SettingKeyRow';
import { SETTINGS_PATH } from '@/lib/api/settings';
import { isInsideMaskedElement } from '@/lib/feedback/masking';
import { MaskCategory, MaskMode } from '@/lib/feedback/types';
import { LOADED_FILES_COPY, SETTING_GROUP_OF, SETTINGS_SECTIONS, groupOf, sectionOfGroup, settingsSection, type SettingsSectionId } from '@/lib/settings/catalog';
import { SETTING_ROW_STATES } from '@/lib/ft-ui';
import {
  loadInstallCases,
  loadPendingInstallCases,
  loadPendingRuleWriteCases,
  loadPendingPatternWriteCases,
  loadAuthRecoveryCases,
  loadServerKeyNames,
  loadLoadedFilesRowCases,
  loadSettingWrites,
  loadSettingsSections,
  loadSettingsResponse,
} from '@/test/fixtures/settings';

/**
 * The settings page, mounted on the Local API answers the real server gives.
 * `fetch` is the one dependency replaced: every call the page makes goes
 * through the production API client and is recorded here.
 */

interface Answer { status: number; body: unknown }
type Route = (body: unknown, path: string) => Answer | Promise<Answer>;

interface Call { method: string; path: string; body: unknown }

let routes: Map<string, Route>;
let calls: Call[];

function answer(status: number, body: unknown): Answer {
  return { status, body };
}

/** Answers `method path`; a path ending in `/*` answers every path under it. */
function serve(method: string, path: string, route: Route) {
  routes.set(`${method} ${path}`, route);
}

function routeFor(method: string, path: string): Route | undefined {
  const exact = routes.get(`${method} ${path}`);
  if (exact) return exact;
  for (const [pattern, route] of routes) {
    const [verb, prefix] = pattern.split(' ');
    if (verb === method && prefix.endsWith('/*') && path.startsWith(prefix.slice(0, -1))) return route;
  }
  return undefined;
}

function mountServer({ settings, auth = { authenticated: false } }: { settings: LocalSettingsResponse; auth?: SyncAuthResponse }) {
  routes = new Map();
  calls = [];
  serve('GET', '/api/v1/settings', () => answer(200, settings));
  serve('GET', '/api/v1/sync/auth', () => answer(200, auth));
  // The claim control's read. The default answer is the signed-out one; a test
  // that needs the prompt or the ownership counts replaces this route.
  serve('GET', LOCAL_OWNER_STATUS_PATH, () => answer(200, notApplicableLocalOwnerStatus()));
  serve('GET', '/api/v1/village/collectives', () => answer(200, {
    collectives: [
      { group: villageGroup('3f9c1a2b-0000-4000-8000-000000000001', 'Acme Platform') },
      { group: villageGroup('3f9c1a2b-0000-4000-8000-000000000002', 'Acme Labs') },
    ],
  }));
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input);
    const method = init?.method ?? 'GET';
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, path: url.pathname, body });
    const route = routeFor(method, url.pathname);
    const reply = route ? await route(body, url.pathname) : answer(404, { error: `no route ${method} ${url.pathname}` });
    // `text` serves the settings transport; `json` serves the shared
    // validated Local API transport the claim controls read through.
    return { ok: reply.status >= 200 && reply.status < 300, status: reply.status, text: async () => JSON.stringify(reply.body), json: async () => reply.body };
  }));
}

function villageGroup(id: string, name: string) {  return {
    id,
    name,
    acceptance_mode: 'open',
    created_at: '2026-01-01T00:00:00Z',
    creator: { kind: 'anonymous' as const },
    data_access: 'members_only',
    description: null,
    display_members: true,
    linked_github_org: null,
    member_count: 4,
    member_since: '2026-01-01T00:00:00Z',
    role: 'member',
    transcript_count: 9,
    transcript_deletion_policy: 'user_choice',
    updated_at: '2026-01-01T00:00:00Z',
  };
}

function withRules(rules: AutoPublishRule[]): LocalSettingsResponse {
  return { ...loadSettingsResponse(), autoPublish: rules };
}

/** Mounts one section of the page, the account section unless named, once its groups show. */
async function mountPage(section: SettingsSectionId = 'account') {
  render(<SettingsPageClient section={section} />);
  await screen.findByRole('heading', { level: 2, name: settingsSection(section).label });
  await waitFor(() => expect(document.querySelector('[data-group]')).not.toBeNull());
}

/** The section that shows a key's row. */
function sectionOfKey(key: string): SettingsSectionId {
  return sectionOfGroup(groupOf(key)).id;
}

function rowOf(key: string): HTMLElement {
  const rows = document.querySelectorAll<HTMLElement>(`[data-setting-keys~="${key}"]`);
  expect(rows, `the row for ${key}`).toHaveLength(1);
  return rows[0];
}

function mutations(): Call[] {
  return calls.filter((call) => call.method !== 'GET');
}

beforeEach(() => {
  mountServer({ settings: loadSettingsResponse() });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('settings page groups', () => {
  for (const testCase of loadAuthRecoveryCases()) {
    it(`recovers sign-in reads in StrictMode: ${testCase.name}`, async () => {
      let recovered = false;
      let loggedOut = false;
      serve('GET', '/api/v1/sync/auth', () => {
        if (testCase.afterLogout && !loggedOut) return answer(200, { authenticated: true, username: 'alice-dev', villageUrl: 'https://api.village.peasantlabs.org' });
        return recovered ? answer(200, { authenticated: false }) : answer(testCase.status, { error: testCase.error });
      });
      serve('POST', '/api/v1/sync/logout', () => { loggedOut = true; return answer(200, { status: 'logged_out' }); });
      render(<StrictMode><SettingsPageClient /></StrictMode>);
      if (testCase.afterLogout) {
        await waitFor(() => expect(within(rowOf('village.connected')).getByText('@alice-dev')).toBeInTheDocument());
        fireEvent.click(within(rowOf('village.connected')).getByRole('button', { name: 'log out' }));
      }
      expect(await screen.findByRole('button', { name: 'retry login' })).toBeVisible();
      expect(screen.getByRole('alert')).toHaveTextContent(testCase.error);
      expect(document.querySelector('[data-group]')).not.toBeNull();
      expect(screen.queryAllByText('@alice-dev')).toHaveLength(0);
      expect(screen.queryByRole('button', { name: 'log out' })).toBeNull();
      recovered = true;
      fireEvent.click(screen.getByRole('button', { name: 'retry login' }));
      await waitFor(() => expect(screen.queryByRole('button', { name: 'retry login' })).toBeNull());
      expect(rowOf('village.connected')).toHaveTextContent('not connected');
      expect(screen.queryAllByText('@alice-dev')).toHaveLength(0);
      expect(mutations().map(({ method, path }) => `${method} ${path}`)).toEqual(testCase.afterLogout ? ['POST /api/v1/sync/logout'] : []);
    });
  }

  it('links exactly the manifest sections, in order, and shows each one\'s groups in order', async () => {
    const sections = loadSettingsSections();
    expect(SETTINGS_SECTIONS.map(({ id, label, groups }) => ({ id, name: label, groups: [...groups] }))).toEqual(sections.map(({ id, name, groups }) => ({ id, name, groups })));
    for (const section of sections) {
      await mountPage(section.id as SettingsSectionId);
      const nav = screen.getByRole('navigation', { name: 'settings sections' });
      expect(within(nav).getAllByRole('link').map((link) => link.textContent)).toEqual(sections.map(({ name }) => name));
      expect(within(nav).getByRole('link', { name: section.name })).toHaveAttribute('aria-current', 'page');
      expect(within(nav).getByRole('link', { name: section.name })).toHaveAttribute('href', `/settings?section=${section.id}`);
      expect(Array.from(document.querySelectorAll<HTMLElement>('[data-group]')).map((group) => group.dataset.group)).toEqual(section.groups);
      cleanup();
    }
  });

  it('titles the page settings above the section bar, names the section in its column, and carries no save footnote', async () => {
    await mountPage('redaction');
    // One page title, as fairtrade's demo and the online app place it: on the
    // page edge, before the section bar, with no breadcrumb.
    const title = screen.getByRole('heading', { level: 1, name: 'settings' });
    const bar = screen.getByRole('navigation', { name: 'settings sections' });
    expect(title.compareDocumentPosition(bar) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1);
    expect(screen.getByRole('heading', { level: 2, name: 'redaction' })).toBeInTheDocument();
    expect(screen.queryByRole('navigation', { name: 'Breadcrumb' })).toBeNull();
    expect(document.body.textContent).not.toContain('changes save right away');
  });

  it('opens the default section for a missing or unknown section id', async () => {
    render(<SettingsPageClient section="no-such-section" />);
    expect(await screen.findByRole('heading', { level: 2, name: 'account' })).toBeInTheDocument();
  });

  it('shows every key the server serves in exactly one group, the one the page names for it', async () => {
    const serverKeys = loadServerKeyNames();
    const sample = loadSettingsResponse();
    // The sample answer and the page's map both track the server's manifest.
    expect(new Set(sample.settings.map((setting) => setting.key))).toEqual(new Set(serverKeys));
    const unplaced = serverKeys.filter((key) => !(key in SETTING_GROUP_OF));
    expect(unplaced, 'keys the settings page has no group for').toEqual([]);
    const stale = Object.keys(SETTING_GROUP_OF).filter((key) => !serverKeys.includes(key));
    expect(stale, 'grouped keys the server no longer serves').toEqual([]);

    // Across every section, each key shows once, in its own group.
    const shownIn = new Map<string, (string | undefined)[]>();
    for (const section of SETTINGS_SECTIONS) {
      await mountPage(section.id);
      for (const key of serverKeys) {
        for (const node of document.querySelectorAll(`[data-setting-keys~="${key}"]`)) {
          shownIn.set(key, [...(shownIn.get(key) ?? []), node.closest<HTMLElement>('[data-group]')?.dataset.group]);
        }
      }
      cleanup();
    }
    for (const key of serverKeys) expect(shownIn.get(key), `${key}'s group`).toEqual([SETTING_GROUP_OF[key]]);
  });

  it('still shows a key it has no group for, as a plain row in advanced', async () => {
    const settings = loadSettingsResponse();
    settings.settings.push({ key: 'kickstart.intent', kind: 'string', value: null, effective: 'review', editable: true, inPeasantConfig: false });
    mountServer({ settings });
    await mountPage('advanced');
    expect(rowOf('kickstart.intent').closest<HTMLElement>('[data-group]')?.dataset.group).toBe('advanced');
  });

  it('carries no provenance or scope chip on any section, row or heading', async () => {
    const settings = loadSettingsResponse();
    // Half the keys are out of reach of peasant config; that is no reason for a badge.
    expect(settings.settings.some((setting) => !setting.inPeasantConfig)).toBe(true);
    mountServer({ settings });
    for (const section of SETTINGS_SECTIONS) {
      await mountPage(section.id);
      expect(document.querySelectorAll('.srow-tag, .chip').length, `${section.id} chips`).toBe(0);
      for (const text of ['not in peasant config', 'online only', 'this computer only']) {
        expect(document.body.textContent, `${section.id} reads ${text}`).not.toContain(text);
      }
      cleanup();
    }
  });
});

describe('settings page writes', () => {
  it.each(loadSettingWrites().map((testCase) => [testCase.name, testCase] as const))('%s', async (_name, testCase) => {
    expect(SETTING_ROW_STATES).toContain(testCase.expect.status);
    let release: () => void = () => {};
    if (testCase.answer && 'hold' in testCase.answer) {
      serve('PATCH', '/api/v1/settings', () => new Promise<Answer>((resolve) => { release = () => resolve(answer(500, { error: 'released' })); }));
    } else if (testCase.answer) {
      const { status, body } = testCase.answer;
      serve('PATCH', '/api/v1/settings', () => answer(status, body));
    }
    await mountPage(sectionOfKey(testCase.key));
    const row = rowOf(testCase.key);
    const group = row.closest('details');
    if (group) group.open = true;

    if (testCase.input.toggle) fireEvent.click(within(row).getByRole('switch'));
    if (testCase.input.select !== undefined) fireEvent.change(within(row).getByRole('combobox'), { target: { value: testCase.input.select } });
    if (testCase.input.type !== undefined) {
      fireEvent.click(within(row).getByRole('button', { name: /^edit / }));
      fireEvent.change(within(row).getByRole('textbox'), { target: { value: testCase.input.type } });
      fireEvent.click(within(row).getByRole('button', { name: 'save' }));
    }

    const current = () => rowOf(testCase.key);
    await waitFor(() => expect(current().getAttribute('data-status') ?? 'idle').toBe(testCase.expect.status));
    expect(mutations().map((call) => call.body)).toEqual(testCase.expect.request === null ? [] : [testCase.expect.request]);
    const control = within(current()).queryByRole('switch');
    if (control) expect(control.getAttribute('aria-checked')).toBe(testCase.expect.shown);
    else if (within(current()).queryByRole('combobox')) expect((within(current()).getByRole('combobox') as HTMLSelectElement).value).toBe(testCase.expect.shown);
    else expect(current().querySelector('.srow-text-value')?.textContent).toBe(testCase.expect.shown);
    const alert = within(current()).queryByRole('alert');
    expect(alert?.textContent ?? null).toBe(testCase.expect.alert);
    release();
  });

  it('reads the saved row back into the summary', async () => {
    serve('PATCH', '/api/v1/settings', () => answer(200, { key: 'push.sharePreference', kind: 'choice', value: 'share-later', effective: 'share-later', options: ['', 'share-later'], editable: true, inPeasantConfig: true }));
    await mountPage();
    fireEvent.change(within(rowOf('push.sharePreference')).getByRole('combobox'), { target: { value: 'share-later' } });
    await waitFor(() => expect(rowOf('push.sharePreference').getAttribute('data-status')).toBe('settled'));
    expect((within(rowOf('push.sharePreference')).getByRole('combobox') as HTMLSelectElement).value).toBe('share-later');
  });
});

describe('settings page village and projects', () => {
  it('mounts the local ownership claim control in the account section, with its controls while due', async () => {
    mountServer({ settings: loadSettingsResponse(), auth: { authenticated: true, username: 'alice-dev', villageUrl: 'https://api.village.peasantlabs.org' } });
    const dueStatus = () => answer(200, dueLocalOwnerStatus({ total: 3, unclaimed: 3 }, { total: 1, unclaimed: 1 }));
    const completedStatus = () => answer(200, settledLocalOwnerStatus('completed', { total: 3, unclaimed: 0 }, { total: 1, unclaimed: 0 }));
    let claimed = false;
    serve('GET', LOCAL_OWNER_STATUS_PATH, () => (claimed ? completedStatus() : dueStatus()));
    serve('POST', LOCAL_OWNER_CLAIM_PATH, () => {
      claimed = true;
      return answer(200, claimResultFor(settledLocalOwnerStatus('completed', { total: 3, unclaimed: 0 }, { total: 1, unclaimed: 0 }), 4));
    });
    await mountPage();

    const row = document.querySelector<HTMLElement>('[data-local-ownership]')!;
    expect(row).not.toBeNull();
    expect(row).toHaveTextContent('3 sessions and 1 annotation have no owner yet. claiming marks them as yours.');
    // The claim control is the one action that writes, and it stays available.
    fireEvent.click(within(row).getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL }));
    await waitFor(() => expect(mutations()).toEqual([{ method: 'POST', path: LOCAL_OWNER_CLAIM_PATH, body: { all: false } }]));
    await waitFor(() => expect(row).toHaveTextContent('you claimed this computer for your account; the claim control stays for later.'));
    expect(within(row).getByRole('button', { name: LOCAL_CLAIM_PRIMARY_LABEL })).toBeInTheDocument();
  });

  it('shows the sign-in and logs out through POST /api/v1/sync/logout', async () => {
    let signedIn = true;
    mountServer({ settings: loadSettingsResponse(), auth: { authenticated: true, username: 'alice-dev', villageUrl: 'https://api.village.peasantlabs.org' } });
    serve('GET', '/api/v1/sync/auth', () => answer(200, signedIn ? { authenticated: true, username: 'alice-dev', villageUrl: 'https://api.village.peasantlabs.org' } : { authenticated: false }));
    serve('POST', '/api/v1/sync/logout', () => { signedIn = false; return answer(200, { status: 'logged_out' }); });
    await mountPage();
    const row = rowOf('village.connected');
    await within(row).findByText('@alice-dev');
    expect(mutations()).toEqual([]);
    fireEvent.click(within(row).getByRole('button', { name: 'log out' }));
    await within(rowOf('village.connected')).findByText('not connected');
    expect(mutations().map(({ method, path }) => `${method} ${path}`)).toEqual(['POST /api/v1/sync/logout']);
  });

  it('keeps the sign-in when logging out fails, and shows why', async () => {
    mountServer({ settings: loadSettingsResponse(), auth: { authenticated: true, username: 'alice-dev' } });
    serve('POST', '/api/v1/sync/logout', () => answer(500, { error: 'Village logout could not remove the stored credential. This computer is still logged in.', code: 'sync_logout_failed' }));
    await mountPage();
    const row = rowOf('village.connected');
    fireEvent.click(await within(row).findByRole('button', { name: 'log out' }));
    expect(await within(rowOf('village.connected')).findByRole('alert')).toHaveTextContent('This computer is still logged in.');
    expect(within(rowOf('village.connected')).getByText('@alice-dev')).toBeInTheDocument();
  });

  it('shows the saved selection and links to the docs to change it, without a control that edits it', async () => {
    await mountPage('projects');
    const row = rowOf('selection.mode');
    expect(row).toBe(rowOf('selection.harnesses'));
    // How to change the selection lives in the docs; the row teaches no command.
    expect(within(row).getByRole('link', { name: /^change the selection/ })).toHaveAttribute('href', DOCS.selection);
    expect(row.textContent).not.toContain('peasant kickstart');
    expect(within(row).queryByRole('switch')).toBeNull();
    expect(within(row).queryByRole('combobox')).toBeNull();
    expect(within(row).queryByRole('button', { name: /^edit/ })).toBeNull();
    // Part of the selection: its switch shows the value and cannot be moved here.
    expect(within(rowOf('selection.autoIngestNewBranches')).getByRole('switch')).toBeDisabled();
  });
});

describe('settings page custom patterns', () => {
  for (const testCase of loadPendingPatternWriteCases()) {
    it(testCase.name, async () => {
      const settings = loadSettingsResponse();
      const setting = settings.settings.find(({ key }) => key === 'redaction.custom_patterns')!;
      setting.value = setting.effective = testCase.patterns;
      mountServer({ settings });
      let persisted: unknown = testCase.patterns;
      let release!: () => void;
      serve('PATCH', '/api/v1/settings', (body) => {
        const value = (body as { value: unknown }).value;
        const saved = () => {
          persisted = value;
          return answer(200, { ...setting, value, effective: value });
        };
        if (mutations().length === 1) return new Promise<Answer>((resolve) => { release = () => resolve(saved()); });
        return saved();
      });
      await mountPage('redaction');
      const block = rowOf('redaction.custom_patterns');
      const [first, second] = testCase.patterns;
      fireEvent.click(within(block).getByRole('button', { name: `more for ${first.id}` }));
      fireEvent.click(await screen.findByRole('menuitem', { name: 'remove' }));
      await waitFor(() => expect(release).toBeTypeOf('function'));
      expect(within(block).getByRole('button', { name: 'add a pattern' })).toBeDisabled();
      fireEvent.click(within(block).getByRole('button', { name: `more for ${second.id}` }));
      for (const item of await screen.findAllByRole('menuitem')) expect(item).toHaveAttribute('aria-disabled', 'true');
      fireEvent.click(screen.getByRole('menuitem', { name: 'remove' }));
      fireEvent.click(within(block).getByRole('button', { name: 'add a pattern' }));
      expect(mutations().map(({ body }) => body)).toEqual([{ key: setting.key, value: [second] }]);
      expect(persisted).toEqual(testCase.patterns);
      fireEvent.keyDown(document.activeElement!, { key: 'Escape' });
      release();
      await waitFor(() => expect(within(block).queryByText(first.id)).toBeNull());
      expect(persisted).toEqual([second]);
      expect(within(block).getByRole('button', { name: 'add a pattern' })).toBeEnabled();
      fireEvent.click(within(block).getByRole('button', { name: `more for ${second.id}` }));
      expect(await screen.findByRole('menuitem', { name: 'remove' })).not.toHaveAttribute('aria-disabled', 'true');
      fireEvent.click(screen.getByRole('menuitem', { name: 'remove' }));
      await within(block).findByText('no patterns yet. the built-in rules still apply.');
      expect(persisted).toBeNull();
      expect(mutations().map(({ body }) => body)).toEqual([
        { key: setting.key, value: [second] },
        { key: setting.key, value: null },
      ]);
    });
  }

  it('adds a pattern with one write of the whole list, and keeps the list when the write is refused', async () => {
    let refuse = true;
    serve('PATCH', '/api/v1/settings', (body) => {
      if (refuse) return answer(400, { key: 'redaction.custom_patterns', error: 'This value would make the configuration invalid: config: custom pattern "acme-host": invalid regex. Nothing was changed.' });
      const value = (body as { value: unknown }).value;
      return answer(200, { key: 'redaction.custom_patterns', kind: 'structured', value, effective: value, editable: true, inPeasantConfig: false });
    });
    await mountPage('redaction');
    const block = rowOf('redaction.custom_patterns');
    fireEvent.click(within(block).getByRole('button', { name: 'add a pattern' }));
    fireEvent.change(within(block).getByLabelText('name'), { target: { value: 'acme-host' } });
    fireEvent.change(within(block).getByLabelText('category'), { target: { value: 'project' } });
    fireEvent.change(within(block).getByLabelText('pattern (a regular expression)'), { target: { value: '[a-z' } });
    fireEvent.change(within(block).getByLabelText('replace with'), { target: { value: '<ACME_HOST>' } });
    fireEvent.click(within(block).getByRole('button', { name: 'save pattern' }));
    expect(await within(rowOf('redaction.custom_patterns')).findByRole('alert')).toHaveTextContent('invalid regex');
    expect(within(rowOf('redaction.custom_patterns')).getByText('no patterns yet. the built-in rules still apply.')).toBeInTheDocument();

    refuse = false;
    fireEvent.change(within(rowOf('redaction.custom_patterns')).getByLabelText('pattern (a regular expression)'), { target: { value: '[a-z]+\\.acme\\.internal' } });
    fireEvent.click(within(rowOf('redaction.custom_patterns')).getByRole('button', { name: 'save pattern' }));
    await within(rowOf('redaction.custom_patterns')).findByText('acme-host');
    expect(mutations().map((call) => call.body)).toEqual([
      { key: 'redaction.custom_patterns', value: [{ id: 'acme-host', category: 'project', pattern: '[a-z', replacement: '<ACME_HOST>' }] },
      { key: 'redaction.custom_patterns', value: [{ id: 'acme-host', category: 'project', pattern: '[a-z]+\\.acme\\.internal', replacement: '<ACME_HOST>' }] },
    ]);
  });
});

describe('settings page load', () => {
  it('shows why the settings could not be read, and reads them again on request', async () => {
    let fail = true;
    serve('GET', '/api/v1/settings', () => (fail
      ? answer(500, { error: 'redaction.level is "maximum", which this version cannot apply. Set redaction.level to standard, then reload.' })
      : answer(200, loadSettingsResponse())));
    render(<SettingsPageClient />);
    expect(await screen.findByText(/redaction.level is "maximum"/)).toBeInTheDocument();
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'try again' }));
    await waitFor(() => expect(document.querySelector('[data-group]')).not.toBeNull());
  });
});

describe('auto-publish install', () => {
  for (const testCase of loadPendingInstallCases()) {
    it(testCase.name, async () => {
      const rule = testCase.rule;
      mountServer({ settings: withRules([rule]), auth: { authenticated: true, username: 'alice-dev' } });
      let release!: (reply: Answer) => void;
      serve('POST', `/api/v1/settings/auto-publish/${rule.id}/install`, () => new Promise<Answer>((resolve) => { release = resolve; }));
      serve('PUT', `/api/v1/settings/auto-publish/${rule.id}`, (body) => answer(200, { ...rule, ...(body as object), repositories: [] }));
      await mountPage('automatic-publishing');
      const group = document.querySelector<HTMLElement>('[data-group="auto-publish"]')!;
      const item = group.querySelector<HTMLElement>(`[data-rule-id="${rule.id}"]`)!;
      const menu = within(item).getByRole('button', { name: `more for ${rule.match}` });
      const toggle = within(item).getByRole('switch');
      if (testCase.openForm) {
        fireEvent.click(menu);
        fireEvent.click(await screen.findByRole('menuitem', { name: 'edit' }));
        await within(group).findByRole('checkbox', { name: 'Acme Platform' });
        expect(within(group).getByRole('button', { name: 'save rule' })).toBeEnabled();
      }
      fireEvent.click(within(group).getByRole('button', { name: 'install in 1 repository' }));
      await waitFor(() => expect(release).toBeTypeOf('function'));
      expect(toggle).toBeDisabled();

      fireEvent.click(toggle);
      fireEvent.click(menu);
      for (const entry of await screen.findAllByRole('menuitem')) expect(entry).toHaveAttribute('aria-disabled', 'true');
      fireEvent.click(screen.getByRole('menuitem', { name: 'remove' }));
      expect(item).toBeInTheDocument();
      fireEvent.keyDown(menu, { key: 'Escape' });
      if (testCase.openForm) {
        const form = within(group).getByRole('form', { name: `edit ${rule.match}` });
        for (const control of form.querySelectorAll('input,select,button')) expect(control).toBeDisabled();
        fireEvent.click(within(form).getByRole('button', { name: 'save rule' }));
        fireEvent.click(within(form).getByRole('button', { name: 'cancel' }));
        expect(form).toBeInTheDocument();
      } else {
        const add = within(group).getByRole('button', { name: 'add a folder or repository' });
        expect(add).toBeDisabled();
        fireEvent.click(add);
        expect(within(group).queryByRole('form')).toBeNull();
      }
      expect(mutations().map(({ method, path }) => `${method} ${path}`)).toEqual([`POST /api/v1/settings/auto-publish/${rule.id}/install`]);
      const repository = rule.repositories[0];
      release(answer(200, { ...repository, hooks: repository.hooks.map((hook) => ({ ...hook, status: 'installed' })) }));
      await within(group).findByRole('list', { name: 'install results' });
      expect(toggle).toBeEnabled();
      expect(menu).toBeEnabled();
      if (testCase.openForm) {
        const form = within(group).getByRole('form', { name: `edit ${rule.match}` });
        for (const control of form.querySelectorAll('input,select,button')) expect(control).toBeEnabled();
        fireEvent.change(within(form).getByLabelText('folder'), { target: { value: testCase.nextMatch } });
        fireEvent.click(within(form).getByRole('button', { name: 'save rule' }));
        await waitFor(() => expect(group.querySelector('[data-rule-id]')?.textContent).toContain(testCase.nextMatch));
      } else {
        expect(within(group).getByRole('button', { name: 'add a folder or repository' })).toBeEnabled();
        fireEvent.click(toggle);
        await within(group).findByText(/paused, publishes nothing/);
      }
      expect(mutations().map(({ method, path }) => `${method} ${path}`)).toEqual([
        `POST /api/v1/settings/auto-publish/${rule.id}/install`,
        `PUT /api/v1/settings/auto-publish/${rule.id}`,
      ]);
      expect((mutations()[1].body as { events: string[]; match: string })).toMatchObject(testCase.openForm
        ? { events: rule.events, match: testCase.nextMatch }
        : { events: [], match: rule.match });
    });
  }
  it.each(loadInstallCases().map((testCase) => [testCase.name, testCase] as const))('%s', async (_name, testCase) => {
    mountServer({ settings: withRules(testCase.rules), auth: { authenticated: true, username: 'alice-dev' } });
    // The install endpoint is rule-scoped, so each rule's call gets its own
    // answer: a rule answers only for the events it installs.
    for (const rule of testCase.rules) {
      const answers = testCase.answers[rule.id] ?? {};
      serve('POST', `/api/v1/settings/auto-publish/${rule.id}/install`, (body) => answers[(body as { path: string }).path]);
    }
    await mountPage('automatic-publishing');
    const group = document.querySelector<HTMLElement>('[data-group="auto-publish"]')!;
    const installs = () => mutations().filter((call) => call.path.endsWith('/install'));

    if (testCase.offer === null) {
      expect(within(group).queryByRole('button', { name: /^install in/ })).toBeNull();
      expect(mutations()).toEqual([]);
      return;
    }
    const action = within(group).getByRole('button', { name: testCase.offer });
    // Nothing is installed before the click, and every repository discloses what
    // the install will do first.
    expect(mutations()).toEqual([]);
    const pending = within(group).getByRole('list', { name: 'repositories to install in' });
    for (const [path, texts] of Object.entries(testCase.preview)) {
      const item = Array.from(pending.querySelectorAll('li')).find((li) => li.querySelector(`[title="${path}"]`));
      expect(item, `the preview for ${path}`).toBeDefined();
      const details = item!.querySelector<HTMLDetailsElement>('details.stg-install-preview');
      expect(details, `${path} has an install preview`).not.toBeNull();
      details!.open = true;
      for (const text of texts) expect(item!.textContent, `${path} preview shows ${text}`).toContain(text);
    }
    fireEvent.click(action);
    const results = await within(group).findByRole('list', { name: 'install results' });
    expect(installs().map((call) => `${call.path.split('/').at(-2)} -> ${(call.body as { path: string }).path}`)).toEqual(testCase.calls);
    for (const [path, texts] of Object.entries(testCase.shows)) {
      const item = Array.from(results.querySelectorAll('li')).find((li) => li.querySelector(`[title="${path}"]`));
      expect(item, `the result for ${path}`).toBeDefined();
      for (const text of texts) expect(item!.textContent, `${path} shows ${text}`).toContain(text);
    }
    for (const [ruleId, texts] of Object.entries(testCase.refreshed)) {
      const item = group.querySelector<HTMLElement>(`[data-rule-id="${ruleId}"]`)!;
      for (const text of texts) expect(item.textContent, `${ruleId} shows ${text}`).toContain(text);
    }
  });
});

describe('auto-publish rules', () => {
  for (const testCase of loadPendingRuleWriteCases()) {
    it(testCase.name, async () => {
      const [first, second] = testCase.rules;
      mountServer({ settings: withRules(testCase.rules) });
      let release!: (reply: Answer) => void;
      serve('PUT', `/api/v1/settings/auto-publish/${first.id}`, () => new Promise<Answer>((resolve) => { release = resolve; }));
      serve('PUT', `/api/v1/settings/auto-publish/${second.id}`, (body) => answer(200, { ...second, ...(body as object), repositories: [] }));
      await mountPage('automatic-publishing');
      const group = document.querySelector<HTMLElement>('[data-group="auto-publish"]')!;
      const ruleItem = (id: string) => group.querySelector<HTMLElement>(`[data-rule-id="${id}"]`)!;
      const firstToggle = within(ruleItem(first.id)).getByRole('switch');
      const secondToggle = within(ruleItem(second.id)).getByRole('switch');
      fireEvent.click(firstToggle);
      await waitFor(() => expect(release).toBeTypeOf('function'));
      expect(firstToggle).toBeDisabled();
      expect(secondToggle).toBeDisabled();
      const install = within(group).getByRole('button', { name: 'install in 2 repositories' });
      expect(install).toBeDisabled();
      fireEvent.click(secondToggle);
      fireEvent.click(install);
      fireEvent.click(within(ruleItem(second.id)).getByRole('button', { name: `more for ${second.match}` }));
      for (const entry of await screen.findAllByRole('menuitem')) expect(entry).toHaveAttribute('aria-disabled', 'true');
      fireEvent.click(screen.getByRole('menuitem', { name: 'remove' }));
      fireEvent.keyDown(screen.getByRole('menuitem', { name: 'remove' }), { key: 'Escape' });
      expect(mutations().map(({ method, path }) => `${method} ${path}`)).toEqual([`PUT /api/v1/settings/auto-publish/${first.id}`]);
      release(answer(200, { ...first, events: [], repositories: [] }));
      await within(ruleItem(first.id)).findByText(/paused, publishes nothing/);
      expect(within(ruleItem(second.id)).getByRole('switch')).toHaveAttribute('aria-checked', 'true');
      expect(secondToggle).toBeEnabled();
      expect(within(group).getByRole('button', { name: 'install in 1 repository' })).toBeEnabled();
      fireEvent.click(secondToggle);
      await within(ruleItem(second.id)).findByText(/paused, publishes nothing/);
      expect(within(ruleItem(first.id)).getByRole('switch')).toHaveAttribute('aria-checked', 'false');
      expect(mutations().map(({ method, path, body }) => ({ method, path, events: (body as { events: string[] }).events }))).toEqual([
        { method: 'PUT', path: `/api/v1/settings/auto-publish/${first.id}`, events: [] },
        { method: 'PUT', path: `/api/v1/settings/auto-publish/${second.id}`, events: [] },
      ]);
    });
  }
  const rule: AutoPublishRule = {
    id: 'acme-work',
    kind: 'folder',
    match: '~/work/acme/**',
    events: ['pre-push'],
    collectives: ['3f9c1a2b-0000-4000-8000-000000000001'],
    repositories: [{ path: '/home/alice/work/acme/api', label: 'github.com:acme/api', hooks: [{ event: 'pre-push', status: 'installed' }] }],
  };

  it('names the collectives when signed in, and pauses a rule with one save and no install', async () => {
    mountServer({ settings: withRules([rule]), auth: { authenticated: true, username: 'alice-dev' } });
    serve('PUT', '/api/v1/settings/auto-publish/acme-work', (body) => answer(200, { ...rule, ...(body as object), repositories: [{ ...rule.repositories[0], hooks: [] }] }));
    await mountPage('automatic-publishing');
    const item = document.querySelector<HTMLElement>('[data-rule-id="acme-work"]')!;
    await within(item).findByText('Acme Platform');
    expect(item).toHaveTextContent(/publishes to Acme Platform on git push/);
    fireEvent.click(within(item).getByRole('switch'));
    await within(document.querySelector<HTMLElement>('[data-rule-id="acme-work"]')!).findByText(/paused, publishes nothing/);
    expect(mutations().map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      { method: 'PUT', path: '/api/v1/settings/auto-publish/acme-work', body: { kind: 'folder', match: '~/work/acme/**', events: [], collectives: ['3f9c1a2b-0000-4000-8000-000000000001'] } },
    ]);
  });

  it('editing only the collectives keeps both of a two-event rule\'s events', async () => {
    const twoEvent: AutoPublishRule = { ...rule, events: ['pre-push', 'post-commit'], repositories: [] };
    mountServer({ settings: withRules([twoEvent]), auth: { authenticated: true, username: 'alice-dev' } });
    serve('PUT', '/api/v1/settings/auto-publish/acme-work', (body) => answer(200, { ...twoEvent, ...(body as object), repositories: [] }));
    await mountPage('automatic-publishing');
    const group = document.querySelector<HTMLElement>('[data-group="auto-publish"]')!;
    fireEvent.click(within(group).getByRole('button', { name: 'more for ~/work/acme/**' }));
    fireEvent.click(await screen.findByRole('menuitem', { name: 'edit' }));
    const form = within(group).getByRole('form', { name: 'edit ~/work/acme/**' });
    // Both events start checked from the rule, not from a default.
    expect(within(form).getByRole('checkbox', { name: 'on git push' })).toBeChecked();
    expect(within(form).getByRole('checkbox', { name: 'on each commit' })).toBeChecked();
    fireEvent.click(within(form).getByRole('checkbox', { name: 'Acme Labs' }));
    fireEvent.click(within(form).getByRole('button', { name: 'save rule' }));
    await waitFor(() => expect(mutations()).toHaveLength(1));
    expect(mutations()[0].body).toEqual({
      kind: 'folder',
      match: '~/work/acme/**',
      events: ['pre-push', 'post-commit'],
      collectives: ['3f9c1a2b-0000-4000-8000-000000000001', '3f9c1a2b-0000-4000-8000-000000000002'],
    });
  });

  it('a deliberate event toggle saves only the chosen events', async () => {
    const twoEvent: AutoPublishRule = { ...rule, events: ['pre-push', 'post-commit'], repositories: [] };
    mountServer({ settings: withRules([twoEvent]), auth: { authenticated: true, username: 'alice-dev' } });
    serve('PUT', '/api/v1/settings/auto-publish/acme-work', (body) => answer(200, { ...twoEvent, ...(body as object), repositories: [] }));
    await mountPage('automatic-publishing');
    const group = document.querySelector<HTMLElement>('[data-group="auto-publish"]')!;
    fireEvent.click(within(group).getByRole('button', { name: 'more for ~/work/acme/**' }));
    fireEvent.click(await screen.findByRole('menuitem', { name: 'edit' }));
    const form = within(group).getByRole('form', { name: 'edit ~/work/acme/**' });
    fireEvent.click(within(form).getByRole('checkbox', { name: 'on each commit' }));
    fireEvent.click(within(form).getByRole('button', { name: 'save rule' }));
    await waitFor(() => expect(mutations()).toHaveLength(1));
    expect((mutations()[0].body as { events: string[] }).events).toEqual(['pre-push']);
  });

  /** The form for a new rule on a folder, with the server that accepts it. */
  async function newRuleForm() {
    mountServer({ settings: withRules([]), auth: { authenticated: true, username: 'alice-dev' } });
    serve('PUT', '/api/v1/settings/auto-publish/*', (body, path) => answer(200, {
      id: decodeURIComponent(path.split('/').at(-1)!),
      ...(body as object),
      repositories: [{ path: '/home/alice/work/acme/api', label: 'github.com:acme/api', hooks: [{ event: 'pre-push', status: 'absent' }] }],
    }));
    await mountPage('automatic-publishing');
    const group = document.querySelector<HTMLElement>('[data-group="auto-publish"]')!;
    fireEvent.click(within(group).getByRole('button', { name: 'add a folder or repository' }));
    fireEvent.change(within(group).getByLabelText('folder'), { target: { value: '~/work/acme/**' } });
    return {
      group,
      collective: await within(group).findByRole('checkbox', { name: 'Acme Platform' }),
      save: async () => {
        fireEvent.click(within(group).getByRole('button', { name: 'save rule' }));
        await within(group).findByRole('button', { name: 'install in 1 repository' });
      },
    };
  }

  it('adds a rule with one save, installs nothing, then offers the repositories it covers', async () => {
    const { group, collective, save } = await newRuleForm();
    fireEvent.click(collective);
    await save();
    const saves = mutations();
    expect(saves).toHaveLength(1);
    expect(saves[0].method).toBe('PUT');
    expect(saves[0].path).toMatch(/^\/api\/v1\/settings\/auto-publish\/rule-[0-9a-f]{12}$/);
    expect(saves[0].body).toEqual({ kind: 'folder', match: '~/work/acme/**', events: ['pre-push'], collectives: ['3f9c1a2b-0000-4000-8000-000000000001'] });
  });

  it('saves a rule with no collective and says only the owner can read what it publishes', async () => {
    const { group, collective, save } = await newRuleForm();
    expect(collective).not.toBeChecked();
    // the shared checkbox writes its label in small letters; a name people gave keeps theirs
    expect(collective.closest('label')?.querySelector('.normal-case')).toHaveTextContent(/^Acme Platform$/);
    expect(group).toHaveTextContent('with none, a new one is private to you, and an update keeps its readers.');
    await save();
    expect(mutations().map(({ body }) => body)).toEqual([{ kind: 'folder', match: '~/work/acme/**', events: ['pre-push'], collectives: [] }]);
    const item = document.querySelector<HTMLElement>('[data-rule-id]')!;
    expect(item).toHaveTextContent('publishes on git push, new ones private to you');
    expect(item).not.toHaveTextContent('collective');
  });

  it('removes a rule and explains that retained hooks require another active binding', async () => {
    mountServer({ settings: withRules([rule]) });
    serve('DELETE', '/api/v1/settings/auto-publish/acme-work', () => answer(200, { id: 'acme-work', repositories: rule.repositories }));
    await mountPage('automatic-publishing');
    const item = document.querySelector<HTMLElement>('[data-rule-id="acme-work"]')!;
    fireEvent.click(within(item).getByRole('button', { name: 'more for ~/work/acme/**' }));
    fireEvent.click(await screen.findByRole('menuitem', { name: 'remove' }));
    expect(await screen.findByRole('status')).toHaveTextContent('its hook stays in 1 repository as files. rule-required hooks publish only if another active binding covers the repository and event. separately installed terminal hooks keep their own consent.');
    expect(document.querySelector('[data-rule-id="acme-work"]')).toBeNull();
    expect(mutations().map(({ method, path }) => `${method} ${path}`)).toEqual(['DELETE /api/v1/settings/auto-publish/acme-work']);
  });
});

describe('SettingKeyRow non-text masking fail-safe', () => {
  it('checks SETTING_ROW_STATES membership by value without relying on tuple order', () => {
    expect(new Set(SETTING_ROW_STATES)).toEqual(new Set(['idle', 'pending', 'settled', 'failed']));
  });

  it('wraps editable Boolean and Choice rows safely instead of throwing when maskCategory is passed at runtime', () => {
    const booleanSetting: LocalSetting = {
      key: 'push.autoPublishIntent',
      kind: LocalSettingKind.Boolean,
      value: true,
      effective: true,
      editable: true,
      inPeasantConfig: true,
    };
    const choiceSetting: LocalSetting = {
      key: 'display.theme',
      kind: LocalSettingKind.Choice,
      value: 'dark',
      effective: 'dark',
      options: ['dark', 'light'],
      editable: true,
      inPeasantConfig: true,
    };

    const { rerender } = render(
      <SettingKeyRow setting={booleanSetting} onSaved={() => {}} maskCategory={MaskCategory.SensitiveInputs} />,
    );
    const toggle = screen.getByRole('switch');
    expect(isInsideMaskedElement(toggle, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(toggle, MaskMode.Unmasked)).toBe(true);

    rerender(
      <SettingKeyRow setting={choiceSetting} onSaved={() => {}} maskCategory={MaskCategory.SensitiveInputs} />,
    );
    const select = screen.getByRole('combobox');
    expect(isInsideMaskedElement(select, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(select, MaskMode.Unmasked)).toBe(true);
  });

  it('accepts read-only Boolean and Choice settings and masks only their value', () => {
    const readOnlyBoolean = {
      key: 'push.autoPublishIntent',
      kind: LocalSettingKind.Boolean,
      value: true,
      effective: true,
      editable: false as const,
      inPeasantConfig: true,
    };
    const readOnlyChoice = {
      key: 'display.theme',
      kind: LocalSettingKind.Choice,
      value: 'dark',
      effective: 'dark',
      options: ['dark', 'light'],
      editable: false as const,
      inPeasantConfig: true,
    };

    const { container, rerender } = render(
      <SettingKeyRow setting={readOnlyBoolean} onSaved={() => {}} maskCategory={MaskCategory.SensitiveInputs} />,
    );
    expect(isInsideMaskedElement(container.querySelector('.stg-readonly-value')!, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(container.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);

    rerender(
      <SettingKeyRow setting={readOnlyChoice} onSaved={() => {}} maskCategory={MaskCategory.SensitiveInputs} />,
    );
    expect(isInsideMaskedElement(container.querySelector('.stg-readonly-value')!, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(container.querySelector('.srow-label')!, MaskMode.Masked)).toBe(false);
  });

  it('rejects maskCategory at compile time when a non-text editable setting kind is known statically', () => {
    const staticBoolean = {
      key: 'push.autoPublishIntent',
      kind: LocalSettingKind.Boolean,
      value: true,
      effective: true,
      editable: true as const,
      inPeasantConfig: true,
    };
    const staticChoice = {
      key: 'display.theme',
      kind: LocalSettingKind.Choice,
      value: 'dark',
      effective: 'dark',
      options: ['dark', 'light'],
      editable: true as const,
      inPeasantConfig: true,
    };
    const inferredBoolean = {
      key: 'push.autoPublishIntent',
      kind: LocalSettingKind.Boolean,
      value: true,
      effective: true,
      editable: true,
      inPeasantConfig: true,
    };
    const inferredChoice = {
      key: 'display.theme',
      kind: LocalSettingKind.Choice,
      value: 'dark',
      effective: 'dark',
      options: ['dark', 'light'],
      editable: true,
      inPeasantConfig: true,
    };
    const _booleanElement = (
      <SettingKeyRow
        setting={staticBoolean}
        onSaved={() => {}}
        // @ts-expect-error maskCategory is disallowed when setting is statically editable Boolean
        maskCategory={MaskCategory.SensitiveInputs}
      />
    );
    const _choiceElement = (
      <SettingKeyRow
        setting={staticChoice}
        onSaved={() => {}}
        // @ts-expect-error maskCategory is disallowed when setting is statically editable Choice
        maskCategory={MaskCategory.SensitiveInputs}
      />
    );
    const _inferredBooleanElement = (
      <SettingKeyRow
        setting={inferredBoolean}
        onSaved={() => {}}
        // @ts-expect-error maskCategory is disallowed when Boolean editable is widened without as const
        maskCategory={MaskCategory.SensitiveInputs}
      />
    );
    const _inferredChoiceElement = (
      <SettingKeyRow
        setting={inferredChoice}
        onSaved={() => {}}
        // @ts-expect-error maskCategory is disallowed when Choice editable is widened without as const
        maskCategory={MaskCategory.SensitiveInputs}
      />
    );
    expect(_booleanElement).toBeTruthy();
    expect(_choiceElement).toBeTruthy();
    expect(_inferredBooleanElement).toBeTruthy();
    expect(_inferredChoiceElement).toBeTruthy();
  });
});

describe('the row for the files an agent loads', () => {
  it.each(loadLoadedFilesRowCases().map((testCase) => [testCase.name, testCase] as const))('%s', async (_name, testCase) => {
    const settings = loadSettingsResponse();
    const served = new Map(settings.settings.map((setting) => [setting.key, setting]));
    for (const [key, value] of Object.entries({ 'push.instructionFiles': testCase.before.instructions, 'push.memoryFiles': testCase.before.memory })) {
      Object.assign(served.get(key)!, { value: value === '' ? null : value, effective: value });
    }
    mountServer({ settings });
    serve('PATCH', SETTINGS_PATH, (body) => {
      const { key, value } = body as { key: string; value: string };
      return key === testCase.refuses ? answer(400, { key, error: 'config.yaml could not be written.' }) : answer(200, { ...served.get(key)!, value, effective: value });
    });
    const onReviewStale = vi.fn();
    render(<SettingsPageClient section="redaction" onReviewStale={onReviewStale} />);
    const row = await waitFor(() => rowOf('push.instructionFiles'));
    expect(rowOf('push.memoryFiles')).toBe(row);
    const menu = within(row).getByRole<HTMLSelectElement>('combobox', { name: LOADED_FILES_COPY.label });
    const choices = () => within(menu).getAllByRole<HTMLOptionElement>('option');
    expect(choices().filter((option) => !option.disabled).map((option) => option.textContent)).toEqual(['ask me each time', 'always include', 'always leave out']);
    if (testCase.choose !== null) fireEvent.change(menu, { target: { value: choices().find((option) => option.textContent === testCase.choose)!.value } });

    await waitFor(() => {
      expect(row.getAttribute('data-status')).toBe(testCase.status);
      expect(menu.selectedOptions[0]).toHaveTextContent(testCase.shown);
    });
    expect(row.querySelector('.srow-help')).toHaveTextContent(testCase.help);
    expect(mutations().map((call) => call.body)).toEqual(testCase.saves);
    expect(within(row).queryByRole('alert')?.textContent ?? null).toBe(testCase.refuses === null ? null : 'config.yaml could not be written.');
    // An earlier review is stale once something was saved.
    expect(onReviewStale.mock.calls.length > 0).toBe(testCase.saves.some((save) => save.key !== testCase.refuses));
  });
});
