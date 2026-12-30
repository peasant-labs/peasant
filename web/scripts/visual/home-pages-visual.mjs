/* Mounted bounded Home on the exact built binary, with deterministic local API
 * dependencies. Never targets a user's server/store. The server-backed handler
 * contract is verified separately by API tests, not by these browser routes.
 */
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join, resolve, dirname, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createHash } from 'node:crypto';
import YAML from 'yaml';
import { ownedServerSandbox } from './lib/owned-server-sandbox.mjs';
import { startOwnedServer } from './lib/owned-server-start.mjs';

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const binary = join(repo, 'peasant');
const out = process.env.CAPTURES || '/tmp/opencode/home-pages-captures';
const port = Number(process.env.PEASANT_ROOT_PORT || 18731);
assert.notEqual(port, 8690, 'Home evidence must never use the user server port');
const origin = `http://localhost:${port}`;
const fixture = YAML.parse(readFileSync(join(repo, 'web/src/app/testdata/home-pages.yaml'), 'utf8'));
const stimulus = fixture.cases.find(row => row.name === 'loaded-refresh-keeps-content-on-failure');
// The recorded teammate identity the synthetic child row carries. The fixture
// states it so the mounted capture and the component fixture cannot disagree
// about which identity the Home row shows.
const teammate = fixture.visual.teammate;
assert.equal(teammate?.evidence, 'native_dynamic_workflow', 'The Home fixture must declare the one recorded spawn evidence kind');

/** The mounted child row's recorded teammate line, as the browser computed it. */
const readTeammateLine = page => page.evaluate(() => {
  const line = document.querySelector('tr:has([data-session-group-child="child-0"]) + tr .home-session-note');
  if (!line) return { present: false };
  const style = getComputedStyle(line);
  const box = line.getBoundingClientRect();
  return {
    present: true,
    text: (line.textContent ?? '').replace(/\s+/g, ' ').trim(),
    fontFamily: style.fontFamily,
    color: style.color,
    opacity: style.opacity,
    width: Math.round(box.width * 100) / 100,
    clientWidth: line.clientWidth,
    scrollWidth: line.scrollWidth,
  };
});

/** The paint alpha a computed CSS colour carries; 1 when it states none. */
function colorAlpha(value) {
  const modern = value.match(/\/\s*([0-9.]+)(%?)\s*\)$/);
  if (modern) return modern[2] ? Number(modern[1]) / 100 : Number(modern[1]);
  if (/^rgba\(/i.test(value)) return Number(value.slice(5, -1).split(',')[3]);
  return 1;
}
const filesBelow = directory => readdirSync(directory, { withFileTypes: true }).flatMap(entry => entry.isDirectory() ? filesBelow(join(directory, entry.name)) : [join(directory, entry.name)]);
const chunks = filesBelow(join(repo, 'web/out/_next/static/chunks')).filter(path => path.endsWith('.js'));
const chunk = chunks.find(path => readFileSync(path, 'utf8').includes('data-home-bounded'));
assert.ok(chunk, 'Rebuild this branch: exported Home marker is absent');
const bytes = readFileSync(binary);
assert.ok(bytes.includes(Buffer.from('data-home-bounded')), 'Rebuild the CLI: embedded Home marker is absent');
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');
// The server's configuration, data, state and cache directories and its HOME are a throwaway root of
// this run, so it never opens the store of the person running the script. Its configuration directory
// starts as an installed dashboard: Home is one of its pages, and an unconfigured computer is sent to setup.
const sandbox = ownedServerSandbox('home-pages-visual');
// It is started only when nothing answers on the port yet, and the wait ends when it answers or has
// exited, so the pages are never driven against a server this run did not start.
const server = await startOwnedServer({ port, portVariable: 'PEASANT_ROOT_PORT', start: () => spawn(binary, ['web', 'start', '--port', String(port), '--foreground', '--no-browser', ...sandbox.args, '--mock-data-store=web'], { cwd: repo, env: sandbox.env, stdio: ['ignore', 'ignore', 'pipe'] }) });
const stopped = new Promise(resolve => (server.exitCode !== null || server.signalCode !== null ? resolve() : server.once('exit', resolve)));
const timeout = AbortSignal.timeout(180_000);
timeout.addEventListener('abort', () => server.kill('SIGKILL'), { once: true });
let browser;
const evidence = [];
try {
  browser = await chromium.launch({ executablePath: process.env.CHROME_PATH, headless: true });
  mkdirSync(out, { recursive: true });
  function row(id, childCount = 0, recorded = undefined) {
    const sync = { id, harness: 'claude-code', projectName: 'fixture-project', projectHash: fixture.visual.projectHash, hostSlug: 'fixture-host', startTime: '2026-10-15T10:00:00Z', durationMs: 60000, totalTokens: 10, turnCount: 2, model: 'fixture', syncStatus: 'new', previouslyPushed: false };
    if (recorded) sync.teammate = { team: recorded.team, name: recorded.name, evidence: recorded.evidence };
    return { sync, publication: { sessionId: id, state: 'unpublished', autoPublish: false, outsideSelection: false }, title: `session ${id}`, preview: '', childCount };
  }
  const roots = Array.from({ length: stimulus.roots }, (_, index) => row(`root-${index}`, index === 0 ? stimulus.children : 0));
  Object.assign(roots.at(-1).sync, fixture.visual.projects[1]);
  const children = Array.from({ length: stimulus.children }, (_, index) => row(`child-${index}`, 0, index === 0 ? teammate : undefined));
  /** Answers the reads home makes: the sessions, the project choices, and nobody signed in. */
  const answerHome = async (route, { reads = [], forbidden = [], failing = () => false } = {}) => {
    const url = new URL(route.request().url());
    if (url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'project-options') return route.fulfill({ json: { projects: fixture.visual.projects } });
    if (url.pathname === '/api/v1/sync/sessions' && url.searchParams.get('view') === 'home') {
      reads.push(url);
      if (failing()) return route.fulfill({ status: 503, json: { error: 'temporary local read failure; retry the session list' } });
      const source = url.searchParams.has('parentSessionId') ? children : roots;
      const page = Number(url.searchParams.get('page') ?? '1');
      const perPage = Number(url.searchParams.get('maxItems') ?? '25');
      const start = (page - 1) * perPage;
      return route.fulfill({ json: {
        items: source.slice(start, start + perPage),
        nextItems: source.slice(start + perPage, start + 2 * perPage),
        page,
        perPage,
        total: source.length,
        revision: '0',
      } });
    }
    if (url.pathname === '/api/v1/sync/auth') return route.fulfill({ json: { authenticated: false } });
    if (url.pathname === '/api/v1/publications') return route.fulfill({ json: { publications: [] } });
    if (['/api/v1/sync/sessions', '/api/v1/projects/summary'].includes(url.pathname)) forbidden.push(url.pathname);
    return route.continue();
  };
  for (const theme of fixture.visual.themes) for (const viewport of fixture.visual.viewports) {
    const page = await browser.newPage({ viewport: { width: viewport.width, height: viewport.height }, reducedMotion: 'reduce' });
    const reads = [];
    const forbidden = [];
    const subscriptions = [];
    let fail = false;
    await page.addInitScript(value => localStorage.setItem('peasant-theme', value), theme);
    page.on('websocket', socket => socket.on('framesent', event => { subscriptions.push(String(event.payload)); }));
    await page.route('**/api/v1/**', route => answerHome(route, { reads, forbidden, failing: () => fail }));
    await page.goto(`${origin}/`, { waitUntil: 'networkidle' });
    await page.getByRole('link', { name: 'session root-0', exact: true }).waitFor();
    assert.equal(reads.length, 1);
    assert.equal(reads[0].searchParams.get('maxItems'), '25');
    // The project choices live in the filters menu.
    await page.getByRole('button', { name: /^filters/ }).click();
    await page.getByRole('menuitemradio', { name: 'unseen-project', exact: true }).waitFor();
    assert.equal(await page.getByRole('menuitemradio', { name: 'unseen-project', exact: true }).count(), 1, 'Project metadata must include off-page projects');
    await page.keyboard.press('Escape');
    assert.deepEqual(forbidden, []);
    assert.ok(!subscriptions.some(frame => /"(?:sessions|quality|trends)"/.test(frame)), `Eager subscription: ${subscriptions}`);
    assert.equal(await page.locator('html').getAttribute('data-theme'), theme);
    assert.equal(await page.locator('[data-root-session-list] [data-session-id]').count(), 25);
    // The row is one line in the built app too: the harness mark is beside the
    // title, and on a desktop the figures share the title's line.
    const line = await page.evaluate(() => {
      const row = document.querySelector('[data-root-session-list] tr[data-row-kind="row"]');
      const box = node => { const { left, right, top, bottom } = node.getBoundingClientRect(); return { left, right, top, bottom }; };
      const mark = row.querySelector('.trow svg');
      const title = row.querySelector('.trow a');
      return { mark: box(mark), title: box(title), figure: box(row.querySelector('td:last-child .tnum')), font: getComputedStyle(title).fontFamily };
    });
    const middle = box => (box.top + box.bottom) / 2;
    assert.ok(line.mark.right <= line.title.left && middle(line.mark) > line.title.top && middle(line.mark) < line.title.bottom, `The harness mark must sit beside the title: ${JSON.stringify(line)}`);
    assert.ok(!/mono/i.test(line.font), `The title must use the body family; computed ${line.font}`);
    if (viewport.width >= 768) assert.ok(middle(line.figure) > line.title.top && middle(line.figure) < line.title.bottom, `The figures must share the title's line: ${JSON.stringify(line)}`);
    if (viewport.width < 768) {
      // A phone reads the list without scrolling sideways, in the table or the page.
      const scroll = await page.evaluate(() => {
        const box = document.querySelector('[data-root-session-list] .tbl-scroll');
        if (!box) return null;
        return {
          scrollWidth: box.scrollWidth,
          clientWidth: box.clientWidth,
          documentWidth: document.documentElement.scrollWidth,
          viewportWidth: document.documentElement.clientWidth,
        };
      });
      assert.ok(scroll, 'The shared table scroll container must mount at phone width');
      assert.ok(scroll.scrollWidth <= scroll.clientWidth, `The session list must not scroll sideways at ${viewport.width}px: ${JSON.stringify(scroll)}`);
      assert.ok(scroll.documentWidth <= scroll.viewportWidth, `The page must not overflow horizontally: ${JSON.stringify(scroll)}`);
    }
    await page.locator('[data-session-group="root-0"] button').click();
    await page.getByRole('link', { name: 'session child-0', exact: true }).waitFor();
    // The recorded teammate identity is one mono line under the child's row:
    // present in full and readable.
    const teammateLine = await readTeammateLine(page);
    assert.ok(teammateLine.present, 'The expanded child row must render the recorded teammate identity line');
    assert.equal(teammateLine.text, `teammate ${teammate.name}, ${teammate.team}`);
    assert.ok(
      /mono/i.test(teammateLine.fontFamily),
      `The identity line must use the shared mono family; computed ${teammateLine.fontFamily}`,
    );
    assert.notEqual(teammateLine.color, 'transparent', 'The identity line must paint a colour');
    assert.ok(colorAlpha(teammateLine.color) > 0, `The identity line colour ${JSON.stringify(teammateLine.color)} is fully transparent`);
    assert.notEqual(teammateLine.opacity, '0', 'The identity line must not be hidden by opacity');
    assert.ok(
      teammateLine.width <= teammateLine.clientWidth + 1,
      `The identity line overflows its own box: ${teammateLine.width}px wide against ${teammateLine.clientWidth}px of content box at ${viewport.width}px`,
    );
    assert.ok(
      teammateLine.scrollWidth <= teammateLine.clientWidth + 1,
      `The identity line's text is clipped: ${teammateLine.scrollWidth}px of content in ${teammateLine.clientWidth}px at ${viewport.width}px`,
    );
    assert.equal(reads.at(-1).searchParams.has('publication'), false);
    // The pager reads the next server page on request and shows one page at a time.
    await page.getByRole('button', { name: 'next page', exact: true }).click();
    await page.getByRole('link', { name: 'session root-25', exact: true }).waitFor();
    assert.equal(await page.getByRole('link', { name: 'session root-0', exact: true }).count(), 0, 'One page at a time');
    const before = reads.length;
    fail = true;
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    await page.getByRole('button', { name: 'retry the session list' }).waitFor();
    assert.equal(reads.length, before + 2, 'Failed first pages must not drain later continuation');
    assert.equal(await page.getByRole('link', { name: 'session root-25', exact: true }).count(), 1);
    fail = false;
    await page.getByRole('button', { name: 'retry the session list' }).click();
    await page.getByRole('button', { name: 'retry the session list' }).waitFor({ state: 'detached' });
    await page.getByRole('button', { name: 'page 1', exact: true }).click();
    await page.getByRole('link', { name: 'session child-0', exact: true }).waitFor();
    await page.evaluate(() => window.scrollTo(0, 0));
    const servedChunk = await page.request.get(`${origin}/${relative(join(repo, 'web/out'), chunk)}`);
    assert.equal(servedChunk.status(), 200);
    assert.equal(createHash('sha256').update(await servedChunk.body()).digest('hex'), createHash('sha256').update(readFileSync(chunk)).digest('hex'));
    assert.equal(await page.locator('.asb').count(), 1, 'Persistent product chrome must be mounted');
    const file = join(out, `home-${theme}-${viewport.name}.png`);
    await page.screenshot({ path: file, fullPage: false });
    evidence.push({ theme, viewport, file, pages: reads.map(url => url.search), chunk, binarySha256: createHash('sha256').update(bytes).digest('hex'), fontFamily: await page.getByRole('heading', { name: 'sessions', exact: true }).evaluate(node => getComputedStyle(node).fontFamily), teammate: teammateLine });
    await page.close();
  }
  // Every menu on home opens inside the window, and the page never gets wider
  // than the window while one is open.
  const { menus } = fixture.visual;
  const menuPage = await browser.newPage({ reducedMotion: 'reduce' });
  await menuPage.route('**/api/v1/**', route => answerHome(route));
  for (const width of menus.widths) for (const view of menus.views) {
    await menuPage.setViewportSize({ width, height: 844 });
    await menuPage.goto(`${origin}${view.path}`, { waitUntil: 'networkidle' });
    // The app's own menus and fairtrade's: the page's controls and its pager.
    const triggers = menuPage.locator('.home-board :is(.menu-trigger, .libt-pick-btn):visible');
    await triggers.first().waitFor();
    const names = await triggers.evaluateAll(nodes => nodes.map(node => (node.textContent ?? '').trim()));
    for (const name of view.shows) assert.ok(names.includes(name), `Home must show its "${name}" menu at ${view.path}: ${names}`);
    for (const [index, name] of names.entries()) {
      const where = `the "${name}" menu at ${view.path}, ${width}px`;
      const trigger = triggers.nth(index);
      await trigger.click();
      const menu = menuPage.locator('.home-board :is(.menu-pop, .libt-pick-panel):visible');
      await menu.waitFor();
      // The project rows arrive after the menu opens.
      if (name === menus.withProjects) await menu.locator('.choice-menu-own-case').nth(fixture.visual.projects.length - 1).waitFor();
      const box = await menu.evaluate(node => {
        const { left, right } = node.getBoundingClientRect();
        const cut = [...node.querySelectorAll('.menu-text, .libt-pick-label')].filter(text => text.scrollWidth > text.clientWidth).map(text => text.textContent);
        return { left, right, cut, documentWidth: document.documentElement.scrollWidth, windowWidth: document.documentElement.clientWidth };
      });
      assert.ok(box.documentWidth <= box.windowWidth, `The page must not scroll sideways with ${where}: ${JSON.stringify(box)}`);
      assert.ok(box.left >= 0 && box.right <= box.windowWidth, `The window must hold ${where}: ${JSON.stringify(box)}`);
      assert.deepEqual(box.cut, [], `No label may be cut in ${where}`);
      await menuPage.keyboard.press('Escape');
      await menu.waitFor({ state: 'hidden' });
      assert.ok(await trigger.evaluate(node => node === document.activeElement), `Focus must return to the button of ${where}`);
    }
  }
  await menuPage.close();
  writeFileSync(join(out, 'evidence.json'), JSON.stringify(evidence, null, 2));
  console.log(`Mounted Home evidence: ${out}/home-{dark,light}-{desktop,phone}.png`);
} finally {
  await browser?.close();
  server.kill('SIGTERM');
  const kill = setTimeout(() => server.kill('SIGKILL'), 3000);
  await stopped;
  clearTimeout(kill);
}
