/* Mounted transcript-segment capture.

   Boots this worktree's peasant binary, which embeds this branch's web export,
   against a throwaway store holding a synthetic multi-segment transcript.
   Opens the production transcript route on a middle turn so both load-more
   boundaries are on screen, in both themes. The seed holds system and tool rows,
   so a boundary's conversation turn range never equals its row indexes. Before
   each capture the page is read back: every caption names a range that ends at
   or below the header's total, against that same total. The home session list
   is captured too, showing the session's conversation turn count.
   At phone width, the button that labels a turn must not add a line to any turn.
   assertServedBuild runs before any capture, against the transcript route itself: the chunks the
   projects page loads must be served as this checkout exported them and carry the markers.
   Transient PNGs stay under review-capture/ and are not committed.
*/
import { spawn } from 'node:child_process'
import { mkdirSync, rmSync, writeFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { Role } from '@peasant-labs/schema'
import { assertServedBuild } from './served-build.mjs'
import { isolatedServerSandbox } from './lib/isolated-sandbox.mjs'
import { ownedServerSandbox } from './lib/owned-server-sandbox.mjs'
import { startOwnedServer, stopOwnedServer } from './lib/owned-server-start.mjs'

const HERE = dirname(fileURLToPath(import.meta.url))
const REPO = resolve(HERE, '../../..')
const WEB = resolve(HERE, '../..')
const BIN = resolve(REPO, 'peasant')
const PORT = process.env.PEASANT_TRANSCRIPT_SEGMENTS_PORT || '8873'
const ORIGIN = `http://127.0.0.1:${PORT}`
const CHROME = process.env.CHROME_PATH || '/home/minttea/.nix-profile/bin/google-chrome'
const OUT = process.env.PEASANT_TRANSCRIPT_SEGMENTS_CAPTURE_DIR || resolve(REPO, 'review-capture/transcript-segments')
// Strings the transcript route's own chunks carry: the segment attributes of
// the pinned design-system viewer, its boundary copy for conversation turn
// positions (so a build on an earlier pin fails here), and this checkout's
// projects page.
const MARKER = 'data-segment-mode'
const PROVENANCE_MARKERS = [MARKER, 'data-segment-boundaries', 'data-mounted-turn-bound', 'no conversation turns', 'linked turn is no longer available']
// The viewer fills the viewport. Capturing beyond the viewport lays the page out
// again at another size for the shot, which starts the outline rail's width
// transition, so the image shows a rail the page never rests at.
const IN_VIEWPORT = { captureBeyondViewport: false }
const PHONE = { width: 390, height: 844 }
// fairtrade's comfortable target for a finger, in pixels
const FINGER = 44
// the button's accessible name (TurnLabelPopover's LABEL_THIS_TURN)
const LABEL_BUTTON = 'Label this turn'
const RANGE = /^turns? ([\d,]+)(?:–([\d,]+))? of ([\d,]+)$/
const integer = (text) => Number(String(text).replaceAll(',', ''))

const pause = (ms) => new Promise((done) => setTimeout(done, ms))
const fail = (step, reason) => {
  throw new Error(`transcript segment capture failed during ${step}: ${reason}. The shot is not evidence. Rebuild this worktree and rerun.`)
}

function run(command, args, options = {}) {
  return new Promise((resolveRun, reject) => {
    const child = spawn(command, args, { cwd: REPO, stdio: ['ignore', 'pipe', 'pipe'], ...options })
    let stdout = ''
    let stderr = ''
    child.stdout.on('data', (chunk) => { stdout += chunk })
    child.stderr.on('data', (chunk) => { stderr += chunk })
    child.on('error', reject)
    child.on('close', (code) => {
      if (code !== 0) reject(fail(command, `exit ${code}: ${stderr || stdout}`))
      else resolveRun({ stdout, stderr, child })
    })
  })
}

async function directory(sessionId) {
  const response = await fetch(`${ORIGIN}/api/v1/sessions/${sessionId}/transcript/segments`)
  const body = await response.json()
  if (!response.ok) throw fail('reading the directory', `${response.status} ${JSON.stringify(body)}`)
  return body
}

async function segment(sessionId, segIndex, revision) {
  const query = revision ? `?revision=${encodeURIComponent(revision)}` : ''
  // unstring-allow: endpoint-literal — pinned schema has no transcript segment route member
  const response = await fetch(`${ORIGIN}/api/v1/sessions/${sessionId}/transcript/segments/${segIndex}${query}`)
  const body = await response.json()
  if (!response.ok) throw fail(`reading segment ${segIndex}`, `${response.status} ${JSON.stringify(body)}`)
  return body
}

mkdirSync(OUT, { recursive: true })
// The server's configuration, state, cache and HOME are a throwaway root of this run, so it never
// opens the store or the home of the person running the script. The seeder creates its own data
// directory under that root and accepts no path, so nothing can point it at a real store; the
// sandbox then names the created directory when it starts the binary. The configuration directory
// starts as an installed dashboard, so the home session list is served rather than sent to setup.
// The root is this run's to remove: it is removed only after the server has provably stopped, or
// when nothing was started, never while a child may still be alive.
const owned = ownedServerSandbox('transcript-segments', {}, process.env, { removeOnExit: false })
let seeded
let sandbox
try {
  // Only the seeder's TMPDIR is redirected into the sandbox root; it keeps the Go tool environment
  // (module cache) it needs, and it opens nothing under that HOME.
  seeded = JSON.parse((await run('go', ['run', './web/scripts/visual/seed-transcript-store.go'], { env: { ...process.env, TMPDIR: owned.root } })).stdout)
  sandbox = isolatedServerSandbox(owned.root, { dataDir: seeded.dataDir }, owned.env)
} catch (error) {
  // Nothing was started, so only this run's root is removed.
  rmSync(owned.root, { recursive: true, force: true })
  throw error
}
let serverLog = ''
let server
let failure
let startAttempted = false
try {
  // It is started only when nothing answers on the port yet, and the wait ends when it answers or
  // has exited, so the pages are never driven against a server this run did not start.
  startAttempted = true
  server = await startOwnedServer({ port: PORT, portVariable: 'PEASANT_TRANSCRIPT_SEGMENTS_PORT', withinMs: 30_000, start: () => {
    const child = spawn(BIN, ['web', 'start', '--foreground', '--no-browser', '--port', PORT, ...sandbox.args], { cwd: REPO, env: sandbox.env, stdio: ['ignore', 'pipe', 'pipe'] })
    child.stdout.on('data', (chunk) => { serverLog += chunk })
    child.stderr.on('data', (chunk) => { serverLog += chunk })
    return child
  } }).catch((error) => { throw fail('starting peasant', error.message) })
  const provenance = await assertServedBuild({
    origin: ORIGIN, markers: PROVENANCE_MARKERS, bin: BIN, webRoot: WEB,
    route: `/projects/${seeded.projectHash}/${seeded.sessionId}/`, page: 'projects/index.html',
  })
  const index = await directory(seeded.sessionId)
  if (index.totalTurns !== seeded.turns || index.totalConversationTurns !== seeded.conversationTurns) {
    throw fail('checking the seeded counts', `the directory states ${index.totalTurns} turns and ${index.totalConversationTurns} conversation turns; the seed holds ${seeded.turns} and ${seeded.conversationTurns}`)
  }
  if (index.segments.some((segment) => !segment.conversationTurns)) throw fail('checking the seeded positions', 'a segment ref carries no conversationTurns')
  if (!index.segments.some((segment) => segment.conversationTurns.before !== segment.firstTurn)) {
    throw fail('checking the seeded positions', 'every position equals its row index; the seed must hold system and tool rows before a later segment')
  }
  if (index.totalSegments < 4) throw fail('checking the seeded cut', `only ${index.totalSegments} segments; third-segment mid-session anchor needs at least 4 segments`)
  const thirdSegment = index.segments[2]
  const thirdSegmentBody = await segment(seeded.sessionId, thirdSegment.index, index.revision)
  const thirdPrompts = (thirdSegmentBody.turns ?? []).filter((turn) => turn.role === Role.User)
  if (thirdPrompts.length === 0) throw fail('checking the third segment', `segment ${thirdSegment.index} has no user prompt`)
  const thirdPrompt = thirdPrompts.at(-1)
  if (!thirdPrompt.displayNumber || Number(thirdPrompt.displayNumber) <= 1) {
    throw fail('checking the third segment display number', `expected session-wide served displayNumber > 1 on turn ${thirdPrompt.index}, got ${JSON.stringify(thirdPrompt.displayNumber)}`)
  }
  const thirdExpectedRailLabels = []
  // unstring-allow: endpoint-literal — pinned schema has no transcript window route member
  const thirdWindowRes = await fetch(`${ORIGIN}/api/v1/sessions/${seeded.sessionId}/transcript/window?anchor=${thirdPrompt.index}&span=10&revision=${encodeURIComponent(index.revision)}`)
  const thirdWindowBody = await thirdWindowRes.json()
  if (!thirdWindowRes.ok) throw fail('reading the third segment window', `${thirdWindowRes.status} ${JSON.stringify(thirdWindowBody)}`)
  for (const segIndex of thirdWindowBody.segments ?? []) {
    const segBody = await segment(seeded.sessionId, segIndex, index.revision)
    for (const turn of segBody.turns ?? []) {
      if (turn.role !== Role.User) continue
      if (!turn.displayNumber) throw fail('checking third segment window rail numbers', `user turn ${turn.index} lacks displayNumber`)
      thirdExpectedRailLabels.push(`#${turn.displayNumber}`)
    }
  }
  const actionParents = seeded.actionParents
  const actionSegments = actionParents.map((turn) => index.segments.find((candidate) => candidate.firstTurn <= turn && turn <= candidate.lastTurn))
  if (actionSegments.some((candidate) => !candidate) || actionSegments[0].index === actionSegments[1].index) {
    throw fail('checking the seeded action run', 'the action parents do not cross a segment boundary')
  }
  for (const [position, candidate] of actionSegments.entries()) {
    const body = await segment(seeded.sessionId, candidate.index)
    const turn = body.turns?.find((entry) => entry.index === actionParents[position])
    if (!turn?.toolCalls?.some((call) => call.id === `synthetic-tool-${actionParents[position] + 1}`)) {
      throw fail('reading the seeded action run', `segment ${candidate.index} did not serve its expected tool child`)
    }
  }
  const middle = index.segments[Math.floor(index.segments.length / 2)]
  const url = `${ORIGIN}/projects/${seeded.projectHash}/${seeded.sessionId}?turn=${middle.firstTurn}`
  const puppeteer = (await import(process.env.PUPPETEER_CORE || 'puppeteer-core')).default
  const browser = await puppeteer.launch({
    executablePath: CHROME,
    headless: true,
    args: ['--no-sandbox', '--disable-dev-shm-usage'],
  })
  // On a phone the button that labels a turn stands on the turn's own line: no line may be taller
  // for it, and it keeps its name, a finger's size and its place on the screen.
  const checkLabelButton = async (theme) => {
    const page = await browser.newPage()
    await page.setViewport({ ...PHONE, deviceScaleFactor: 2, isMobile: true, hasTouch: true })
    await page.evaluateOnNewDocument((value) => { localStorage.setItem('peasant-theme', value) }, theme)
    await page.goto(url, { waitUntil: 'networkidle0', timeout: 60_000 })
    await page.waitForSelector(`button[aria-label="${LABEL_BUTTON}"]`, { timeout: 30_000 })
    const read = () => page.$$eval('.txn-turnhead', (heads, name) => heads.flatMap((head) => {
      const button = head.querySelector(`button[aria-label="${name}"]`)
      if (!button) return []
      const { width, height, right } = button.getBoundingClientRect()
      return [{ turn: head.querySelector('.txn-turnnum')?.textContent ?? '', line: Math.round(head.getBoundingClientRect().height), width, height, right, word: button.innerText.trim() }]
    }), LABEL_BUTTON)
    const shown = await read()
    const hide = await page.addStyleTag({ content: `.txn-turnhead button[aria-label="${LABEL_BUTTON}"] { display: none !important; }` })
    const without = await read()
    await hide.evaluate((style) => style.remove())
    const step = `checking the label button on a phone in ${theme}`
    const taller = shown.filter((head, at) => head.line !== without[at].line).map((head) => head.turn)
    if (shown.length < 2) throw fail(step, `only ${shown.length} turn(s) offer the button`)
    if (taller.length > 0) throw fail(step, `${taller.length} of ${shown.length} turns are taller with the button: ${taller.slice(0, 5).join(', ')}`)
    for (const { turn, width, height, right, word } of shown) {
      if (word !== '') throw fail(step, `${turn} still prints ${JSON.stringify(word)}`)
      if (Math.min(width, height) < FINGER || right > PHONE.width) throw fail(step, `${turn}: the button is ${width}x${height} and ends at ${right}`)
    }
    const shot = resolve(OUT, `transcript-label-button-${theme}.png`)
    await page.screenshot({ path: shot })
    await page.close()
    return { path: shot, turns: shown.length }
  }
  const captures = []
  try {
    for (const theme of ['dark', 'light']) captures.push({ theme, labelButton: await checkLabelButton(theme) })
    for (const theme of ['dark', 'light']) {
      const page = await browser.newPage()
      await page.setViewport({ width: 1440, height: 1100, deviceScaleFactor: 1 })
      await page.evaluateOnNewDocument((value) => {
        localStorage.setItem('peasant-theme', value)
      }, theme)
      await page.goto(url, { waitUntil: 'networkidle0', timeout: 60_000 })
      await page.waitForSelector('[data-segment-mode="true"]', { timeout: 30_000 })
      const activeTheme = await page.$eval('html', (html) => html.getAttribute('data-theme'))
      if (activeTheme !== theme) throw fail(`confirming ${theme}`, `data-theme is ${activeTheme}`)
      try {
        await page.waitForFunction(() => {
          const nodes = document.querySelectorAll('[data-segment-boundary]')
          return nodes.length >= 2
            && [...nodes].some((node) => node.getAttribute('data-segment-boundary') === 'older')
            && [...nodes].some((node) => node.getAttribute('data-segment-boundary') === 'newer')
        }, { timeout: 45_000 })
      } catch (error) {
        const debug = await page.evaluate(() => ({
          mode: document.querySelector('[data-segment-mode]')?.getAttribute('data-segment-mode') ?? null,
          boundaries: document.querySelector('[data-segment-mode]')?.getAttribute('data-segment-boundaries') ?? null,
          text: document.body.innerText.slice(0, 800),
        }))
        throw fail(`waiting for both load-more boundaries in ${theme}`, `${error.message}; page=${JSON.stringify(debug)}`)
      }
      const viewer = await page.$('.txn-app')
      if (!viewer) throw fail(`capturing ${theme}`, 'the transcript viewer did not mount')
      // Read the header total and every boundary caption back from the page.
      // A range must end at or below the header total and be stated against it,
      // and the header total is the directory's.
      let positions = null
      const assertPositions = async () => {
        const read = await page.evaluate(() => ({
          header: document.querySelector('.txn-trace-count')?.textContent ?? '',
          captions: [...document.querySelectorAll('.txn-segboundary-caption')].map((node) => node.textContent ?? ''),
        }))
        const header = read.header.match(/^(?:[\d,]+ of )?([\d,]+) turns?$/)
        if (!header) throw fail(`reading ${theme} positions`, `the header ${JSON.stringify(read.header)} names no turn total`)
        const total = integer(header[1])
        if (total !== index.totalConversationTurns) throw fail(`reading ${theme} positions`, `the header total ${total} is not the directory's ${index.totalConversationTurns}`)
        if (read.captions.length < 2) throw fail(`reading ${theme} positions`, `expected both boundary captions, read ${JSON.stringify(read.captions)}`)
        const ranges = read.captions.map((caption) => {
          const range = caption.match(RANGE)
          if (!range) throw fail(`reading ${theme} positions`, `the caption ${JSON.stringify(caption)} names no conversation turn range`)
          const lower = integer(range[1])
          const upper = integer(range[2] ?? range[1])
          if (upper > total) throw fail(`reading ${theme} positions`, `${JSON.stringify(caption)} ends at ${upper}, past the header total ${total}`)
          if (integer(range[3]) !== total) throw fail(`reading ${theme} positions`, `${JSON.stringify(caption)} is stated against ${range[3]}, not the header total ${total}`)
          return { caption, lower, upper }
        })
        return { header: read.header, total, ranges }
      }
      // The outline rails collapse and reopen with a transition. A shot taken
      // part way shows a rail at a width no reader sees, so each shot waits
      // until no finite animation runs under the viewer and every rail keeps
      // the same box across two animation frames.
      const railWidths = {}
      const settle = async (step) => {
        try {
          await page.waitForFunction(() => new Promise((done) => {
            const root = document.querySelector('.txn-app')
            if (!root) return done(false)
            const boxes = () => JSON.stringify([...root.querySelectorAll('.txn-rail, .txn-rail-strip')].map((rail) => {
              const box = rail.getBoundingClientRect()
              return [box.left, box.width, box.height]
            }))
            const moving = () => root.getAnimations({ subtree: true }).some((animation) => (
              animation.playState === 'running' && Number.isFinite(animation.effect?.getComputedTiming().endTime)
            ))
            const first = boxes()
            requestAnimationFrame(() => requestAnimationFrame(() => done(!moving() && boxes() === first)))
          }), { timeout: 10_000, polling: 100 })
        } catch (error) {
          throw fail(`capturing ${theme} ${step}`, `the outline rails did not settle within 10s: ${error.message}`)
        }
        const outside = await page.$eval('.txn-app', (node) => {
          const box = node.getBoundingClientRect()
          if (box.left < 0 || box.top < 0 || box.right > innerWidth || box.bottom > innerHeight) {
            return { left: box.left, top: box.top, right: box.right, bottom: box.bottom, innerWidth, innerHeight, scrollX, scrollY }
          }
          return null
        })
        if (outside) throw fail(`capturing ${theme} ${step}`, `the transcript viewer does not fit the viewport, so a shot would lay the page out again (${JSON.stringify(outside)})`)
        railWidths[step] = await page.$$eval('.txn-app .txn-rail, .txn-app .txn-rail-strip', (rails) => rails.map((rail) => ({
          rail: rail.className,
          width: Math.round(rail.getBoundingClientRect().width),
        })))
      }
      const scrollInStream = async (targetSelector) => {
        await page.$eval(targetSelector, (element) => {
          const stream = element.closest('.txn-stream')
          if (!stream) {
            element.scrollIntoView({ block: 'center', inline: 'nearest' })
            return
          }
          const box = element.getBoundingClientRect()
          const host = stream.getBoundingClientRect()
          stream.scrollTop += (box.top + box.height / 2) - (host.top + host.height / 2)
        })
      }
      const edge = async (name) => {
        const selector = `[data-segment-boundary="${name}"]`
        await scrollInStream(selector)
        await pause(200)
        const visible = await page.$eval(selector, (boundary) => {
          const rect = boundary.getBoundingClientRect()
          const label = boundary.querySelector('.txn-segboundary-caption')
          const caption = label?.textContent ?? ''
          const button = boundary.querySelector('button')
          const unobscured = (element) => {
            if (!element) return false
            const box = element.getBoundingClientRect()
            const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2)
            return !!hit && (element === hit || element.contains(hit))
          }
          return rect.top >= 0 && rect.bottom <= innerHeight && rect.width > 0 && rect.height > 0
            && /^turns? [\d,]+(?:–[\d,]+)? of [\d,]+$/.test(caption)
            && unobscured(label) && unobscured(button)
        })
        if (!visible) throw fail(`capturing ${theme} ${name}`, 'the boundary, its conversation turn range, or the load control is not visible')
        positions = await assertPositions()
        await settle(name)
        const path = resolve(OUT, `transcript-segments-${theme}-${name}.png`)
        await viewer.screenshot({ path, ...IN_VIEWPORT })
        return path
      }
      const older = await edge('older')
      const newer = await edge('newer')
      // The seed's lone tool-only replies each form an action group of their
      // own, so the run under test is found by its content, not by position.
      let actionGroup = null
      for (const group of await page.$$('.txn-modelactions')) {
        const head = await group.$('.txn-modelactions-head')
        if (head && await head.evaluate((node) => node.getAttribute('aria-expanded')) !== 'true') await head.click()
        if (await group.evaluate((node) => (node.textContent ?? '').includes('segment-action-32'))) {
          actionGroup = group
          break
        }
      }
      if (!actionGroup) throw fail(`capturing ${theme} actions`, 'the action run that crosses a segment boundary did not mount')
      const evidence = await actionGroup.evaluate((group) => ({
        text: group.textContent,
        rows: group.querySelectorAll('.txn-toolcall').length,
      }))
      if (evidence.rows !== 11 || !evidence.text.includes('segment-action-32') || !evidence.text.includes('segment-action-52')) {
        throw fail(`capturing ${theme} actions`, `the mounted run did not group both segments: ${JSON.stringify(evidence)}`)
      }
      await actionGroup.evaluate((group) => {
        const stream = group.closest('.txn-stream')
        if (!stream) {
          group.scrollIntoView({ block: 'center', inline: 'nearest' })
          return
        }
        const box = group.getBoundingClientRect()
        const host = stream.getBoundingClientRect()
        stream.scrollTop += (box.top + box.height / 2) - (host.top + host.height / 2)
      })
      await pause(200)
      await settle('actions')
      const actions = resolve(OUT, `transcript-segments-${theme}-actions.png`)
      await viewer.screenshot({ path: actions, ...IN_VIEWPORT })
      const path = resolve(OUT, `transcript-segments-${theme}.png`)
      await run('magick', [older, newer, '-append', path])
      const boundaries = await page.$$eval('[data-segment-boundary]', (nodes) => nodes.map((node) => node.getAttribute('data-segment-boundary')))
      // Open at a mid-session ?turn= anchor on a prompt in the third segment and verify
      // the prompt shows its session-wide served number and the user turns rail labels are
      // strictly ascending with no repeated label.
      const thirdAnchorUrl = `${ORIGIN}/projects/${seeded.projectHash}/${seeded.sessionId}?turn=${thirdPrompt.index}`
      await page.goto(thirdAnchorUrl, { waitUntil: 'networkidle0', timeout: 60_000 })
      await page.waitForSelector('[data-segment-mode="true"]', { timeout: 30_000 })
      await page.waitForFunction(() => document.querySelectorAll('[data-segment-boundary]').length >= 1, { timeout: 45_000 })
      const expandRail = await page.$('.txn-app [aria-label="expand user turns outline"]')
      if (expandRail && await expandRail.evaluate((node) => node.offsetParent !== null)) {
        await expandRail.click()
      }
      await page.waitForSelector(`article[data-turn="${thirdPrompt.index}"] .txn-turnnum`, { timeout: 30_000 })
      const thirdAnchorCheck = await page.evaluate((wantTurnIndex) => {
        const card = document.querySelector(`article[data-turn="${wantTurnIndex}"]`)
        const turnLabel = (card?.querySelector('.txn-turnnum')?.textContent ?? '').replace(/\s+/g, '')
        const railLabels = [...document.querySelectorAll('.txn-rail-left .txn-rail-turns .txn-rail-turn-top b')]
          .map((node) => (node.textContent ?? '').replace(/\s+/g, ''))
        return { turnLabel, railLabels }
      }, thirdPrompt.index)
      const wantThirdLabel = `#${thirdPrompt.displayNumber}`
      if (thirdAnchorCheck.turnLabel !== wantThirdLabel) {
        throw fail(`verifying third-segment anchor label in ${theme}`, `turn ${thirdPrompt.index} shows ${JSON.stringify(thirdAnchorCheck.turnLabel)}, want ${JSON.stringify(wantThirdLabel)}`)
      }
      if (JSON.stringify(thirdAnchorCheck.railLabels) !== JSON.stringify(thirdExpectedRailLabels)) {
        throw fail(`verifying third-segment user turns rail in ${theme}`, `rail shows ${JSON.stringify(thirdAnchorCheck.railLabels)}, want ${JSON.stringify(thirdExpectedRailLabels)}`)
      }
      if (new Set(thirdAnchorCheck.railLabels).size !== thirdAnchorCheck.railLabels.length) {
        throw fail(`verifying third-segment user turns rail uniqueness in ${theme}`, `repeated label in ${JSON.stringify(thirdAnchorCheck.railLabels)}`)
      }
      const railNums = thirdAnchorCheck.railLabels.map((label) => {
        const match = /^#(\d+)$/.exec(label)
        if (!match) throw fail(`verifying third-segment user turns rail format in ${theme}`, `unexpected rail label ${JSON.stringify(label)}`)
        return Number(match[1])
      })
      if (!railNums.every((value, idx) => idx === 0 || value > railNums[idx - 1])) {
        throw fail(`verifying third-segment user turns rail order in ${theme}`, `rail labels are not strictly ascending: ${JSON.stringify(thirdAnchorCheck.railLabels)}`)
      }
      await scrollInStream(`article[data-turn="${thirdPrompt.index}"]`)
      await pause(200)
      await settle('third-anchor')
      const thirdAnchorShot = resolve(OUT, `transcript-segments-${theme}-third-anchor.png`)
      await (await page.$('.txn-app')).screenshot({ path: thirdAnchorShot, ...IN_VIEWPORT })
      // The home session list, served by the same binary from the same store.
      // The session holds more folded turns than conversation turns, and the
      // list prints the conversation count.
      await page.goto(`${ORIGIN}/`, { waitUntil: 'networkidle0', timeout: 60_000 })
      const listTheme = await page.$eval('html', (html) => html.getAttribute('data-theme'))
      if (listTheme !== theme) throw fail(`confirming ${theme} on the session list`, `data-theme is ${listTheme}`)
      let listed
      try {
        const handle = await page.waitForFunction((want) => {
          for (const row of document.querySelectorAll('tbody tr')) {
            const cells = [...row.querySelectorAll('td')].map((cell) => cell.textContent?.trim() ?? '')
            if (cells.includes(want)) return cells
          }
          return null
        }, { timeout: 30_000 }, String(seeded.conversationTurns))
        listed = await handle.jsonValue()
      } catch (error) {
        const text = await page.evaluate(() => document.body.innerText.slice(0, 1200))
        throw fail(`reading the ${theme} session list`, `no row prints ${seeded.conversationTurns} turns: ${error.message}; page=${JSON.stringify(text)}`)
      }
      if (listed.includes(String(seeded.turns))) throw fail(`reading the ${theme} session list`, `the row also prints the folded turn count ${seeded.turns}: ${JSON.stringify(listed)}`)
      const list = resolve(OUT, `session-list-${theme}.png`)
      await page.screenshot({ path: list })
      captures.push({ theme, path, older, newer, actions, thirdAnchor: { path: thirdAnchorShot, segment: thirdSegment.index, turn: thirdPrompt.index, turnLabel: thirdAnchorCheck.turnLabel, railLabels: thirdAnchorCheck.railLabels }, list, listed, positions, railWidths, actionSegments: actionSegments.map((segment) => segment.index), boundaries, turn: middle.firstTurn, segments: index.totalSegments })
      await page.close()
    }
  } finally {
    await browser.close()
  }
  const head = (await run('git', ['rev-parse', 'HEAD'])).stdout.trim()
  const dirty = (await run('git', ['status', '--porcelain', '--untracked-files=no'])).stdout.trim() !== ''
  const report = { origin: ORIGIN, head, dirty, provenance, directory: { totalTurns: index.totalTurns, totalConversationTurns: index.totalConversationTurns, segments: index.segments }, seeded: { sessionId: seeded.sessionId, projectHash: seeded.projectHash }, captures }
  writeFileSync(resolve(OUT, 'report.json'), `${JSON.stringify(report, null, 2)}\n`)
  console.log(JSON.stringify(report, null, 2))
} catch (error) {
  console.error(serverLog)
  failure = error
}
let keepRoot = false
if (server) {
  try {
    await stopOwnedServer(server, { what: 'the transcript-segment server', retained: owned.root })
  } catch (error) {
    console.error(`transcript segment capture cleanup failed: ${error.message}`)
    failure ??= error
    keepRoot = true
  }
} else if (startAttempted) {
  // The start failed after a child may have been spawned; keep the root rather than remove files
  // under a process that may still be alive.
  keepRoot = true
  console.error(`The transcript segment capture did not start its server; the sandbox ${owned.root} was kept in case its child is still alive.`)
}
if (!keepRoot) rmSync(owned.root, { recursive: true, force: true })
if (failure) throw failure
