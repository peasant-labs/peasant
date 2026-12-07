import { test, expect } from '@playwright/test';
import { existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import { parse } from 'yaml';
import { railProblems } from './lib/kickstart-rail.mjs';

/**
 * The setup journey on the built binary: a fresh computer with seeded agent
 * recordings, a real browser, and every claim read off what the server and the
 * page actually did. The runner (run-kickstart.mjs) builds the binary, seeds the
 * computer, starts the server, and proves the served bundle is this branch's
 * before this file runs; this file drives the page.
 *
 * The cases are one story told in order (a fresh install to a saved setup, then
 * the selection page), so they run serially and share the pages they open.
 */

const fixture = parse(readFileSync(new URL('./testdata/kickstart.yaml', import.meta.url), 'utf8'));
const names = fixture.cases.map((entry) => entry.name);
if (new Set(names).size !== names.length || fixture.requiredNames.some((name) => !names.includes(name)) || names.some((name) => !fixture.requiredNames.includes(name))) {
  throw new Error('The setup journey catalogue must be exactly its required names');
}

const artifacts = process.env.KICKSTART_ARTIFACTS;
const configPath = process.env.KICKSTART_CONFIG_PATH;
const home = process.env.KICKSTART_HOME;
const root = dirname(home);
const seeded = JSON.parse(readFileSync(process.env.KICKSTART_SEEDED, 'utf8'));
const chosenSessions = seeded.filter((entry) => entry.repository === fixture.chosen.repository && entry.branch === fixture.chosen.branch);
const chosenIds = new Set(chosenSessions.map((entry) => entry.sessionId));
const chosenTitles = chosenSessions.map((entry) => entry.prompt).sort();
const ledger = fixture.recordings.repositories.find((repo) => repo.name === fixture.chosen.repository);
const ledgerLabel = new URL(ledger.remote).pathname.replace(/^\//, '').replace(/\.git$/, '');
const taxReport = seeded.find((entry) => entry.name === fixture.selectionPage.session);
const marketing = seeded.find((entry) => entry.name === 'hero-copy');
const stray = seeded.find((entry) => entry.name === fixture.branchChoice.recordedElsewhere);
const marketingRepo = fixture.recordings.repositories.find((repo) => repo.name === fixture.branchChoice.repository);
const marketingLabel = new URL(marketingRepo.remote).pathname.replace(/^\//, '').replace(/\.git$/, '');

const theme = () => test.info().project.metadata.theme;
const API = '/api/v1/kickstart';
const PATCH_METHOD = 'PATCH';
const labels = fixture.labels;

// ── shared state: the pages of one browser, and what they saw ───────────────
let context;
let pageA;
let pageB;
const shots = [];
const probes = [];
const consoleErrors = [];
const failedResponses = [];
const frames = [];
const requests = [];
const writesSince = (index = 0) => requests.slice(index).filter((entry) => entry.method !== 'GET');
const walked = [];
let offerSeen = null;
let ingestCounts = null;
// What the finish panel shows once "import now" has run an import after the first
// one ended, and the ingest states the first tab was pushed for that run.
let importNowCounts = null;
let importNowStates = null;
let importedAfterSetup = null;
const laterImports = {};
// The selection the setup saved, as the file holds it, kept in the evidence.
let savedSelection = null;
// The project each session was listed under in the tree the person chose from,
// read from the server's own tree, and what the store holds for each import.
const treeProjectOf = new Map();
let storedRemotes = null;

function watch(page, label) {
  page.on('console', (message) => {
    // The browser logs every non-2xx response as a console error with no URL;
    // those are accounted for one by one in failedResponses below.
    if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) consoleErrors.push(`${label}: ${message.text()}`);
  });
  page.on('response', (response) => {
    if (response.status() >= 400) failedResponses.push({ tab: label, status: response.status(), method: response.request().method(), path: new URL(response.url()).pathname });
  });
  page.on('pageerror', (error) => consoleErrors.push(`${label} pageerror: ${error.message}`));
  page.on('request', (request) => {
    const entry = { tab: label, method: request.method(), path: new URL(request.url()).pathname };
    // Which scope a page asked a session for says which page opened it.
    if (entry.method === PATCH_METHOD && entry.path.startsWith(`${API}/sessions/`)) entry.answer = request.postDataJSON();
    if (entry.method === 'POST' && entry.path === `${API}/sessions`) {
      try { entry.scope = JSON.parse(request.postData() ?? '{}').scope; } catch { entry.scope = null; }
    }
    requests.push(entry);
  });
  page.on('websocket', (socket) => socket.on('framereceived', (event) => {
    if (typeof event.payload !== 'string') return;
    let message;
    try { message = JSON.parse(event.payload); } catch { return; }
    if (message.type !== 'kickstart' || !message.data) return;
    const { kind, sessionId, revision, reason, scan, ingest } = message.data;
    frames.push({ tab: label, kind, sessionId, revision, reason, scan, ingest });
  }));
}

async function openPage(label, url) {
  const page = await context.newPage();
  watch(page, label);
  await page.goto(url);
  return page;
}

// ── reading the page ────────────────────────────────────────────────────────
const title = (page) => page.locator('.swz-body h2.ks-title').first();
const currentRailLabel = (page) => page.locator('.swz-rail [aria-current="step"] .swz-label');
const back = (page) => page.getByRole('button', { name: 'back', exact: true });
const next = (page) => page.getByRole('button', { name: 'continue', exact: true });
const save = (page) => page.getByRole('button', { name: 'save and import' });
const autoHarvest = (page) => page.getByRole('checkbox', { name: labels.autoHarvest, exact: true });
const welcome = fixture.welcome;

async function stepOf(page) {
  const text = await page.locator('.swz-count .swz-sr-only').first().textContent();
  const match = /step (\d+) of (\d+)/.exec(text ?? '');
  if (!match) throw new Error(`the step counter reads ${JSON.stringify(text)}, not "step N of M"`);
  return { index: Number(match[1]), total: Number(match[2]) };
}

/** Record each stop the person is shown, once, in order. */
async function seen(page) {
  const text = (await title(page).textContent())?.trim() ?? '';
  if (walked.at(-1) !== text) walked.push(text);
  return text;
}

/** Continue to the named stop. Only the first tab's walk is the one that is compared with the server's list. */
async function advance(page, expectedTitle) {
  await next(page).click();
  await expect(title(page)).toHaveText(expectedTitle);
  if (page === pageA) await seen(page);
}

async function snapshot(request) {
  const status = await (await request.get(`${API}/status`)).json();
  if (!status.activeSessionId) throw new Error('the server reports no open wizard session');
  const response = await request.get(`${API}/sessions/${status.activeSessionId}`);
  expect(response.ok(), await response.text()).toBe(true);
  return { id: status.activeSessionId, view: await response.json() };
}

const visibleStops = (view) => view.stops.filter((stop) => stop.visible);
const browserStepCount = (view) => visibleStops(view).filter((stop) => !['auto-publish', 'auto-ingest'].includes(stop.key)).length + 1;

async function storedTitles(request) {
  const response = await request.get('/api/v1/sync/sessions');
  expect(response.ok()).toBe(true);
  return (await response.json()).items.map((item) => item.title).sort();
}

const readConfig = () => parse(readFileSync(configPath, 'utf8'));

/**
 * What the finish panel says the import did, once it has ended: the sessions
 * the store did not have (new) and the ones it had and re-read (updated).
 */
async function finishCounts(page) {
  await expect(page.getByText('import finished')).toBeVisible();
  const text = await page.locator('.ks-finish .ks-counts').first().textContent();
  const counts = /(\d+) new,\s*(\d+) updated/.exec(text ?? '');
  expect(counts, `the finish panel counts the import (reads ${JSON.stringify(text)})`).not.toBeNull();
  return { new: Number(counts[1]), updated: Number(counts[2]) };
}

/**
 * Open a page the first-run redirect must leave where it is, and show that it
 * did. A redirect is ordered by one read of the status route, so the wake source
 * is the page's own network going quiet after it loaded: a read that started
 * with the page has answered by then, and a redirect it ordered has happened.
 */
async function opensInPlace(page, path) {
  await page.goto(path, { waitUntil: 'networkidle', timeout: 20000 });
  expect(new URL(page.url()).pathname, `${path} is not redirected`).toBe(path);
}

// ── the tree ────────────────────────────────────────────────────────────────
const projectOf = (page, label) => page.locator('li.st-node[data-kind="project"]', { hasText: label });
const project = (page) => projectOf(page, ledgerLabel);
const branch = (page, name) => project(page).locator('li.st-node[data-kind="branch"]').filter({ has: page.getByRole('checkbox', { name, exact: true }) }).last();
const row = (page, name) => page.getByRole('checkbox', { name, exact: false });
const checked = (locator) => locator.getAttribute('aria-checked');

// ── evidence ────────────────────────────────────────────────────────────────
/**
 * What the page computed, not what the stylesheet says: the font stack of every
 * element that draws text, and the corner radius of every drawn element, on the
 * setup page's own surface. A radio's circle is its meaning, so a radio input
 * is the one exemption.
 */
async function probe(page) {
  return page.evaluate(() => {
    const family = /^"?atkinsonHyperlegible(Mono)?"?(,|$)/i;
    const corners = ['borderTopLeftRadius', 'borderTopRightRadius', 'borderBottomLeftRadius', 'borderBottomRightRadius'];
    const surface = document.querySelector('.wizard-page');
    const offenders = { font: [], radius: [] };
    let textElements = 0;
    let drawn = 0;
    const describe = (element) => `${element.tagName.toLowerCase()}${element.className && typeof element.className === 'string' ? `.${element.className.trim().split(/\s+/).join('.')}` : ''}`;
    for (const element of surface ? surface.querySelectorAll('*') : []) {
      const style = getComputedStyle(element);
      if (style.display === 'none' || style.visibility === 'hidden') continue;
      drawn += 1;
      if ([...element.childNodes].some((node) => node.nodeType === 3 && node.textContent.trim())) {
        textElements += 1;
        if (!family.test(style.fontFamily)) offenders.font.push(`${describe(element)}: ${style.fontFamily}`);
      }
      if (corners.some((corner) => parseFloat(style[corner]) > 0) && !element.matches('input[type=radio]')) {
        offenders.radius.push(`${describe(element)}: ${corners.map((corner) => style[corner]).join(' ')}`);
      }
    }
    const tabular = [...document.querySelectorAll('.ks-num')].filter((element) => !getComputedStyle(element).fontVariantNumeric.includes('tabular-nums')).map(describe);
    // The step rail: where each label and its text were laid out, against the frame they sit in.
    // The frame decides whether the rail shows its labels (a rail too narrow for them keeps them
    // in the accessible name and draws the numbers), so a rail is labelled when any label is drawn.
    const frame = document.querySelector('.wizard-host');
    const frameBox = frame ? frame.getBoundingClientRect() : null;
    const railLabels = [...(frame ? frame.querySelectorAll('.swz-rail .swz-label') : [])].map((element) => {
      const box = element.getBoundingClientRect();
      const range = document.createRange();
      range.selectNodeContents(element);
      const text = range.getBoundingClientRect();
      const style = getComputedStyle(element);
      return {
        text: element.textContent.trim(),
        place: (/swz-label--(\w+)/.exec(element.className) ?? [])[1] ?? '',
        left: box.left, right: box.right, textLeft: text.left, textRight: text.right,
        visible: box.width > 0 && box.height > 0 && style.visibility !== 'hidden' && style.display !== 'none',
      };
    });
    const rail = {
      labelled: railLabels.some((label) => label.visible),
      frame: frameBox ? { left: frameBox.left, right: frameBox.right } : { left: 0, right: 0 },
      viewportWidth: document.documentElement.clientWidth,
      labels: railLabels,
    };
    return {
      theme: document.documentElement.getAttribute('data-theme'),
      body: getComputedStyle(document.body).fontFamily,
      loadedFaces: [...new Set([...document.fonts].filter((face) => face.status === 'loaded' && /atkinson/i.test(face.family)).map((face) => face.family))],
      surface: !!surface,
      drawn,
      textElements,
      offenders,
      tabularOffenders: tabular,
      rail,
    };
  });
}

async function shoot(page, name) {
  const path = join(artifacts, `${theme()}-${name}.png`);
  await page.screenshot({ path, animations: 'disabled' });
  shots.push({ name, path });
  probes.push({ name, ...(await probe(page)) });
}

async function shootNarrow(page, name, control) {
  const desktop = page.viewportSize();
  await page.setViewportSize(welcome.narrowViewport);
  try {
    await expect(title(page)).toBeInViewport();
    await expect(next(page)).toBeInViewport();
    if (control) await expect(control).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(welcome.narrowViewport.width);
    await shoot(page, name);
  } finally {
    await page.setViewportSize(desktop);
  }
}

test.describe.configure({ mode: 'serial' });

test.beforeAll(async ({ browser }) => {
  context = await browser.newContext({ viewport: test.info().project.use.viewport, reducedMotion: 'reduce' });
  await context.addInitScript((value) => localStorage.setItem('peasant-theme', value), theme());
});

test.afterAll(async () => {
  writeFileSync(join(artifacts, `${theme()}-evidence.json`), JSON.stringify({
    theme: theme(), shots, probes, consoleErrors, failedResponses, walked, offerSeen, ingestCounts, importNowCounts, importNowStates, laterImports, importedAfterSetup, savedSelection, storedRemotes,
    frames: frames.map(({ tab, kind, revision, reason, scan, ingest }) => ({ tab, kind, revision, reason, scan, ingest })),
    requests: requests.filter((entry) => entry.path.startsWith('/api/')).map((entry) => `${entry.tab} ${entry.method} ${entry.path}${entry.scope === undefined ? '' : ` (scope ${entry.scope})`}`),
  }, null, 2));
  await context?.close();
});

// ── the cases ───────────────────────────────────────────────────────────────

test('fresh-install-redirects-to-setup', async () => {
  pageA = await context.newPage();
  watch(pageA, 'A');
  const status = await (await pageA.request.get(`${API}/status`)).json();
  expect(status.configured, 'a fresh computer has no saved setup').toBe(false);
  expect(existsSync(configPath), 'no config.yaml exists before setup').toBe(false);

  // A top-level page sends a fresh install to setup.
  await pageA.goto('/settings/');
  await expect(pageA).toHaveURL(/\/kickstart\/?$/);
  // So does the standalone selection page, and it starts nothing on the way: its
  // body waits for the status answer, so no selection session is opened. The
  // setup page the redirect lands on opens its own (full) session.
  const beforeSelection = requests.length;
  await pageA.goto('/selection/');
  await expect(pageA).toHaveURL(/\/kickstart\/?$/);
  await expect(title(pageA)).toHaveText(welcome.title);
  const opened = requests.slice(beforeSelection)
    .filter((entry) => entry.tab === 'A' && entry.method === 'POST' && entry.path === `${API}/sessions`)
    .map((entry) => entry.scope);
  expect(opened, 'the setup page opened its own session').toContain('full');
  expect(opened, 'the selection page opened no session before setup was saved').not.toContain('selection');
  // The pages that are never redirected stay where they are.
  await opensInPlace(pageA, '/share/');
  // Deep links into recorded work are honoured: a project's page and a transcript.
  const hash = 'a'.repeat(64);
  for (const deepLink of [`/sessions/${hash}/`, `/projects/${hash}/not-recorded/`]) await opensInPlace(pageA, deepLink);
  await pageA.goto('/');
  await expect(pageA).toHaveURL(/\/kickstart\/?$/);

  await expect(pageA.getByRole('heading', { level: 1, name: 'set up peasant' })).toBeVisible();
  await expect(title(pageA)).toHaveText(welcome.title);
  await seen(pageA);
  await expect.poll(async () => (await snapshot(pageA.request)).view.scan.state, 'discovery completes while Welcome is open').toBe('done');
  const { id, view } = await snapshot(pageA.request);
  const total = browserStepCount(view);
  await expect.poll(() => stepOf(pageA)).toEqual({ index: 1, total });
  await expect.poll(() => frames.some((frame) => frame.tab === 'A' && frame.kind === 'session' && frame.sessionId === id), 'the topic sends the session snapshot on subscribe').toBe(true);
  const docs = pageA.getByRole('link', { name: welcome.docsLabel });
  await expect(docs).toHaveAttribute('href', welcome.docsHref);
  await expect(docs).toHaveAttribute('target', '_blank');
  await expect(pageA.locator('.ks-welcome')).not.toHaveText(/[A-Z]/);
  await expect(back(pageA)).toBeDisabled();
  await shoot(pageA, '00-welcome');

  const desktop = pageA.viewportSize();
  await pageA.setViewportSize(welcome.narrowViewport);
  await expect(title(pageA)).toBeInViewport();
  await expect(docs).toBeInViewport();
  const glossary = pageA.getByRole('list', { name: welcome.glossaryLabel });
  await expect(glossary).toHaveCSS('list-style-type', 'decimal');
  await expect(glossary.locator('li > strong')).toHaveText(welcome.terms);
  await expect(glossary.getByRole('listitem').last()).toBeInViewport({ ratio: 1 });
  await expect(next(pageA)).toBeInViewport({ ratio: 1 });
  expect(await pageA.evaluate(() => document.documentElement.scrollWidth)).toBe(welcome.narrowViewport.width);
  await shoot(pageA, '00-welcome-narrow');
  await pageA.setViewportSize(desktop);

  const beforeNavigation = requests.length;
  await next(pageA).click();
  await expect(title(pageA)).toHaveText('peasant online');
  expect(await stepOf(pageA)).toEqual({ index: 2, total });
  await back(pageA).click();
  await expect(title(pageA)).toHaveText(welcome.title);
  await advance(pageA, 'peasant online');
  expect((await snapshot(pageA.request)).id).toBe(id);
  expect(writesSince(beforeNavigation).filter((entry) => entry.path.startsWith('/api/'))).toEqual([]);
  expect(existsSync(configPath)).toBe(false);
  await shoot(pageA, '01-sign-in');
});

test('settings-before-selection', async () => {
  await pageA.getByRole('button', { name: labels.skipSignIn, exact: true }).click();
  await expect(title(pageA)).toHaveText('publication');
  await seen(pageA);
  await expect(pageA.getByRole('radiogroup', { name: labels.publicationPreference })).toBeVisible();
  const automatic = pageA.getByRole('radiogroup', { name: labels.automaticPublication });
  await expect(automatic).toBeVisible();
  await expect(pageA.locator('.swz-rail').getByRole('button', { name: /auto-publish/ })).toHaveCount(0);
  for (const [choice, description] of Object.entries(fixture.publicationDescriptions)) {
    const radio = pageA.getByRole('radio', { name: labels[choice], exact: true });
    await expect(radio).toHaveAccessibleDescription(description);
  }
  await shoot(pageA, '01-publication');
  await shootNarrow(pageA, '01-publication-narrow', automatic);

  const publishLater = pageA.getByRole('radio', { name: labels.publishLater });
  const keepLocal = pageA.getByRole('radio', { name: labels.keepLocal });
  const mark = requests.length;
  await automatic.getByRole('radio', { name: labels.autoPublishYes, exact: true }).click();
  await expect(publishLater).toBeChecked();
  await keepLocal.click();
  await expect(automatic.getByRole('radio', { name: labels.autoPublishNo })).toBeChecked();
  expect(writesSince(mark).map((entry) => entry.answer?.values)).toEqual([
    { 'publication-preference': 'share-later', 'publish-automatically': 'true' },
    { 'publication-preference': '', 'publish-automatically': 'false' },
  ]);
  await publishLater.click();
  await expect(publishLater).toBeChecked();
  await advance(pageA, labels.redactionStep);
  await expect(currentRailLabel(pageA)).toHaveText(labels.redactionStep);
  const example = pageA.getByRole('list', { name: 'example for redaction level' });
  await expect(example).toBeVisible();
  const lines = await example.getByRole('listitem').allTextContents();
  expect(lines.length, 'the example shows a before and an after').toBeGreaterThanOrEqual(2);
  expect(new Set(lines.map((line) => line.trim())).size, 'the lines differ').toBeGreaterThan(1);
  await shoot(pageA, '05-redaction');
  await shootNarrow(pageA, '05-redaction-narrow');

  await advance(pageA, labels.licenseStep);
  await pageA.getByRole('radio', { name: 'CC0-1.0' }).click();
  await expect(pageA.getByRole('radio', { name: 'CC0-1.0' })).toBeChecked();

  // Continuing from the license opens the server's optional sign-in prompt.
  const before = await snapshot(pageA.request);
  expect(before.view.connect.offered).toBe(true);
  expect(before.view.connect.afterStop).toBe('license');
  await expect(pageA.getByText(before.view.connect.prompt)).toHaveCount(0);
  await next(pageA).click();
  await expect(title(pageA)).toHaveText(before.view.connect.prompt);
  offerSeen = before.view.connect.prompt;
  await seen(pageA);
  await expect(pageA.getByRole('button', { name: labels.confirmSignIn, exact: true })).toBeVisible();
  await expect(next(pageA), 'the offer has its own answers, not continue').toHaveCount(0);
  await shoot(pageA, '06-offer');
  await pageA.getByRole('button', { name: labels.skipSignIn, exact: true }).click();
  await expect(title(pageA)).toHaveText('claude retention');
  await seen(pageA);
  const beforeSelection = requests.length;
  await advance(pageA, labels.importStep);
  await back(pageA).click();
  await expect(title(pageA)).toHaveText('claude retention');
  await advance(pageA, labels.importStep);
  await expect(currentRailLabel(pageA)).toHaveText(labels.importStep);
  expect(writesSince(beforeSelection)).toEqual([]);
  expect(existsSync(configPath)).toBe(false);
  expect(existsSync(join(home, '.claude', 'settings.json'))).toBe(false);
});

test('scan-progress-and-tree-selection', async () => {
  // The first scan started when the page opened. Rescan, and watch it advance.
  const total = seeded.length;
  await expect(pageA.locator('.ks-counts', { hasText: `${total} sessions found` })).toBeVisible();
  await expect(branch(pageA, 'main')).toBeVisible();
  await pageA.evaluate(() => {
    window.__ks = { values: [] };
    const read = () => {
      const bar = document.querySelector('[role="progressbar"][aria-label="scan progress"]');
      const value = bar?.getAttribute('aria-valuenow');
      if (value !== undefined && value !== null && window.__ks.values.at(-1) !== value) window.__ks.values.push(value);
    };
    new MutationObserver(read).observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['aria-valuenow'] });
  });
  const frameMark = frames.length;
  const requestMark = requests.length;
  await pageA.getByRole('button', { name: 'scan again' }).click();
  const bar = pageA.getByRole('progressbar', { name: 'scan progress' });
  await expect(bar).toBeVisible();
  await shoot(pageA, '02-scan-progress');
  await expect(bar).toBeHidden({ timeout: 30000 });
  await expect(pageA.locator('.ks-counts', { hasText: `${total} sessions found` })).toBeVisible();

  const values = (await pageA.evaluate(() => window.__ks.values)).map(Number);
  expect(values.some((value) => value > 0 && value < 100), `the bar advanced through the scan (saw ${values.join(', ')})`).toBe(true);
  const scans = frames.slice(frameMark).filter((frame) => frame.tab === 'A' && frame.kind === 'scan');
  expect(new Set(scans.filter((frame) => frame.scan.state === 'running' && frame.scan.done > 0).map((frame) => frame.scan.done)).size, 'the server pushed more than one progress tick').toBeGreaterThan(1);
  expect(scans.at(-1).scan.state, 'the last pushed scan state').toBe('done');
  expect(requests.slice(requestMark).filter((entry) => entry.tab === 'A' && entry.method === 'GET' && /\/tree$/.test(entry.path)).length, 'the forest was read again when the scan ended').toBeGreaterThan(0);

  // What the tree lists each session under, from the server's own tree: the
  // project row above its branch row. The stored remote is compared with it later.
  const { id: wizardId } = await snapshot(pageA.request);
  const treeNodes = (await (await pageA.request.get(`${API}/sessions/${wizardId}/tree`)).json()).nodes;
  const nodeById = new Map(treeNodes.map((node) => [node.id, node]));
  for (const node of treeNodes.filter((candidate) => candidate.kind === 'session')) {
    let up = node;
    while (up && up.kind !== 'project') up = nodeById.get(up.parentId);
    if (up) treeProjectOf.set(node.sessionId ?? node.id, up.label);
  }
  for (const entry of seeded) expect(treeProjectOf.has(entry.sessionId), `the tree lists ${entry.name} under a project`).toBe(true);

  // Nothing is chosen yet, and the tree is the server's, not the page's.
  await expect(pageA.locator('.ks-counts', { hasText: '0 chosen' })).toBeVisible();
  await branch(pageA, 'main').scrollIntoViewIfNeeded();
  await project(pageA).getByRole('checkbox', { name: 'main', exact: true }).click();
  await expect(pageA.locator('.ks-counts', { hasText: `${chosenSessions.length} chosen` })).toBeVisible();
  await expect(project(pageA).first().getByRole('checkbox').first()).toHaveAttribute('aria-checked', 'mixed');
  await expect(project(pageA).getByRole('checkbox', { name: 'main', exact: true })).toHaveAttribute('aria-checked', 'true');
  for (const entry of chosenSessions) await expect(row(pageA, entry.prompt)).toBeChecked();
  await expect(row(pageA, taxReport.prompt), 'a session on another branch is not chosen').not.toBeChecked();
  await expect(row(pageA, marketing.prompt), 'a session of another project is not chosen').not.toBeChecked();

  // The server offers the checkbox, and the browser counts it with selection.
  const { view } = await snapshot(pageA.request);
  expect((await stepOf(pageA)).total).toBe(browserStepCount(view));
  expect(visibleStops(view).map((stop) => stop.key), 'the auto-ingest stop is in the server list').toContain('auto-ingest');
  await expect(pageA.locator('.ks-title + .ks-field').getByRole('checkbox', { name: labels.autoHarvest })).toBeChecked();
  await expect(pageA.locator('.swz-rail').getByRole('button', { name: /auto-(harvest|ingest) new branches/ })).toHaveCount(0);

  // A row's preview is the server's reading of the real transcript.
  await row(pageA, chosenSessions[0].prompt).focus();
  await expect(pageA.locator('.ks-preview')).toContainText(chosenSessions[0].prompt);
  await shoot(pageA, '03-selection-tree');
  await shootNarrow(pageA, '03-selection-tree-narrow', autoHarvest(pageA));
});

test('second-tab-converges-without-reload', async () => {
  pageB = await openPage('B', '/kickstart/');
  await expect(title(pageB)).toHaveText(welcome.title);
  const navigations = { count: 0 };
  pageB.on('framenavigated', () => { navigations.count += 1; });
  await pageB.evaluate(() => { window.__tab = 'tab-b'; });
  const sameSession = await Promise.all([pageA.request, pageB.request].map(async (request) => (await snapshot(request)).id));
  expect(new Set(sameSession).size, 'two tabs of the wizard share one session').toBe(1);

  // B opens on the answers A already gave.
  await advance(pageB, 'peasant online');
  await advance(pageB, 'publication');
  await expect(pageB.getByRole('radio', { name: labels.publishLater })).toBeChecked();
  for (const stop of [labels.redactionStep, labels.licenseStep, labels.retentionStep, labels.importStep]) await advance(pageB, stop);
  await expect(pageB.locator('.ks-counts', { hasText: `${chosenSessions.length} chosen` })).toBeVisible();
  await expect(project(pageB).getByRole('checkbox', { name: 'main', exact: true })).toHaveAttribute('aria-checked', 'true');

  // A changes auto-harvest in the picker. B sees the update with no reload.
  await expect(autoHarvest(pageA), 'the server serves the saved default').toBeChecked();
  await expect(autoHarvest(pageB)).toBeChecked();
  await autoHarvest(pageA).click();
  await expect(autoHarvest(pageA)).not.toBeChecked();
  await expect(autoHarvest(pageB), "B shows A's answer").not.toBeChecked();
  expect(await pageB.evaluate(() => window.__tab), 'B was not reloaded').toBe('tab-b');
  expect(navigations.count, 'B did not navigate').toBe(0);
  await shoot(pageB, '04-second-tab');
  await advance(pageA, 'review');
  expect(walked).toEqual(fixture.browserFlow);
  expect((await snapshot(pageA.request)).view.connect.offered).toBe(false);

  expect(requests.filter((entry) => /\/api\/v1\/kickstart\/sessions\/[0-9a-f]+$/.test(entry.path) && entry.method === 'GET'), 'no tab read the snapshot to learn of the other').toEqual([]);
});

test('review-summary-and-collapsed-diff', async () => {
  await expect(title(pageA)).toHaveText('review');
  const summary = pageA.locator('.ks-summary');
  await expect(summary).toContainText('your choices');
  await expect(summary).toContainText('what this does');
  await expect(summary, "the server's own sentence for the answer").toContainText('plan to publish later');
  await expect(summary).toContainText('CC0-1.0');
  await expect(summary.getByText(labels.autoHarvestOff, { exact: true })).toBeVisible();
  const diff = pageA.locator('details.ks-diff');
  await expect(diff).not.toHaveAttribute('open', '');
  await expect(diff.locator(':scope > summary')).toContainText(/exact changes to .*config\.yaml/);
  await expect(diff.locator(':scope > summary')).toContainText(/\+\d+\s*[−-]0/);
  // Summary first, then the collapsed diff.
  expect(await pageA.evaluate(() => {
    const first = document.querySelector('.ks-summary');
    const second = document.querySelector('details.ks-diff');
    return !!(first.compareDocumentPosition(second) & Node.DOCUMENT_POSITION_FOLLOWING);
  })).toBe(true);
  await diff.locator(':scope > summary').click();
  await expect(diff).toHaveAttribute('open', '');
  for (const text of ['selection', 'autoIngestNewBranches', 'CC0-1.0', ledger.remote, chosenSessions[0].cwd]) await expect(diff).toContainText(text);
  await shoot(pageA, '07-review-diff');
});

test('concurrent-change-offers-mine-or-theirs', async () => {
  // Someone edits an answered field in the saved file while the wizard is open.
  const theirs = 'push:\n  license: CC-BY-4.0\n';
  mkdirSync(dirname(configPath), { recursive: true });
  writeFileSync(configPath, theirs);

  await save(pageA).click();
  await expect(pageA.getByRole('alert').filter({ hasText: 'nothing was saved' })).toBeVisible();
  const rows = pageA.locator('.ks-conflict');
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText('CC0-1.0');
  await expect(rows.first()).toContainText('CC-BY-4.0');
  expect(readFileSync(configPath, 'utf8'), 'a refused save writes nothing').toBe(theirs);
  await expect(pageA.getByRole('heading', { name: 'your setup is saved' })).toHaveCount(0);
  await shoot(pageA, '08-review-conflict');

  // B was not asked; it is shown the same rows when it reaches the review.
  while (await next(pageB).count()) await next(pageB).click();
  await expect(title(pageB)).toHaveText('review');
  await expect(pageB.locator('.ks-conflict')).toHaveCount(1);

  // The choice is the person's: take the saved value.
  await pageA.getByRole('button', { name: /^take theirs for/ }).click();
  await expect(pageA.locator('.ks-conflict')).toHaveCount(0);
  await expect(pageB.locator('.ks-conflict'), 'the settled row leaves every tab').toHaveCount(0);
  expect(readFileSync(configPath, 'utf8'), 'choosing writes nothing either').toBe(theirs);
});

test('save-finish-and-ingest-end', async () => {
  await save(pageA).click();
  const saved = (page) => page.getByRole('heading', { name: 'your setup is saved' });
  await expect(saved(pageA)).toBeVisible();
  await expect(saved(pageB), 'the other tab moves to the finish with no reload').toBeVisible();
  await expect(currentRailLabel(pageA)).toHaveText(labels.harvestStep);
  await expect(pageA.locator('.ks-finish code')).toHaveText(configPath);
  await expect(pageA.getByText('nothing was published and no hook was installed')).toBeVisible();

  // The import reports its end: idle with counts, never a stream of ticks.
  ingestCounts = await finishCounts(pageA);
  // Every chosen session is new to a fresh store, and nothing is updated. A panel
  // that reports 0 new after the sessions were stored is wrong, not a count.
  expect(ingestCounts, 'the import brought in exactly the chosen sessions').toEqual({ new: fixture.chosen.imported, updated: 0 });
  const ingests = frames.filter((frame) => frame.tab === 'A' && frame.kind === 'ingest');
  expect(frames.findIndex((frame) => frame.tab === 'A' && frame.kind === 'closed' && frame.reason === 'committed')).toBeLessThan(frames.indexOf(ingests[0]));
  expect(ingests.filter((frame) => frame.ingest.state === 'idle'), 'one end event').toHaveLength(1);
  expect(ingests.at(-1).ingest.state).toBe('idle');
  expect(ingests.at(-1).ingest.new).toBe(ingestCounts.new);
  expect(ingests.at(-1).ingest.updated).toBe(ingestCounts.updated);
  expect(frames.filter((frame) => frame.tab === 'A' && frame.kind === 'closed').map((frame) => frame.reason)).toEqual(['committed']);
  await expect(pageA.getByRole('button', { name: 'import now' })).toBeEnabled();

  // The store holds exactly the sessions that were chosen.
  const stored = await storedTitles(pageA.request);
  expect(stored, 'only the chosen sessions were imported').toEqual(chosenTitles);
  await shoot(pageA, '09-finish');

  // "import now" after the first import ended. The panel has to leave the first
  // import's counts for the second run's: the server pushes the run's start and its
  // end to the saved session, so the page is never left waiting for an end that is
  // not pushed. Every chosen session is stored already, so the second run brings in
  // none and updates none, and its counts differ from the first run's.
  expect(fixture.chosen.imported, 'the first import brought sessions in, so the second run\'s counts differ from it').toBeGreaterThan(0);
  const pushedBefore = frames.filter((frame) => frame.tab === 'A' && frame.kind === 'ingest').length;
  await pageA.getByRole('button', { name: 'import now' }).click();
  await expect(pageA.locator('.ks-finish .ks-counts').first(), 'the panel shows the end of the second import, with its counts').toHaveText(/^\s*0 new,\s*0 updated\s*$/);
  await expect(pageA.getByText('import finished')).toBeVisible();
  await expect(pageA.getByText('reading your selected sessions'), 'the spinner is gone').toHaveCount(0);
  await expect(pageA.getByRole('button', { name: 'import now' })).toBeEnabled();
  importNowCounts = await finishCounts(pageA);
  importNowStates = frames.filter((frame) => frame.tab === 'A' && frame.kind === 'ingest').slice(pushedBefore).map((frame) => frame.ingest.state);
  expect(importNowStates, 'the server pushed the second import\'s start and then its end').toEqual(['running', 'idle']);
  expect(importNowCounts, 'nothing new came in').toEqual({ new: 0, updated: 0 });
  expect(await storedTitles(pageA.request), 'and the store holds the same sessions').toEqual(chosenTitles);

  // The finish only offers: the settings section it names is a real one.
  const link = pageA.getByRole('link', { name: 'choose automatic publishing rules' });
  // The app serves directory-style pages, so the link carries the trailing slash.
  const target = new URL(await link.getAttribute('href'), 'http://app.invalid');
  expect(target.pathname.replace(/\/$/, '')).toBe('/settings');
  expect(target.searchParams.get('section')).toBe('automatic-publishing');
  await link.click();
  await expect(pageA).toHaveURL(/\/settings\/?\?section=automatic-publishing/);
  await expect(pageA.getByRole('heading', { name: 'automatic publishing' }).first()).toBeVisible();

  // Setup is saved, so no page redirects again. The top-level page reads the
  // status route when it loads; the redirect is decided by that answer, so the
  // answer is awaited and the network is let go quiet before the address is read.
  const statusRead = pageA.waitForResponse((response) => new URL(response.url()).pathname === `${API}/status`, { timeout: 20000 });
  await pageA.goto('/', { waitUntil: 'networkidle', timeout: 20000 });
  expect((await (await statusRead).json()).configured, 'the page was told that setup is saved').toBe(true);
  expect(new URL(pageA.url()).pathname, 'a saved setup is never redirected').toBe('/');
  expect((await (await pageA.request.get(`${API}/status`)).json()).configured).toBe(true);
});

test('config-holds-only-the-chosen-selection', async () => {
  const config = readConfig();
  savedSelection = config.selection;
  expect(config.selection.mode).toBe('selected');
  expect(config.selection.autoIngestNewBranches, 'the answer that was given').toBe(false);
  const projects = config.selection.harnesses['claude-code'].projects;
  expect(projects).toHaveLength(1);
  // The setup draws one rule per checkout. The person chose one branch, so the
  // rule is that branch's: the project, its clone path and that branch, even
  // though it is the only branch in its checkout. A branch recorded there later is
  // admitted only by the new-branch setting, which was answered no. The whole rule
  // is compared, so a missing branch list, a second clone or an extra key fails here.
  expect(projects[0], 'the selection is the chosen branch of its checkout and nothing more').toEqual({
    gitRemote: ledger.remote,
    clonePaths: [...new Set(chosenSessions.map((entry) => entry.cwd))],
    branches: [fixture.chosen.branch],
  });
  const text = JSON.stringify(config.selection);
  for (const other of ['marketing-site', 'filler-', 'tax-report', 'stray']) expect(text, `the selection names nothing of ${other}`).not.toContain(other);
  for (const entry of seeded.filter((candidate) => !chosenIds.has(candidate.sessionId))) expect(text).not.toContain(entry.sessionId);
  // The other answers are what was chosen, and the edit made while the wizard
  // was open survived because the person took it.
  expect(config.push.sharePreference).toBe('share-later');
  expect(config.push.license).toBe('CC-BY-4.0');

  // Nothing else was written: no hook, no rule. The retention stop showed a
  // period and the review promised to apply it, so the save applied exactly that
  // one, which is the terminal's behaviour too.
  expect(existsSync(join(dirname(configPath), 'hooks.yaml')), 'no auto-publish rule was saved').toBe(false);
  const claudeSettings = JSON.parse(readFileSync(join(home, '.claude', 'settings.json'), 'utf8'));
  expect(claudeSettings.cleanupPeriodDays, 'the retention period the review promised was applied').toBe(99999);
  for (const repo of fixture.recordings.repositories) {
    const hooks = join(root, 'repos', repo.name, '.git', 'hooks');
    const installed = existsSync(hooks) ? readdirSync(hooks).filter((name) => !name.endsWith('.sample')) : [];
    expect(installed, `no Git hook was installed in ${repo.name}`).toEqual([]);
  }
  const touched = writesSince().filter((entry) => !entry.path.startsWith(`${API}/`)).map((entry) => `${entry.method} ${entry.path}`);
  // The only write outside the setup's own routes is the finish panel's "import now".
  expect(touched, 'the only writes were setup\'s own').toEqual(['POST /api/v1/sync/ingest']);
  expect(requests.filter((entry) => entry.path.startsWith('/api/') && /\/auto-publish|\/sync\/push|\/sync\/login|\/village\//.test(entry.path)), 'no publish, sign-in or hook route was called').toEqual([]);
});

test('selection-page-saves-only-selection', async () => {
  const before = readConfig();
  const { selection: beforeSelection, ...beforeRest } = before;

  // A wizard is open with an answer that is not saved.
  const pageC = await openPage('C', '/kickstart/?from=settings');
  await expect(pageC.locator('.wizard-page').getByRole('link', { name: 'settings', exact: true }), 'the trail says setup was opened from settings').toBeVisible();
  await expect(title(pageC)).toHaveText(welcome.title);
  await advance(pageC, 'peasant online');
  await pageC.getByRole('button', { name: labels.skipSignIn, exact: true }).click();
  await expect(title(pageC)).toHaveText('publication');
  await expect(pageC.getByRole('radio', { name: labels.publishLater }), 'the saved preference is filled in').toBeChecked();
  await pageC.getByRole('radio', { name: labels.keepLocal }).click();
  await advance(pageC, labels.redactionStep);
  await advance(pageC, labels.licenseStep);
  await expect(pageC.getByRole('radio', { name: 'CC-BY-4.0' }), 'the saved license is filled in').toBeChecked();
  await expect(currentRailLabel(pageC)).toHaveText(labels.licenseStep);
  await expect(pageC.locator('.swz-rail').getByRole('button', { name: labels.retentionStep })).toBeVisible();
  await shoot(pageC, '11-rerun-prefilled');
  await shootNarrow(pageC, '11-rerun-prefilled-narrow');
  await next(pageC).click();
  await expect(title(pageC)).toHaveText(offerSeen);
  await pageC.getByRole('button', { name: labels.skipSignIn, exact: true }).click();
  await expect(title(pageC)).toHaveText('claude retention');
  await advance(pageC, labels.importStep);
  await expect(pageC.locator('.ks-counts', { hasText: `${chosenSessions.length} chosen` }), 're-running setup starts from the saved selection').toBeVisible();
  for (const entry of chosenSessions) await expect(row(pageC, entry.prompt)).toBeChecked();
  await expect(autoHarvest(pageC)).not.toBeChecked();
  const wizard = (await snapshot(pageC.request)).id;

  // The selection page has its own session and its own three stops.
  const pageD = await openPage('D', '/selection/');
  await expect(pageD.getByRole('heading', { level: 1, name: 'choose sessions' })).toBeVisible();
  await expect(title(pageD)).toHaveText('choose sessions to import');
  expect(await stepOf(pageD), 'the selection page has selection, review and ingest').toEqual({ index: 1, total: 3 });
  await expect(autoHarvest(pageD)).toHaveCount(0);
  expect((await snapshot(pageC.request)).id, 'opening the selection page did not replace the wizard session').toBe(wizard);
  await expect(pageD.locator('.ks-counts', { hasText: `${chosenSessions.length} chosen` })).toBeVisible();
  await row(pageD, taxReport.prompt).click();
  await expect(pageD.locator('.ks-counts', { hasText: `${chosenSessions.length + 1} chosen` })).toBeVisible();
  await shoot(pageD, '10-selection-page');
  await advance(pageD, 'review');
  await expect(pageD.locator('.ks-summary')).toContainText('your choices');
  await save(pageD).click();
  await expect(pageD.getByRole('heading', { name: 'your selection is saved' })).toBeVisible();
  await expect(currentRailLabel(pageD)).toHaveText('ingest');
  // The sessions stored already are not counted again: the import brings in the one that was added.
  laterImports.selectionPage = await finishCounts(pageD);
  // The sessions stored already are unchanged on disk, so they are neither new nor updated.
  expect(laterImports.selectionPage, 'the import brought in the session that was added and updated none').toEqual({ new: fixture.selectionPage.imported, updated: 0 });

  // Only the selection changed on disk.
  const after = readConfig();
  const { selection: afterSelection, ...afterRest } = after;
  expect(isDeepStrictEqual(afterRest, beforeRest), 'every key but the selection is as it was').toBe(true);
  expect(isDeepStrictEqual(afterSelection, beforeSelection), 'the selection changed').toBe(false);
  expect(JSON.stringify(afterSelection)).toMatch(new RegExp(`${taxReport.sessionId}|feature/tax-report|${taxReport.cwd}`));
  importedAfterSetup = await storedTitles(pageD.request);
  expect(importedAfterSetup).toEqual([...chosenTitles, taxReport.prompt].sort());

  // The wizard is exactly as it was left: same session, same unsaved answer, still open.
  expect((await snapshot(pageC.request)).id).toBe(wizard);
  await expect(pageC.getByRole('heading', { name: 'your setup is saved' })).toHaveCount(0);
  for (const stop of [labels.retentionStep, labels.licenseStep, labels.redactionStep, 'publication']) {
    await back(pageC).click();
    await expect(title(pageC)).toHaveText(stop);
  }
  await expect(pageC.getByRole('radio', { name: labels.keepLocal }), 'the wizard kept its unsaved answer').toBeChecked();
  expect(readConfig().push.sharePreference, 'and saved nothing').toBe('share-later');
  await Promise.all([pageC.close(), pageD.close()]);
});

test('selection-page-names-the-chosen-branch', async () => {
  // One branch of a project whose clone hosts sessions of two branches: the
  // selection page saves a branch rule, and only that.
  const page = await openPage('E', '/selection/');
  await expect(title(page)).toHaveText('choose sessions to import');
  const marketingProject = projectOf(page, marketingLabel);
  await expect(marketingProject).toBeVisible();
  await expect(page.locator('.ks-counts', { hasText: `${chosenSessions.length + 1} chosen` })).toBeVisible();
  await marketingProject.getByRole('checkbox', { name: fixture.branchChoice.branch, exact: true }).click();
  await expect(row(page, marketing.prompt)).toBeChecked();
  await expect(row(page, stray.prompt), 'a session recorded on another branch is not chosen').not.toBeChecked();
  await expect(page.locator('.ks-counts', { hasText: `${chosenSessions.length + 2} chosen` })).toBeVisible();
  await advance(page, 'review');
  await save(page).click();
  await expect(page.getByRole('heading', { name: 'your selection is saved' })).toBeVisible();
  laterImports.branchChoice = await finishCounts(page);
  expect(laterImports.branchChoice, 'the import brought in the session of the chosen branch and updated none').toEqual({ new: fixture.branchChoice.imported, updated: 0 });

  const projects = readConfig().selection.harnesses['claude-code'].projects;
  const entry = projects.find((candidate) => candidate.gitRemote === marketingRepo.remote);
  expect(entry, 'the selection names the project').toBeDefined();
  expect(entry.branches, 'and only the branch that was chosen').toEqual([fixture.branchChoice.branch]);
  expect(await storedTitles(page.request), 'the chosen branch was imported').toContain(marketing.prompt);
  await page.close();
});

test('import-honours-the-recorded-branch', async () => {
  // The scan, the tree and the import's selection filter place a session on the
  // branch its transcript records. The clone sits on main now, so a session
  // recorded on feature/stray is not imported when only main was chosen, even
  // though main is what git has checked out.
  const stored = await storedTitles(pageA.request);
  expect(stored, `a session recorded on ${stray.branch} was not chosen, so it is not imported`).not.toContain(stray.prompt);
});

test('stored-remote-matches-the-tree', async () => {
  // Every imported session was stored with the remote and the branch it was
  // listed under in the tree the person chose from. The tree's project row, the
  // project the store files the session under, and the remote and branch the
  // store holds for it are read from the server, and the seeded repository is
  // the only place the journey says what they should be.
  const list = (await (await pageA.request.get('/api/v1/sessions')).json()).sessions;
  const stored = [];
  for (const row of list) {
    const detail = await (await pageA.request.get(`/api/v1/sessions/${row.id}`)).json();
    stored.push({ id: row.id, project: row.project, gitRemote: detail.gitRemote, gitBranch: detail.gitBranch });
  }
  const imported = new Set([...chosenIds, taxReport.sessionId, marketing.sessionId]);
  expect(new Set(stored.map((entry) => entry.id)), 'exactly the sessions that were chosen and imported are stored').toEqual(imported);
  storedRemotes = stored.map((entry) => {
    const recorded = seeded.find((candidate) => candidate.sessionId === entry.id);
    return { name: recorded.name, tree: treeProjectOf.get(entry.id), ...entry };
  });
  for (const entry of storedRemotes) {
    const recorded = seeded.find((candidate) => candidate.name === entry.name);
    expect(entry.tree, `${entry.name}: the tree listed it under a project`).toBeTruthy();
    expect(entry.tree, `${entry.name}: the tree's project row names its repository`).toContain(new URL(recorded.remote).pathname.replace(/^\//, '').replace(/\.git$/, ''));
    expect(entry.project, `${entry.name}: the store files it under the project the tree listed it under`).toBe(entry.tree);
    expect(entry.gitRemote, `${entry.name}: the remote it was stored with is its repository's`).toBe(recorded.remote);
    expect(entry.gitBranch, `${entry.name}: the branch it was stored with is the branch it recorded`).toBe(recorded.branch);
  }
});

test('computed-styles-and-themes', async () => {
  const wanted = fixture.screens;
  expect(probes.map((entry) => entry.name).sort(), 'every screen was captured and probed').toEqual([...wanted].sort());
  for (const entry of probes) {
    expect(entry.surface, `${entry.name}: the setup surface was on screen`).toBe(true);
    expect(entry.theme, `${entry.name}: the page is in the ${theme()} theme`).toBe(theme());
    expect(entry.loadedFaces.length, `${entry.name}: an Atkinson face is loaded`).toBeGreaterThan(0);
    expect(entry.body, `${entry.name}: body text is Atkinson`).toMatch(/^"?atkinsonHyperlegible/i);
    expect(entry.textElements, `${entry.name}: text was probed`).toBeGreaterThan(5);
    expect(entry.offenders.font, `${entry.name}: elements whose font is not Atkinson`).toEqual([]);
    expect(entry.offenders.radius, `${entry.name}: elements with a rounded corner`).toEqual([]);
    expect(entry.tabularOffenders, `${entry.name}: counts without tabular numbers`).toEqual([]);
    expect(railProblems(entry.rail), `${entry.name}: the step rail's labels sit inside the frame`).toEqual([]);
  }
  // The rail check must have looked at labels: a rail the frame draws as numbers
  // alone has none to judge, so the screens named in the fixture, every one of
  // them, must have drawn and measured one label per step.
  for (const [name, count] of Object.entries(fixture.railScreens)) {
    const entry = probes.find((candidate) => candidate.name === name);
    expect(entry, `${name} is a captured screen`).toBeDefined();
    expect(entry.rail.labelled, `${name}: the rail shows its labels`).toBe(true);
    expect(entry.rail.labels.map((label) => label.text), `${name}: the rail measured one label per step`).toHaveLength(count);
  }
  expect(consoleErrors, 'no console error or page error in any tab').toEqual([]);
  // Every refused request was one the journey provoked on purpose: the save that
  // found a changed field (409), and the deep links to work that was never recorded.
  const hash = 'a'.repeat(64);
  const refused = failedResponses.map((entry) => `${entry.status} ${entry.method} ${entry.path.replaceAll(hash, '<hash>').replace(/\/sessions\/[0-9a-f]{32}\//, '/sessions/<id>/')}`).sort();
  expect(refused, 'the refused requests are exactly the provoked ones').toEqual(fixture.expectedRefusals.slice().sort());
  await Promise.all([pageA, pageB].map((page) => page?.close()));
});
