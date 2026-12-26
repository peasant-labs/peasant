/* What a saved feedback screenshot holds, on the exact built binary. The page is Home
 * with one made-up session; the API answers are scripted and no server or store of a
 * person is used. Two hidden titles of the same length must give the same pixels where
 * the title is, and in the whole picture when the layout does not follow the title.
 *
 * FEEDBACK_MASK_BROWSERS picks the engines, e.g. "chromium,webkit".
 */
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import YAML from 'yaml';
import { ownedServerSandbox } from './lib/owned-server-sandbox.mjs';
import { startOwnedServer } from './lib/owned-server-start.mjs';

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const binary = join(repo, 'peasant');
const out = process.env.CAPTURES || '/tmp/opencode/feedback-mask-captures';
const port = Number(process.env.PEASANT_FEEDBACK_MASK_PORT || 18733);
assert.notEqual(port, 8690, 'Feedback evidence must never use the user server port');
const origin = `http://localhost:${port}`;
const fixture = YAML.parse(readFileSync(join(repo, 'web/src/components/feedback/testdata/mask_pixels.yaml'), 'utf8'));
assert.deepEqual(fixture.cases.map(row => row.name).sort(), [...fixture.requiredNames].sort(), 'mask_pixels.yaml cases must match requiredNames');
for (const { name, titles, projects = ['', ''] } of fixture.cases) {
  for (const [first, second] of [titles, projects]) assert.equal(first.length, second.length, `${name}: the two hidden texts must have the same length`);
}
const engines = (process.env.FEEDBACK_MASK_BROWSERS || 'chromium').split(',');
const playwright = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');

function homeRow({ title, project = 'fixture-project', state = 'unpublished' }) {
  return {
    sync: { id: 'mask-proof', harness: 'claude-code', projectName: project, projectHash: fixture.projectHash, hostSlug: 'fixture-host', startTime: '2026-10-15T10:00:00Z', durationMs: 60000, totalTokens: 10, turnCount: 2, model: 'fixture', syncStatus: 'new', previouslyPushed: false },
    publication: { sessionId: 'mask-proof', state, autoPublish: false, outsideSelection: false },
    title,
    preview: '',
    childCount: 0,
  };
}

async function openHome(browser, row) {
  // Below 1200px the panel lies over the page, so opening it does not move the title.
  const page = await browser.newPage({ viewport: { width: 1180, height: 800 }, reducedMotion: 'reduce' });
  // Nothing is sent: the filled-in issue is read from the panel's own link.
  await page.addInitScript(() => { window.open = () => null; });
  await page.route('**/api/v1/**', route => {
    const url = new URL(route.request().url());
    const view = url.searchParams.get('view');
    if (url.pathname === '/api/v1/sync/sessions' && view === 'project-options') return route.fulfill({ json: { projects: [] } });
    if (url.pathname === '/api/v1/sync/sessions' && view === 'home') return route.fulfill({ json: { items: [homeRow(row)], nextItems: [], page: 1, perPage: 25, total: 1, revision: '0' } });
    if (url.pathname === '/api/v1/sync/auth') return route.fulfill({ json: { authenticated: false } });
    if (url.pathname === '/api/v1/publications') return route.fulfill({ json: { publications: [] } });
    return route.continue();
  });
  await page.goto(`${origin}${row.path ?? '/'}`, { waitUntil: 'networkidle' });
  await page.getByRole('link', { name: row.title, exact: true }).waitFor();
  if (row.state === 'published') await page.locator('.trow .pub-state').waitFor();
  return page;
}

/** The screenshot numbered `number` in the feedback panel: its bytes, and its decoded pixels as rows of RGBA. */
async function savedImage(page, number, state) {
  const image = page.getByRole('img', { name: new RegExp(`^screenshot ${number}: .*, transcripts ${state}$`) });
  await image.waitFor({ timeout: 30000 });
  return image.evaluate(async node => {
    const bytes = new Uint8Array(await (await fetch(node.src)).arrayBuffer());
    const bitmap = await createImageBitmap(new Blob([bytes], { type: 'image/png' }));
    const canvas = document.createElement('canvas');
    canvas.width = bitmap.width;
    canvas.height = bitmap.height;
    const context = canvas.getContext('2d', { willReadFrequently: true });
    context.drawImage(bitmap, 0, 0);
    const { data } = context.getImageData(0, 0, canvas.width, canvas.height);
    let binary = '';
    for (let at = 0; at < data.length; at += 0x8000) binary += String.fromCharCode(...data.subarray(at, at + 0x8000));
    return { png: Array.from(bytes), width: canvas.width, height: canvas.height, pixels: btoa(binary) };
  }).then(image => ({ ...image, pixels: Buffer.from(image.pixels, 'base64') }));
}

/** The pixels of one part of an image. */
function crop({ pixels, width }, box) {
  const rows = [];
  for (let y = box.y; y < box.y + box.height; y += 1) rows.push(pixels.subarray((y * width + box.x) * 4, (y * width + box.x + box.width) * 4));
  return Buffer.concat(rows);
}

/** The part of both pictures where the title is, or the project's name when that is what differs, as wide as the narrower of the two. */
function titleBoxes(taken, kind) {
  if (kind === 'close-up') {
    const box = { x: 0, y: 0, width: Math.min(...taken.map(({ images }) => images[kind].width)), height: Math.min(...taken.map(({ images }) => images[kind].height)) };
    return [box, box];
  }
  const width = Math.floor(Math.min(...taken.map(({ titleBox }) => titleBox.width)));
  const height = Math.floor(Math.min(...taken.map(({ titleBox }) => titleBox.height)));
  return taken.map(({ titleBox }) => ({ x: Math.round(titleBox.x), y: Math.round(titleBox.y), width, height }));
}

/** Takes the page and a close-up of the title, hidden and then shown. */
async function takeScreenshots(browser, shown, name) {
  const { title } = shown;
  const page = await openHome(browser, shown);
  const hidden = shown.project ? page.locator('.libt-row').getByText(shown.project, { exact: true }) : page.getByRole('link', { name: title, exact: true });
  const titleBox = await hidden.boundingBox();
  await page.getByRole('button', { name: 'feedback', exact: true }).click();
  const panel = page.getByRole('complementary', { name: 'feedback' });
  // Opening the panel takes the page by itself.
  const images = { page: await savedImage(page, 1, 'hidden') };
  await panel.getByRole('button', { name: 'pick an element', exact: true }).click();
  await page.locator('.fbw-picker-root').waitFor({ state: 'attached' });
  await page.getByRole('link', { name: title, exact: true }).click();
  images['close-up'] = await savedImage(page, 2, 'hidden');
  await panel.getByRole('button', { name: 'show transcripts: screenshot 1, the page', exact: true }).click();
  await panel.getByRole('button', { name: 'show transcripts', exact: true }).click();
  images['shown page'] = await savedImage(page, 1, 'visible');
  await panel.getByRole('textbox', { name: 'what happened?' }).fill('a made-up report');
  await panel.getByRole('button', { name: 'review', exact: true }).click();
  await panel.getByRole('button', { name: 'finish on github', exact: true }).click();
  const link = await panel.getByRole('link', { name: 'no tab? open the issue', exact: true }).getAttribute('href');
  const issue = [...new URL(link).searchParams.values()].join('\n');
  assert.ok(issue.includes('screenshot 2: '), 'the issue text must describe the picked element');
  for (const [kind, image] of Object.entries(images)) writeFileSync(join(out, `${name}-${kind.replaceAll(' ', '-')}.png`), Buffer.from(image.png));
  await page.close();
  return { images, issue, titleBox };
}

const sandbox = ownedServerSandbox('feedback-mask-visual');
const server = await startOwnedServer({ port, portVariable: 'PEASANT_FEEDBACK_MASK_PORT', start: () => spawn(binary, ['web', 'start', '--port', String(port), '--foreground', '--no-browser', ...sandbox.args, '--mock-data-store=web'], { cwd: repo, env: sandbox.env, stdio: ['ignore', 'ignore', 'pipe'] }) });
const stopped = new Promise(done => (server.exitCode !== null || server.signalCode !== null ? done() : server.once('exit', done)));
mkdirSync(out, { recursive: true });
const failures = [];
try {
  for (const engine of engines) {
    const browser = await playwright[engine].launch({ headless: true });
    try {
      for (const row of fixture.cases) {
        const taken = [];
        for (const [index, title] of row.titles.entries()) taken.push(await takeScreenshots(browser, { title, project: row.projects?.[index], state: row.state, path: row.path }, `${engine}-${row.name}-${index + 1}`));
        const [first, second] = taken;
        const same = kind => first.images[kind].pixels.equals(second.images[kind].pixels);
        for (const kind of ['close-up', 'page']) {
          const boxes = titleBoxes(taken, kind);
          const sameTitle = crop(first.images[kind], boxes[0]).equals(crop(second.images[kind], boxes[1]));
          console.log(`${engine} ${row.name} ${kind}: title ${sameTitle ? 'same' : 'DIFFERENT'}, whole picture ${same(kind) ? 'same' : 'different'}`);
          if (!sameTitle) failures.push(`${engine} ${row.name}: the ${kind} pictures differ where the hidden title is`);
          if (row.sameLayout && !same(kind)) failures.push(`${engine} ${row.name}: the ${kind} pictures of two hidden titles differ`);
        }
        // Without this, two blank pictures would pass.
        const shownBoxes = titleBoxes(taken, 'shown page');
        if (crop(first.images['shown page'], shownBoxes[0]).equals(crop(second.images['shown page'], shownBoxes[1]))) failures.push(`${engine} ${row.name}: the shown titles give the same picture, so this check proves nothing`);
        for (const [index, { issue }] of taken.entries()) if (issue.includes(row.titles[index]) || (row.projects && issue.includes(row.projects[index]))) failures.push(`${engine} ${row.name}: the hidden text is in the issue text`);
      }
    } finally {
      await browser.close();
    }
  }
} finally {
  server.kill('SIGTERM');
  const kill = setTimeout(() => server.kill('SIGKILL'), 3000);
  await stopped;
  clearTimeout(kill);
}
assert.deepEqual(failures, [], `Feedback screenshots show hidden text; see ${out}`);
console.log(`Feedback mask evidence: ${out}`);
