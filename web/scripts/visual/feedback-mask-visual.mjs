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
for (const row of fixture.cases) assert.equal(row.titles[0].length, row.titles[1].length, `${row.name}: the two titles must have the same length`);
const engines = (process.env.FEEDBACK_MASK_BROWSERS || 'chromium').split(',');
const playwright = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');

function homeRow(title) {
  return {
    sync: { id: 'mask-proof', harness: 'claude-code', projectName: 'fixture-project', projectHash: fixture.projectHash, hostSlug: 'fixture-host', startTime: '2026-10-15T10:00:00Z', durationMs: 60000, totalTokens: 10, turnCount: 2, model: 'fixture', syncStatus: 'new', previouslyPushed: false },
    publication: { sessionId: 'mask-proof', state: 'unpublished', autoPublish: false, outsideSelection: false },
    title,
    preview: '',
    childCount: 0,
  };
}

async function openHome(browser, title) {
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, reducedMotion: 'reduce' });
  await page.route('**/api/v1/**', route => {
    const url = new URL(route.request().url());
    const view = url.searchParams.get('view');
    if (url.pathname === '/api/v1/sync/sessions' && view === 'project-options') return route.fulfill({ json: { projects: [] } });
    if (url.pathname === '/api/v1/sync/sessions' && view === 'home') return route.fulfill({ json: { items: [homeRow(title)], nextItems: [], page: 1, perPage: 25, total: 1, revision: '0' } });
    if (url.pathname === '/api/v1/sync/auth') return route.fulfill({ json: { authenticated: false } });
    if (url.pathname === '/api/v1/publications') return route.fulfill({ json: { publications: [] } });
    return route.continue();
  });
  await page.goto(`${origin}/`, { waitUntil: 'networkidle' });
  await page.getByRole('link', { name: title, exact: true }).waitFor();
  return page;
}

/** The saved image at `index` in the feedback dialog: its bytes, and its decoded pixels as rows of RGBA. */
async function savedImage(page, index) {
  const image = page.locator('.fbw-capture-img').nth(index);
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

/** The part of both pictures where the title is, as wide as the narrower of the two. */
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
async function takeScreenshots(browser, title, name) {
  const page = await openHome(browser, title);
  const titleBox = await page.getByRole('link', { name: title, exact: true }).boundingBox();
  await page.getByRole('button', { name: 'feedback', exact: true }).click();
  await page.getByRole('menuitem').first().click();
  await page.getByRole('button', { name: 'pick an element', exact: true }).click();
  await page.locator('.fbw-picker-root').waitFor({ state: 'attached' });
  await page.getByRole('link', { name: title, exact: true }).click();
  await page.getByRole('button', { name: 'capture screen', exact: true }).click();
  const images = { 'close-up': await savedImage(page, 0), page: await savedImage(page, 1) };
  const issue = await page.locator('.fbw-template-preview').innerText();
  await page.getByRole('button', { name: 'unmask transcript', exact: true }).click();
  await page.getByRole('button', { name: 'confirm unmask', exact: true }).click();
  await page.getByRole('button', { name: 'mask transcript', exact: true }).waitFor({ timeout: 30000 });
  images['shown page'] = await savedImage(page, 1);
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
        for (const [index, title] of row.titles.entries()) taken.push(await takeScreenshots(browser, title, `${engine}-${row.name}-${index + 1}`));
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
        for (const [index, { issue }] of taken.entries()) if (issue.includes(row.titles[index])) failures.push(`${engine} ${row.name}: the hidden title is in the issue text`);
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
