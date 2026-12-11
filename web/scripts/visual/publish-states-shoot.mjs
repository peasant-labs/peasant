/* MOUNTED PUBLISH BAR AND POPUP STATES — real-binary evidence capture.
 *
 * Boots this worktree's `peasant` (assets embedded from this branch's
 * `web/out`) with the mock data store, opens a stored session's transcript
 * through the real route (project resolution -> SessionDetailV2 -> the
 * transcript segment reads -> fairtrade's TranscriptViewer and publish parts),
 * and shoots every case of src/app/share/testdata/publish-popup-states.yaml in
 * both themes: the bar in each status and the popup in each state.
 *
 * The publishing routes (sign-in, publications, collectives, the local scan and
 * the push) are answered from the case by publish-popup-states.mjs, the same
 * module the mounted test uses, through request interception: the mock store
 * holds no village account, and a real publish must never leave a capture run.
 * Everything else is the real server. Before a capture is kept, the page must
 * show exactly what the case expects, so an image can only be the state its
 * name says.
 *
 * Build provenance is asserted BEFORE any capture: a string only this change
 * introduces must be in the embedded binary and in the chunk the server
 * actually serves.
 *
 * Run:  CHROME_PATH=<chrome> node web/scripts/visual/publish-states-shoot.mjs
 * Env:  PEASANT_PUBLISH_STATES_PORT         server port (default 8847)
 *       PEASANT_PUBLISH_STATES_CAPTURE_DIR  output root (default /tmp/peasant-publish-states)
 *       PEASANT_PUBLISH_STATES_ONLY         comma-separated case names to shoot
 *       PEASANT_PUBLISH_EXPAND_REVIEW       1 to show the actual redaction matches
 *       PEASANT_AUTOMATIC_CONSENT_ONLY      named checkbox/setup cases from the consent fixture
 *       PEASANT_AUTOMATIC_CONSENT_STAGE     review or result (default review)
 *       PUPPETEER_CORE                      explicit puppeteer-core module path
 */
import { execFileSync, spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join, relative, resolve } from 'node:path'
import { LocalRoute } from '@peasant-labs/schema/local-api'
import { SurfaceGate } from './surface-gate.mjs'
import { applyDeterminism } from './determinism.mjs'
import { SHELL_DEFAULT_SESSION, SMOKE_MOCKS, SMOKE_THEMES } from './smoke-surfaces.mjs'
import { createPublishWorld, expectedPushBody, loadPublishStates, SCAN_LIMIT_MS, STALLED_SCANS } from '../../src/app/share/testdata/publish-popup-states.mjs'
import { createAutomaticConsentWorld, loadAutomaticConsent } from '../../src/app/share/testdata/publish-automatic-consent.mjs'
import { ownedServerSandbox } from './lib/owned-server-sandbox.mjs'
import { startOwnedServer } from './lib/owned-server-start.mjs'

const HERE = dirname(fileURLToPath(import.meta.url))
const REPO = resolve(HERE, '../../..')
const WEB = join(REPO, 'web')
const BIN = join(REPO, 'peasant')
const OUT = process.env.PEASANT_PUBLISH_STATES_CAPTURE_DIR || '/tmp/peasant-publish-states'
const PORT = process.env.PEASANT_PUBLISH_STATES_PORT || '8847'
const ORIGIN = `http://localhost:${PORT}`
const CHROME = process.env.CHROME_PATH
const AUTOMATIC_ONLY = (process.env.PEASANT_AUTOMATIC_CONSENT_ONLY || '').split(',').map((name) => name.trim()).filter(Boolean)
const AUTOMATIC_STAGE = process.env.PEASANT_AUTOMATIC_CONSENT_STAGE || 'review'
if (!['review', 'result'].includes(AUTOMATIC_STAGE)) throw new Error('PEASANT_AUTOMATIC_CONSENT_STAGE must be review or result')
const ONLY = (process.env.PEASANT_PUBLISH_STATES_ONLY || '').split(',').map((name) => name.trim()).filter(Boolean)

/** The stored mock session the states are shown on, and its project label. */
const PROJECT = 'fortuna'
const SESSION = SHELL_DEFAULT_SESSION
/** Bytes only this change introduces, located in the binary and the served chunk. */
const FEATURE_BYTES = ['your collectives can’t load', 'redaction review could not classify the scan while preparing publication', 'confirming automatic publishing consent', 'the scan ran past its', 'scan_timed_out', 'the scan failed. re-scan to try again.']
const hash = (bytes) => createHash('sha256').update(bytes).digest('hex')
const DESKTOP = { width: 1440, height: 1080, deviceScaleFactor: 1 }
const MOBILE = { width: 390, height: 844, deviceScaleFactor: 2, isMobile: true, hasTouch: true }
/** The cases also shot at phone width (fixture mobileCases): the bar, a first publish, an update, and the longest failure lines. */

const THEME_ATTRIBUTES = ['data-theme', 'data-tb-theme']
const PUBLISHING_ROUTES = /\/api\/v1\/(settings|sync\/auth|sync\/login|publications|village\/collectives|sync\/redactions|sync\/push)(\/|\?|$)/
const pause = (ms) => new Promise((done) => setTimeout(done, ms))

if (!CHROME) {
  console.error('ERROR [publish-states-shoot] CHROME_PATH is unset — set it to a Chrome or Chrome for Testing binary.')
  process.exit(1)
}

const fail = (step, reason) => new Error(
  `Publish state capture failed because ${reason} during ${step} in publish-states-shoot.mjs; the state is not proven on this build; inspect the served transcript route and src/app/share/testdata/publish-popup-states.yaml, fix the production path, rebuild, and rerun.`,
)

function filesBelow(directory) {
  if (!existsSync(directory)) return []
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name)
    return entry.isDirectory() ? filesBelow(path) : [path]
  })
}

/** Prove the binary embeds this change's export, and find the chunk carrying it. */
function assertBuildProvenance() {
  const chunks = join(WEB, 'out/_next/static/chunks')
  if (!existsSync(BIN) || !existsSync(chunks)) throw fail('verifying build provenance', `missing ${relative(REPO, BIN)} or exported chunks; run make build in this worktree first`)
  const binary = readFileSync(BIN)
  const missing = FEATURE_BYTES.filter((signature) => !binary.includes(Buffer.from(signature)))
  if (missing.length) throw fail('verifying build provenance', `the embedded binary carries no ${missing.join(', ')}; rebuild this exact worktree so peasant matches web/out`)
  const files = filesBelow(chunks).filter((path) => path.endsWith('.js'))
  const found = FEATURE_BYTES.map((signature) => {
    const chunk = files.find((path) => readFileSync(path, 'utf8').includes(signature))
    if (!chunk) throw fail('verifying build provenance', `no exported chunk carries ${signature}; rebuild this exact worktree`)
    return chunk
  })
  return [...new Set(found)]
}

async function assertServedChunk(chunkPath) {
  const servedPath = `/_next/static/chunks/${relative(join(WEB, 'out/_next/static/chunks'), chunkPath).split(/[\\/]/).map(encodeURIComponent).join('/')}`
  const response = await fetch(`${ORIGIN}${servedPath}`).catch(() => null)
  if (!response || response.status !== 200) throw fail('verifying the served artifact', `GET ${servedPath} returned ${response?.status ?? 0}`)
  const body = await response.text()
  const signatures = FEATURE_BYTES.filter((signature) => readFileSync(chunkPath, 'utf8').includes(signature))
  if (!signatures.length || !signatures.every((signature) => body.includes(signature))) throw fail('verifying the served artifact', `the served chunk ${servedPath} does not carry ${signatures.join(', ')}`)
  const sha256 = hash(Buffer.from(body))
  if (sha256 !== hash(readFileSync(chunkPath))) throw fail('verifying the served artifact', `the served chunk differs from this worktree's export`)
  return { path: servedPath, sha256 }
}

/**
 * The stored session's turns, for "N new turns", read the way the page reads
 * them: the transcript segment directory, then every segment it names, all
 * under the directory's revision. The WebSocket session_detail frame carries
 * the session metadata only, with an empty turn list.
 */
async function sessionTurns() {
  const base = `${ORIGIN}${LocalRoute.GetSessionTranscriptSegments.path({ id: SESSION })}`
  const read = async (url, what) => {
    const response = await fetch(url).catch((error) => { throw fail('reading the mock session', `${what} could not be fetched: ${error.message}`) })
    const body = await response.json().catch(() => null)
    if (!response.ok || !body) throw fail('reading the mock session', `${what} answered ${response.status} ${JSON.stringify(body)}`)
    return body
  }
  const directory = await read(base, `the transcript segment directory of ${SESSION}`)
  if (!Array.isArray(directory.segments) || !directory.segments.length) throw fail('reading the mock session', `the transcript segment directory of ${SESSION} names no segments`)
  const turns = []
  for (const segment of directory.segments) {
    const body = await read(`${base}/${segment.index}?revision=${encodeURIComponent(directory.revision)}`, `segment ${segment.index} of ${SESSION}`)
    if (!Array.isArray(body.turns)) throw fail('reading the mock session', `segment ${segment.index} of ${SESSION} carries no turn list`)
    turns.push(...body.turns)
  }
  if (!turns.length) throw fail('reading the mock session', `the transcript segments of ${SESSION} carry no turns`)
  return turns
}

/** Answer the publishing routes from the case; everything else reaches the real server. */
async function serveWorld(page, world) {
  await page.setRequestInterception(true)
  page.on('request', (request) => {
    if (request.isInterceptResolutionHandled()) return
    const url = request.url()
    if (!url.startsWith(ORIGIN) || !PUBLISHING_ROUTES.test(new URL(url).pathname + new URL(url).search)) {
      request.continue()
      return
    }
    let body
    try { body = request.postData() ? JSON.parse(request.postData()) : undefined } catch { body = undefined }
    const answer = world.respond({ method: request.method(), url, body })
    if (answer === null) { request.continue(); return }
    if ('pending' in answer) return // never answers, as the case says
    request.respond('json' in answer
      ? { status: answer.status, contentType: 'application/json', body: JSON.stringify(answer.json) }
      : { status: answer.status, contentType: 'text/plain', body: answer.text })
  })
}

async function runStep(page, step) {
  const click = async (selector, what) => {
    const handle = await page.waitForSelector(selector, { visible: true, timeout: 20000 }).catch(() => null)
    if (!handle) throw fail(`step ${JSON.stringify(step)}`, `${what} (${selector}) never appeared`)
    await handle.click()
  }
  if (step === 'arrive') return
  if (step === 'open') {
    await click('.pub-bar .pub-bar-action', 'the bar action')
    await page.waitForSelector('[role="dialog"]', { visible: true, timeout: 20000 })
    return
  }
  if (step === 'connect') return click('[role="dialog"] .si-split-primary', 'continue with GitHub')
  if (step === 'publish') return click('[role="dialog"] .pub-primary:not([disabled]):not([aria-disabled="true"])', 'an enabled publish button')
  if (step === 'retry') return click('[role="dialog"] .pub-foot .btn-primary:not([disabled])', 'retry')
  if (step === 'rescan') return click('[role="dialog"] .pub-rescan:not([disabled]):not([aria-disabled="true"])', 'an enabled re-scan button')
  const [verb, ...rest] = step.split(' ')
  return click(`[role="dialog"] button[aria-label="${verb} ${rest.join(' ')}"]`, `the ${verb} button`)
}

/** Wait until the page shows what the case expects, or fail naming the difference. */
async function assertExpected(page, entry) {
  const expected = entry.expect
  const check = () => page.evaluate((expect) => {
    const label = document.querySelector('.pub-bar .pub-state')
    const problems = []
    if ('alert' in expect.bar) {
      if (!document.querySelector('[role="alert"]')?.textContent.includes(expect.bar.alert)) problems.push('missing publication alert')
      const retry = [...document.querySelectorAll('[role="group"][aria-label="publish"] button')].some((button) => button.textContent.trim() === 'retry')
      if (retry !== expect.bar.retry) problems.push('wrong publication recovery action')
    } else {
    if (label?.getAttribute('data-state') !== expect.bar.state) problems.push(`bar state ${label?.getAttribute('data-state')}`)
    if (label?.textContent !== expect.bar.text) problems.push(`bar text ${JSON.stringify(label?.textContent)}`)
    const action = document.querySelector('.pub-bar .pub-bar-action')
    if (action?.textContent?.trim() !== expect.bar.action) problems.push(`bar action ${JSON.stringify(action?.textContent)}`)
    }
    const dialog = document.querySelector('[role="dialog"]')
    if (expect.popup === null) {
      if (dialog) problems.push('a popup is open')
      return problems
    }
    if (!dialog) return [...problems, 'no popup']
    const heading = document.getElementById(dialog.getAttribute('aria-labelledby') ?? '')
    const title = document.querySelector('.txn-title')?.textContent ?? ''
    if (heading?.textContent !== expect.popup.heading.replace('{title}', title)) problems.push(`heading ${JSON.stringify(heading?.textContent)}`)
    if (expect.popup.link && ![...dialog.querySelectorAll('a')].some((link) => link.textContent.trim() === expect.popup.link.text && link.href === expect.popup.link.href)) problems.push('wrong recovery link')
    for (const text of expect.popup.texts) if (!dialog.textContent.includes(text)) problems.push(`missing ${JSON.stringify(text)}`)
    for (const name of expect.popup.noButtons ?? []) if ([...dialog.querySelectorAll('button')].some((button) => button.textContent.trim() === name)) problems.push(`unexpected button ${JSON.stringify(name)}`)
    const primaries = [...dialog.querySelectorAll('.pub-foot .btn-primary')]
    const primary = primaries[primaries.length - 1] ?? null
    if (expect.popup.primary === null) {
      if (primary) problems.push(`unexpected primary ${JSON.stringify(primary.textContent)}`)
    } else {
      if (primary?.textContent?.trim() !== expect.popup.primary.label) problems.push(`primary ${JSON.stringify(primary?.textContent)}`)
      if (primary && (primary.disabled || primary.getAttribute('aria-disabled') === 'true') === expect.popup.primary.enabled) problems.push(`primary enabled=${!primary.disabled}`)
    }
    return problems
  }, expected)
  let problems = []
  for (let attempt = 0; attempt < 60; attempt += 1) {
    problems = await check()
    if (!problems.length) return
    await pause(250)
  }
  throw fail(`asserting ${entry.name}`, `the page does not show the case: ${problems.join('; ')}`)
}

/** Computed-style probes: the fonts, the theme, radius 0 on the parts this change mounts. */
async function probe(page, theme, entry) {
  const found = await page.evaluate((names) => {
    const style = (selector, property) => {
      const node = document.querySelector(selector)
      return node ? getComputedStyle(node)[property] : null
    }
    return {
      themes: Object.fromEntries(names.map((name) => [name, document.documentElement.getAttribute(name)])),
      body: getComputedStyle(document.body).fontFamily,
      barLabel: style('.pub-bar .pub-state', 'fontFamily'),
      barLabelSize: style('.pub-bar .pub-state', 'fontSize'),
      actionRadius: style('.pub-bar .pub-bar-action', 'borderTopLeftRadius'),
      dialogRadius: style('[role="dialog"]', 'borderTopLeftRadius'),
      dialogBody: style('[role="dialog"] .pub-line', 'fontSize'),
      dialogHeadingWeight: style('[role="dialog"] .dlg-head h3', 'fontWeight'),
      dialogHeadingFamily: style('[role="dialog"] .dlg-head h3', 'fontFamily'),
      atkinson: document.fonts.check('16px "Atkinson Hyperlegible"'),
    }
  }, THEME_ATTRIBUTES)
  if (!THEME_ATTRIBUTES.every((name) => found.themes[name] === theme)) throw fail(`probing ${entry.name}`, `theme attributes ${JSON.stringify(found.themes)} are not ${theme}`)
  // next/font self-hosts the faces under their own family names (atkinsonHyperlegible, …Mono).
  if (!found.atkinson || !/atkinson/i.test(found.body) || /mono/i.test(found.body.split(',')[0])) throw fail(`probing ${entry.name}`, `the body font is ${JSON.stringify(found.body)}`)
  if (!('alert' in entry.expect.bar) && !/atkinson.*mono/i.test((found.barLabel ?? '').split(',')[0])) throw fail(`probing ${entry.name}`, `the bar status font is ${JSON.stringify(found.barLabel)}, not the mono chrome`)
  if (!('alert' in entry.expect.bar) && found.actionRadius !== '0px') throw fail(`probing ${entry.name}`, `the bar action has radius ${found.actionRadius}`)
  if (found.dialogHeadingWeight !== null && found.dialogHeadingWeight !== '700') throw fail(`probing ${entry.name}`, `the canonical popup heading weight is ${found.dialogHeadingWeight}, not 700`)
  if (found.dialogRadius !== null && found.dialogRadius !== '0px') throw fail(`probing ${entry.name}`, `the popup has radius ${found.dialogRadius}`)
  if (found.dialogBody !== null && parseFloat(found.dialogBody) < 16) throw fail(`probing ${entry.name}`, `the popup body text is ${found.dialogBody}, under the 16px floor`)
  return found
}

async function shoot(browser, gate, fixture, entry, theme, viewport, turns, evidence) {
  const page = await browser.newPage()
  try {
    await applyDeterminism(page)
    await page.setViewport(viewport)
    await page.evaluateOnNewDocument((value) => { try { localStorage.setItem('peasant-theme', value) } catch { /* storage disabled */ } }, theme)
    // A stalled scan is given up on after a moment instead of the popup's real
    // limit; the abort and the failure line run as they do in the app. The
    // timer is found by its delay, so the page counts the timers it shortened
    // and the shot requires exactly the scan's one.
    const stalled = STALLED_SCANS.includes(entry.scan)
    if (stalled) {
      await page.evaluateOnNewDocument((limit) => {
        const realSetTimeout = window.setTimeout
        window.__shortenedScanTimers = 0
        window.setTimeout = (handler, delay, ...rest) => {
          if (delay === limit) window.__shortenedScanTimers += 1
          return realSetTimeout(handler, delay === limit ? 1500 : delay, ...rest)
        }
      }, SCAN_LIMIT_MS)
    }
    const automatic = entry.automatic ? createAutomaticConsentWorld(fixture, automaticFixture, entry.automatic, { sessionId: SESSION, turns }) : null
    const world = automatic?.world ?? createPublishWorld(fixture, entry, { sessionId: SESSION, turns })
    const requests = []
    page.on('request', (request) => { if (PUBLISHING_ROUTES.test(request.url())) requests.push(`${request.method()} ${request.url().replace(ORIGIN, '')}`) })
    const errors = []
    page.on('console', (message) => { if (message.type() === 'error') errors.push(message.text()) })
    await serveWorld(page, world)
    const response = await page.goto(`${ORIGIN}/projects/${PROJECT}/${SESSION}/${entry.steps.includes('arrive') ? '?publish=open' : ''}`, { waitUntil: 'domcontentloaded' })
    if (response?.status() !== 200) throw fail(`opening ${entry.name}`, `HTTP status ${response?.status() ?? 0}`)
    await page.waitForSelector('.txn-app', { visible: true, timeout: 30000 }).catch(() => { throw fail(`opening ${entry.name}`, 'the transcript never mounted') })
    await page.waitForSelector('[role="group"][aria-label="publish"]', { visible: true, timeout: 20000 }).catch(() => { throw fail(`opening ${entry.name}`, 'the publish bar never mounted') })
    await page.evaluate(async () => { await document.fonts.ready })
    for (const step of entry.steps) await runStep(page, step)
    if (automatic) {
      const checkbox = await page.waitForSelector('[role="dialog"] .pub-auto input[type="checkbox"]', { visible: true, timeout: 20000 })
      if (entry.automatic.action === 'toggle') await checkbox.click()
      if (automatic.mutations.length || world.pushRequests.length) throw fail('checking explicit consent', 'opening or selecting the offer wrote a rule or published')
      if (AUTOMATIC_STAGE === 'review') {
        const checked = await checkbox.evaluate((input) => input.checked)
        if (checked !== (entry.automatic.action === 'toggle' ? entry.automatic.intent !== true : entry.automatic.intent === true)) throw fail('checking consent preference', 'the actual checkbox differs from the fixture')
      } else await runStep(page, 'publish')
    }
    try {
      await assertExpected(page, entry)
      if (stalled) {
        const shortened = await page.evaluate(() => window.__shortenedScanTimers)
        if (shortened !== 1) throw fail(`asserting ${entry.name}`, `${shortened} timers of the scan's length were shortened, want the scan's one`)
      }
      const expected = expectedPushBody(fixture, entry, SESSION)
      const actual = world.pushRequests.at(-1) ?? null
      if (JSON.stringify(expected) !== JSON.stringify(actual)) throw fail(`checking ${entry.name}`, 'the mounted push request differs from the fixture')
      if (automatic && AUTOMATIC_STAGE === 'result') {
        const writes = automatic.mutations
        if (writes.length !== 2 || writes[0].method !== 'PUT' || writes[1].method !== 'POST' || writes[1].path !== `${writes[0].path}/install`) throw fail('checking consent writes', 'the rule save/install order differs')
        const audience = expected.collectives.add
        if (JSON.stringify(writes[0].body) !== JSON.stringify({ sessionId: SESSION, events: ['pre-push'], collectives: audience }) || JSON.stringify(writes[1].body) !== JSON.stringify({ path: automaticFixture.repository })) throw fail('checking consent writes', 'the request did not use the session-only target or server-confirmed root')
      }
    } catch (error) {
      const failed = join(OUT, 'failed', `${theme}-${viewport.isMobile ? 'mobile' : 'desktop'}-${entry.name}.png`)
      mkdirSync(dirname(failed), { recursive: true })
      await page.screenshot({ path: failed }).catch(() => {})
      error.message += `\n  requests: ${requests.join(' | ')}\n  console errors: ${errors.join(' | ') || 'none'}\n  page: ${failed}`
      throw error
    }
    await pause(300)
    if (process.env.PEASANT_PUBLISH_EXPAND_REVIEW === '1') {
      const toggle = await page.$('[role="dialog"] .pub-toggle[aria-expanded="false"]')
      if (toggle) {
        await toggle.click()
        await page.waitForSelector('[role="dialog"] .rdx-card', { timeout: 10000 })
      }
    }
    const probes = await probe(page, theme, entry)
    const size = viewport.isMobile ? 'mobile' : 'desktop'
    const directory = join(OUT, theme, size)
    mkdirSync(directory, { recursive: true })
    const file = join(directory, `${entry.name}.png`)
    await page.screenshot({ path: file })
    // Distinct interactions can finish on the same canonical visual state.
    // The fixture names those equivalents; all copy and request assertions
    // above still run, and every unexpected duplicate remains an error.
    const equivalentSurfaces = (fixture.visualEquivalentCases.find((names) => names.includes(entry.name)) ?? [])
      .filter((name) => name !== entry.name).map((name) => `${theme}/${size}/${name}`)
    const measurements = await gate.assert(`${theme}/${size}/${entry.name}`, file, { where: 'publish-states-shoot.mjs', equivalentSurfaces })
    evidence.captures.push({ case: entry.name, theme, size, file, url: page.url(), probes, measurements, equivalentSurfaces, pushes: world.pushRequests.length, scans: world.scanRequests })
    console.log(`  ${theme} ${size} ${entry.name} -> ${file}`)
  } finally {
    await page.close()
  }
}

if (!existsSync(BIN)) { console.error(`ERROR [publish-states-shoot] ${BIN} not found — run \`make build\` first.`); process.exit(1) }
const fixture = loadPublishStates(readFileSync(join(WEB, 'src/app/share/testdata/publish-popup-states.yaml'), 'utf8'))
const automaticFixture = loadAutomaticConsent(readFileSync(join(WEB, 'src/app/share/testdata/publish-automatic-consent.yaml'), 'utf8'), fixture)
function automaticVisualCase(automatic) {
  if (automatic.leave || automatic.intent === 'error' || automatic.expect === 'existing' || automatic.expect === 'refused' || automatic.setup.startsWith('wrong-') || ['save-error', 'malformed', 'install-error'].includes(automatic.setup)) throw fail('selecting automatic consent captures', 'this scenario is covered by mounted tests; choose the checkbox review or installed/blocked/failed result capture')
  if (AUTOMATIC_STAGE === 'result' && automatic.expect === 'manual') throw fail('selecting automatic consent captures', 'manual decisions are captured before confirmation')
  const base = fixture.cases.find((entry) => entry.name === automatic.base)
  const entry = { ...base, name: `${automatic.name}-${AUTOMATIC_STAGE}`, automatic, steps: ['open'], expect: structuredClone(base.expect) }
  if (AUTOMATIC_STAGE === 'result') {
    const published = fixture.cases.find((entry) => entry.name === 'published-done')
    const automaticExpect = 'automatic'
    const isAutomatic = automatic.expect === automaticExpect
    entry.expect.request = structuredClone(published.expect.request)
    entry.expect.bar = isAutomatic ? { state: 'auto-publish', text: `auto-publish on · ${published.expect.request.add.join(', ')}`, action: 'manage' } : structuredClone(published.expect.bar)
    entry.expect.popup = isAutomatic ? structuredClone(published.expect.popup) : { heading: base.expect.popup.heading, texts: ['the transcript was published', automatic.expect], primary: null }
  }
  return entry
}
const cases = AUTOMATIC_ONLY.length
  ? automaticFixture.cases.filter((entry) => AUTOMATIC_ONLY.includes(entry.name)).map(automaticVisualCase)
  : ONLY.length ? fixture.cases.filter((entry) => ONLY.includes(entry.name)) : fixture.cases
if (AUTOMATIC_ONLY.length && cases.length !== AUTOMATIC_ONLY.length) throw fail('selecting automatic consent captures', 'a requested named fixture does not exist')
if (ONLY.length && cases.length !== ONLY.length) { console.error(`ERROR [publish-states-shoot] unknown case in PEASANT_PUBLISH_STATES_ONLY=${ONLY.join(',')}`); process.exit(1) }

const chunkPaths = assertBuildProvenance()
const chunkPath = chunkPaths[0]
console.log(`[publish-states-shoot] provenance OK: ${chunkPaths.map((path) => relative(REPO, path)).join(', ')} carry ${FEATURE_BYTES.join(', ')}`)

console.log(`[publish-states-shoot] starting ${relative(REPO, BIN)} on :${PORT} (mock store: ${SMOKE_MOCKS}) …`)
// The server's configuration, data, state and cache directories and its HOME are a throwaway root of this run,
// so it never opens the store of the person running the script. The mock data store supplies what it serves.
const sandbox = ownedServerSandbox('publish-states-shoot')
// It is started only when nothing answers on the port yet, and the wait ends when it answers or has exited,
// so the pages are never driven against a server this run did not start.
const server = await startOwnedServer({ port: PORT, portVariable: 'PEASANT_PUBLISH_STATES_PORT', start: () => spawn(BIN, ['web', 'start', '--port', PORT, '--foreground', '--no-browser', ...sandbox.args, `--mock-data-store=${SMOKE_MOCKS}`], { cwd: REPO, env: sandbox.env, stdio: ['ignore', 'ignore', 'pipe'] }) }).catch((error) => { console.error(`ERROR [publish-states-shoot] ${error.message}`); process.exit(2) })
let serverDown = false
server.on('exit', () => { serverDown = true })

const puppeteer = (await import(process.env.PUPPETEER_CORE || 'puppeteer-core')).default
let browser
const teardown = async () => {
  try { if (browser) await browser.close() } catch { /* already closing */ }
  try { if (!serverDown) server.kill('SIGTERM') } catch { /* already gone */ }
}


const evidence = { sourceHead: execFileSync('git', ['rev-parse', 'HEAD'], { cwd: REPO, encoding: 'utf8' }).trim(), binarySha256: hash(readFileSync(BIN)), packagePins: JSON.parse(readFileSync(join(WEB, 'package.json'), 'utf8')).dependencies, fixture: AUTOMATIC_ONLY.length ? 'web/src/app/share/testdata/publish-automatic-consent.yaml' : 'web/src/app/share/testdata/publish-popup-states.yaml', automaticStage: AUTOMATIC_ONLY.length ? AUTOMATIC_STAGE : null, chunk: relative(REPO, chunkPath), featureBytes: FEATURE_BYTES, servedChunk: null, captures: [] }
try {
  evidence.servedChunk = await assertServedChunk(chunkPath)
  evidence.chunks = chunkPaths.map((path) => relative(REPO, path))
  evidence.servedChunks = await Promise.all(chunkPaths.map(assertServedChunk))
  browser = await puppeteer.launch({ executablePath: CHROME, headless: 'new' })
  const turns = await sessionTurns()
  evidence.turns = turns.length
  const gate = new SurfaceGate(await browser.newPage())
  for (const theme of SMOKE_THEMES) {
    for (const entry of cases) {
      await shoot(browser, gate, fixture, entry, theme, DESKTOP, turns, evidence)
      if (entry.automatic || fixture.mobileCases.includes(entry.name)) await shoot(browser, gate, fixture, entry, theme, MOBILE, turns, evidence)
    }
  }
  mkdirSync(OUT, { recursive: true })
  writeFileSync(join(OUT, 'evidence.json'), JSON.stringify(evidence, null, 2))
  console.log(`\nOK [publish-states-shoot] ${evidence.captures.length} mounted captures; evidence in ${join(OUT, 'evidence.json')}`)
} catch (error) {
  console.error(`FAIL [publish-states-shoot] ${error.stack || error.message}`)
  await teardown()
  process.exit(1)
} finally {
  await teardown()
}
