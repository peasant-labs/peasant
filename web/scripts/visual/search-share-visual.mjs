/* Real-binary mounted evidence for the Command Palette search annotations and /share hierarchy.
 * The browser intercepts only the already-defined private discovery, search, sessions, config, and
 * project-summary responses; route, shell, components, navigation, and selection code remain real.
 * Usage: node search-share-visual.mjs [--self-test]
 */
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, readFileSync, readdirSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import YAML from 'yaml'
import { SurfaceGate } from './surface-gate.mjs'
import { applyDeterminism } from './determinism.mjs'
import { ownedServerSandbox } from './lib/owned-server-sandbox.mjs'
import { startOwnedServer } from './lib/owned-server-start.mjs'
import { groupedSyncPayload } from './grouped-sync-payload.mjs'

const HERE = dirname(fileURLToPath(import.meta.url))
const REPO = resolve(HERE, '../../..')
const WEB = join(REPO, 'web')
const BIN = join(REPO, 'peasant')
const OUT = process.env.CAPTURES || join(HERE, 'review-capture', 'search-share')
const PORT = process.env.PEASANT_SEARCH_SHARE_PORT || '8718'
const ORIGIN = `http://localhost:${PORT}`
const CHROME = process.env.CHROME_PATH
const FIXTURE = join(HERE, 'testdata/search-share.yaml')
const FEATURE_BYTES = Object.freeze({
  search: ['data-search-annotation', 'search-detail'],
  // `share-helper-tree-scroll` is the marker the nested-helper-disclosure fix
  // introduces; an export that predates that fix carries the other share bytes
  // but not this one, so a stale build can no longer satisfy provenance.
  share: ['share-project-toggle', 'select repository location', 'select branch', 'omitted projectHash', 'session-groups/', 'share-helper-tree-scroll'],
  discoveryRoute: '/api/v1/web/discovery',
})
const THEMES = ['dark', 'light']
const VIEWPORTS = [{ id: 'desktop', width: 1440, height: 1000 }, { id: 'mobile', width: 390, height: 844 }]
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
const fail = (message, exit = false) => {
  const detail = `Search/share visual harness failed: ${message}`
  if (exit) { console.error(`ERROR [search-share-visual] ${detail}`); process.exit(2) }
  throw new Error(detail)
}

function filesBelow(directory) {
  if (!existsSync(directory)) return []
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name)
    return entry.isDirectory() ? filesBelow(path) : [path]
  })
}
function readFixture() {
  const document = YAML.parseDocument(readFileSync(FIXTURE, 'utf8'), { strict: true, uniqueKeys: true })
  if (document.errors.length) fail(`fixture ${relative(REPO, FIXTURE)} is invalid: ${document.errors.map((e) => e.message).join('; ')}`)
  const fixture = document.toJS()
  const projectHashesValid = fixture.sessions.every((session) => typeof session.projectHash === 'string' && /^[a-f0-9]{64}$/.test(session.projectHash))
  if (fixture.marker !== undefined || fixture.search.results.length < 2 || fixture.sessions.length < 4 || fixture.discovery.length !== fixture.sessions.length || !projectHashesValid) {
    fail('fixture must omit feature markers, contain two search rows, four sessions with canonical projectHash values, and one discovery row per session')
  }
  // Every session helper group must have a scoped member page to expand, and the
  // corpus may not reuse a transcript id across pages.
  const helperMembers = fixture.helperMembers ?? {}
  const helperScopes = fixture.sessions.flatMap((session) => (session.helperGroups ?? []).map((group) => group.memberScope))
  if (helperScopes.some((scope) => !Array.isArray(helperMembers[scope]))) fail('every session helper group needs a helperMembers page keyed by its memberScope')
  const helperIds = Object.values(helperMembers).flat().map((member) => member.id)
  if (new Set(helperIds).size !== helperIds.length) fail('helperMembers may not reuse a transcript id across scopes')
  return fixture
}
function assertProvenance() {
  const chunks = join(WEB, 'out/_next/static/chunks')
  if (!existsSync(BIN) || !existsSync(chunks)) fail(`missing ${relative(REPO, BIN)} or exported chunks; run make build in this worktree first`)
  const javascript = filesBelow(chunks).filter((path) => path.endsWith('.js')).map((path) => ({ path, content: readFileSync(path, 'utf8') }))
  const featureChunks = Object.entries(FEATURE_BYTES).filter(([name]) => name !== 'discoveryRoute').map(([name, signatures]) => {
    const match = javascript.find(({ content }) => signatures.every((signature) => content.includes(signature)))
    return { name, signatures, match }
  })
  const binary = readFileSync(BIN)
  const missingBinaryBytes = Object.values(FEATURE_BYTES).flat().filter((signature) => !binary.includes(Buffer.from(signature)))
  const missingChunks = featureChunks.filter(({ match }) => !match).map(({ name }) => name)
  if (missingChunks.length || missingBinaryBytes.length || !binary.includes(Buffer.from(FEATURE_BYTES.discoveryRoute))) {
    fail(`stale provenance: missing shipped feature chunks=${missingChunks.join(',') || 'none'}, missing binary bytes=${missingBinaryBytes.join(',') || 'none'}, discoveryRoute=${binary.includes(Buffer.from(FEATURE_BYTES.discoveryRoute))}; rebuild this exact worktree`)
  }
  return featureChunks.map(({ name, signatures, match }) => ({ name, signatures, path: match.path }))
}
function response(body) { return { status: 200, contentType: 'application/json', body: JSON.stringify(body) } }
const VISUAL_PROJECT_HASH = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
// The palette reads the opt-in grouped search view. Each flat fixture hit
// becomes the owner transcript's own match, exactly how the grouped route
// carries an ordinary result; the palette flattens it back for annotations.
// A result's session is the fixture session of the same id, which names its
// title and date.
function sessionTitle(fixture, id) { return fixture.sessions.find((session) => session.id === id)?.preview }
function groupedSearchEnvelope(fixture) {
  const results = Array.isArray(fixture.search?.results) ? fixture.search.results : []
  return {
    items: results.map((result) => ({
      kind: 'transcript',
      transcript: {
        session: {
          id: result.sessionId,
          harness: 'codex',
          startTime: fixture.sessions.find((session) => session.id === result.sessionId)?.startTime ?? '2026-06-01T09:00:00Z',
          preview: sessionTitle(fixture, result.sessionId),
          durationMins: 1,
          turnCount: 1,
          totalTokens: 1,
          toolCallCount: 0,
          project: result.project,
          projectHash: result.projectHash,
        },
        matches: [result],
      },
      helperGroups: [],
    })),
    nextItems: [],
    page: 1,
    perPage: 25,
    revision: 'visual-fixture',
    total: results.length,
    ordinarySessionTotal: results.length,
    helperThreadTotal: 0,
  }
}

// One scoped helper-member page, replayed from the fixture's exact scope. A
// member may itself anchor a nested group, which the mounted chooser mounts
// recursively with its own independent paging state.
function helperMembersPayload(fixture, scope) {
  const rows = (fixture.helperMembers || {})[scope] || []
  const members = rows.map((row) => ({
    kind: 'transcript',
    transcript: {
      session: {
        id: row.id,
        harness: 'codex',
        startTime: '2026-02-24T09:15:00Z',
        durationMins: 5,
        totalTokens: 1000,
        turnCount: row.turnCount,
        toolCallCount: 1,
        project: 'peasant-labs/engine',
        projectHash: VISUAL_PROJECT_HASH,
        preview: row.preview,
      },
      sync: {
        id: row.id,
        harness: 'codex',
        projectName: 'peasant-labs/engine',
        projectHash: VISUAL_PROJECT_HASH,
        hostSlug: 'visual-host',
        startTime: '2026-02-24T09:15:00Z',
        durationMs: 300000,
        totalTokens: 1000,
        turnCount: row.turnCount,
        model: 'visual-model',
        syncStatus: row.syncStatus,
        previouslyPushed: row.syncStatus === 'synced' || row.syncStatus === 'updated',
      },
    },
    helperGroups: (row.helperGroups || []).map((group) => ({ ...group, purpose: 'helper_review' })),
  }))
  return { members, page: 1, perPage: 25, revision: 'visual-fixture', nextItems: [], total: members.length }
}
function installMocks(page, fixture, diagnostics) {
  page.on('request', (request) => {
    const url = new URL(request.url())
    if (url.origin !== ORIGIN) return void request.continue().catch((e) => diagnostics.push(e.message))
    if (url.pathname === '/api/v1/config/mock') return void request.respond(response({ enabled: false })).catch((e) => diagnostics.push(e.message))
    if (url.pathname === '/api/v1/projects/summary') return void request.respond(response({ projects: [{ project: 'peasant-labs/engine', projectHash: VISUAL_PROJECT_HASH, sessions: 4 }] })).catch((e) => diagnostics.push(e.message))
    if (url.pathname === '/api/v1/search') return void request.respond(response(groupedSearchEnvelope(fixture))).catch((e) => diagnostics.push(e.message))
    if (url.pathname === '/api/v1/sync/sessions') return void request.respond(response(groupedSyncPayload(fixture.sessions))).catch((e) => diagnostics.push(e.message))
    if (url.pathname === '/api/v1/sessions') {
      if (url.searchParams.get('view') === 'grouped') return void request.respond(response({ items: [], page: 1, limit: 20, totalItems: 0, ordinarySessionTotal: 0, helperThreadTotal: 0 })).catch((e) => diagnostics.push(e.message))
      return void request.respond(response({ sessions: fixture.sessions })).catch((e) => diagnostics.push(e.message))
    }
    if (url.pathname === '/api/v1/web/discovery') return void request.respond(response({ items: fixture.discovery })).catch((e) => diagnostics.push(e.message))
    if (url.pathname.startsWith('/api/v1/session-groups/')) return void request.respond(response(helperMembersPayload(fixture, url.searchParams.get('scope') || ''))).catch((e) => diagnostics.push(e.message))
    return void request.continue().catch((e) => diagnostics.push(e.message))
  })
}
async function wait(page, selector, label, visible = true) {
  const element = await page.waitForSelector(selector, { ...(visible ? { visible: true } : {}), timeout: 15000 }).catch(() => null)
  if (!element) fail(`${label}: selector ${selector} never mounted`)
  return element
}
async function assertCommon(page, theme, label) {
  const result = await page.evaluate((expected) => {
    const body = document.body.getBoundingClientRect()
    return { theme: document.documentElement.getAttribute('data-theme'), body: { width: body.width, height: body.height }, font: getComputedStyle(document.body).fontFamily }
  }, theme)
  if (result.theme !== theme || result.body.width < 100 || result.body.height < 100 || !/Atkinson/i.test(result.font)) fail(`${label}: chrome/theme/font probe ${JSON.stringify(result)}`)
}
async function capture(page, gate, file, selector, label) {
  mkdirSync(dirname(file), { recursive: true })
  const element = await wait(page, selector, label)
  const box = await element.boundingBox()
  if (!box || box.width < 4 || box.height < 4) fail(`${label}: blank or zero-sized ${selector}`)
  await element.screenshot({ path: file, captureBeyondViewport: true })
  await gate.assert(label, file, { sel: selector, where: 'search-share-visual.mjs' })
}
async function runSurface(page, fixture, theme, viewport, kind, gate) {
  const diagnostics = []
  page.removeAllListeners('request')
  await page.setViewport({ width: viewport.width, height: viewport.height, deviceScaleFactor: 1 })
  await page.evaluateOnNewDocument((value) => { localStorage.setItem('peasant-theme', value); document.documentElement.setAttribute('data-theme', value); document.documentElement.setAttribute('data-tb-theme', value) }, theme)
  await page.setRequestInterception(true)
  installMocks(page, fixture, diagnostics)
  const path = kind === 'share' ? '/share/' : '/'
  const responsePage = await page.goto(`${ORIGIN}${path}`, { waitUntil: 'domcontentloaded' })
  if (responsePage?.status() !== 200) fail(`${theme}/${viewport.id}/${kind}: HTTP ${responsePage?.status()}`)
  if (theme === 'light') await page.evaluate(() => { document.documentElement.setAttribute('data-theme', 'light'); document.documentElement.setAttribute('data-tb-theme', 'light') })
  await assertCommon(page, theme, `${theme}/${viewport.id}/${kind}`)
  if (kind === 'search') {
    await pause(500)
    await page.keyboard.down('Control')
    await page.keyboard.press('k')
    await page.keyboard.up('Control')
    await wait(page, '[role="dialog"][aria-label="Command palette"]', 'command palette')
    const input = await wait(page, '[role="combobox"]', 'command palette input')
    await input.type(fixture.search.query)
    await page.waitForFunction(() => {
      const options = [...document.querySelectorAll('[role="option"]')]
      return options.length >= 2 && options.every((option) => option.querySelector('[data-search-annotation="true"]')?.textContent?.trim())
    }, { timeout: 10000 })
    const activeButton = await page.waitForSelector('[role="option"][aria-selected="true"] button', { visible: true, timeout: 10000 })
    await activeButton.focus()
    const probe = await page.evaluate(() => {
      const options = [...document.querySelectorAll('[role="option"]')]
      const viewport = { width: window.innerWidth, height: window.innerHeight }
      const annotationGeometry = options.map((option) => {
        const annotation = option.querySelector('[data-search-annotation="true"]')
        const box = annotation?.getBoundingClientRect()
        const style = annotation ? getComputedStyle(annotation) : null
        const clippingAncestors = []
        for (let ancestor = annotation?.parentElement; ancestor; ancestor = ancestor.parentElement) {
          const ancestorStyle = getComputedStyle(ancestor)
          if (['hidden', 'clip', 'scroll', 'auto'].includes(ancestorStyle.overflow) || ['hidden', 'clip', 'scroll', 'auto'].includes(ancestorStyle.overflowX) || ['hidden', 'clip', 'scroll', 'auto'].includes(ancestorStyle.overflowY)) {
            const ancestorBox = ancestor.getBoundingClientRect()
            clippingAncestors.push({ tag: ancestor.tagName, className: ancestor.className, within: box && box.left >= ancestorBox.left && box.right <= ancestorBox.right && box.top >= ancestorBox.top && box.bottom <= ancestorBox.bottom, ancestor: { left: ancestorBox.left, right: ancestorBox.right, top: ancestorBox.top, bottom: ancestorBox.bottom }, box: box && { left: box.left, right: box.right, top: box.top, bottom: box.bottom } })
          }
        }
        const onscreen = box && box.left >= 0 && box.top >= 0 && box.right <= viewport.width && box.bottom <= viewport.height
        return {
          visible: !!annotation && !!box && box.width > 0 && box.height > 0,
          unclipped: !!onscreen && clippingAncestors.every((ancestor) => ancestor.within) && style?.overflow !== 'hidden' && style?.overflowX !== 'hidden' && style?.overflowY !== 'hidden',
          clippingAncestors,
          text: annotation?.textContent?.trim() || '',
        }
      })
      const active = options.filter((o) => o.getAttribute('aria-selected') === 'true').length
      const row = document.querySelector('[role="option"][aria-selected="true"] button')
      const focused = document.activeElement === row
      const focusStyle = row ? getComputedStyle(row) : null
      const descriptions = options.map((o) => {
        const button = o.querySelector('button')
        const id = button?.getAttribute('aria-describedby')
        const description = id ? document.getElementById(id) : null
        const box = description?.getBoundingClientRect()
        return { text: description?.textContent?.trim() || '', visible: !!box && box.width > 0 && box.height > 0 }
      })
      return {
        annotationGeometry,
        titles: options.map((option) => option.querySelector('[data-testid="command-label"]')?.firstElementChild?.textContent?.trim() || ''),
        active,
        focused,
        focusStyle: { outlineStyle: focusStyle?.outlineStyle, outlineWidth: focusStyle?.outlineWidth, outlineColor: focusStyle?.outlineColor },
        descriptions,
        rowOverflow: row ? row.scrollWidth > row.clientWidth : false,
      }
    })
    if (!probe.annotationGeometry.every((annotation) => annotation.visible && annotation.unclipped && annotation.text) || !fixture.search.results.every((result) => probe.titles.includes(sessionTitle(fixture, result.sessionId))) || !probe.descriptions.every((description) => description.visible && description.text.includes('engine') && /20\d\d/.test(description.text)) || probe.active !== 1 || !probe.focused || probe.focusStyle.outlineStyle === 'none' || probe.focusStyle.outlineWidth === '0px' || probe.focusStyle.outlineColor === 'rgba(0, 0, 0, 0)' || probe.rowOverflow) fail(`${theme}/${viewport.id}/search: annotation/focus probe ${JSON.stringify(probe)}`)
    await capture(page, gate, join(OUT, theme, viewport.id, 'search.png'), '[role="dialog"][aria-label="Command palette"]', `${theme}/${viewport.id}/search`)
  } else {
    await wait(page, '[aria-label="choose sessions to publish"]', 'share chooser')
    // Toggle the target session through its real checkbox so the production
    // onChange path (selection Set + tri-state cascade) runs, then wait for it to
    // commit before probing. On the narrow viewport this row sits below the fold
    // and a coordinate click is scroll-flaky, so drive the element's own click
    // (the production handler, not a synthesized selection) for a stable setup.
    await wait(page, '[aria-label="select session sess-visual-share-003"]', 'share session checkbox', false)
    await page.$eval('[aria-label="select session sess-visual-share-003"]', (input) => input.click())
    await page.waitForFunction(() => document.querySelector('[aria-label="select session sess-visual-share-003"]')?.checked === true, { timeout: 10000 }).catch(() => fail('share: selecting session sess-visual-share-003 never registered'))
    await page.focus('[aria-label="select branch feat/retry-observability"]')
    // The mixed mark is drawn after the click's render, so wait for it to paint.
    await page.waitForFunction(() => {
      const box = document.querySelector('[aria-label="select project engine"]')
      return box?.indeterminate && getComputedStyle(box, '::after').opacity === '1'
    }, { timeout: 5000 }).catch(() => fail('share: the project checkbox never drew its mixed mark'))
    const probe = await page.evaluate(() => {
      const chooser = document.querySelector('[aria-label="choose sessions to publish"]')
      const labels = [...chooser.querySelectorAll('[aria-label^="project "]')].map((e) => e.getAttribute('aria-label'))
      const locations = [...chooser.querySelectorAll('[aria-label^="repository location "]')].map((e) => e.getAttribute('aria-label'))
      const branches = [...chooser.querySelectorAll('[aria-label^="branch "]')].map((e) => e.getAttribute('aria-label'))
      const boxes = [...chooser.querySelectorAll('input[type="checkbox"]')]
      const hierarchyBoxes = [...chooser.querySelectorAll('[aria-label^="select project "], [aria-label^="select repository location "], [aria-label^="select branch "]')]
      const focusedBox = chooser.querySelector('[aria-label="select branch feat/retry-observability"]')
      const disabled = boxes.filter((box) => box.disabled).length
      const selected = boxes.filter((box) => box.checked).length
      const toolbar = document.querySelector('.share-choose-tally button')
      const focusStyle = focusedBox ? getComputedStyle(focusedBox) : null
      const glyphs = hierarchyBoxes.filter((box) => box.dataset.indeterminate === 'true')
      const glyph = glyphs[0]
      const glyphStyle = glyph ? getComputedStyle(glyph, '::after') : null

      return { labels, locations, branches, checkboxes: boxes.length, hierarchyMixed: hierarchyBoxes.filter((box) => box.indeterminate && box.getAttribute('aria-checked') === 'mixed').length, disabled, selected, toolbar: toolbar?.textContent?.trim(), overflow: chooser.scrollWidth > chooser.clientWidth, focused: document.activeElement === focusedBox, focus: focusStyle?.outlineStyle, focusWidth: focusStyle?.outlineWidth, focusColor: focusStyle?.outlineColor, glyphs: glyphs.length, glyph: { opacity: glyphStyle?.opacity, width: glyphStyle?.width, height: glyphStyle?.height, background: glyphStyle?.borderBottomColor } }
    })
    if (probe.labels.length !== 1 || probe.locations.length !== 3 || probe.branches.length !== 3 || probe.checkboxes !== 11 || probe.selected !== 1 || probe.hierarchyMixed !== 3 || probe.glyphs !== 3 || probe.toolbar !== 'select all' || probe.overflow || !probe.focused || probe.focusWidth === '0px' || probe.focusColor === 'rgba(0, 0, 0, 0)' || probe.glyph.opacity !== '1' || probe.glyph.width === '0px' || probe.glyph.height === '0px' || probe.glyph.background === 'rgba(0, 0, 0, 0)') fail(`${theme}/${viewport.id}/share: hierarchy/state/focus/mixed-glyph probe ${JSON.stringify(probe)}`)

    // Live-DOM footer containment: the wizard body owns the Choose-list scroll,
    // so the normal-flow action footer must sit BELOW that scroll region and the last
    // row must be reachable, fully visible, above the footer — no row, checkbox
    // or text ever renders under the footer in the mounted page.
    const footing = await page.evaluate(() => {
      const rect = (el) => { const b = el.getBoundingClientRect(); return { top: b.top, bottom: b.bottom, left: b.left, right: b.right } }
      const body = document.querySelector('.swz-body')
      const foot = document.querySelector('.swz-foot')
      const chooser = document.querySelector('[aria-label="choose sessions to publish"]')
      if (!body || !foot || !chooser) return { ok: false, why: 'missing body/foot/chooser' }
      const lastInput = [...chooser.querySelectorAll('[aria-label^="select session "]')].pop()
      const lastRow = lastInput.closest('h2, h3, h4, .px-4') || lastInput.parentElement
      const measureAt = (scrollTop) => {
        body.scrollTop = scrollTop
        const b = rect(body), f = rect(foot)
        // a row counts as "under the footer" only if its VISIBLE part (clipped
        // to the scroll viewport) intersects the footer band
        const visibleIntersectsFoot = (el) => {
          const r = el.getBoundingClientRect()
          const top = Math.max(r.top, b.top), bottom = Math.min(r.bottom, b.bottom)
          return bottom > top && bottom > f.top + 0.5 && top < f.bottom
        }
        const rows = [...chooser.querySelectorAll('[aria-label^="select project "], [aria-label^="select repository location "], [aria-label^="select branch "], [aria-label^="select session "]')].map((i) => i.closest('h2, h3, h4, .px-4') || i.parentElement)
        return {
          bodyBottom: +b.bottom.toFixed(1), footTop: +f.top.toFixed(1),
          scrollRegionAboveFoot: b.bottom <= f.top + 1,
          rowsUnderFoot: rows.filter(visibleIntersectsFoot).length,
        }
      }
      const top = measureAt(0)
      const bottom = measureAt(body.scrollHeight)
      const lr = rect(lastRow), b = rect(body), f = rect(foot)
      const sessionRows = [...chooser.querySelectorAll('[aria-label^="select session "]')].map((input) => input.closest('.px-4') || input.parentElement)
      const intersectsFooter = (element) => {
        const row = rect(element)
        return row.bottom > f.top + 0.5 && row.top < f.bottom
      }
      return {
        ok: true, top, bottom,
        lastRowVisibleAboveFoot: lr.top >= b.top - 1 && lr.bottom <= b.bottom + 1 && lr.bottom <= f.top + 1,
        sessionRowsIntersectingFooter: sessionRows.filter(intersectsFooter).length,
        bodyScrolls: body.scrollHeight > body.clientHeight + 1,
      }
    })
    if (!footing.ok) fail(`${theme}/${viewport.id}/share: footer containment probe ${JSON.stringify(footing)}`)
    for (const [where, m] of [['top', footing.top], ['bottom', footing.bottom]]) {
      if (!m.scrollRegionAboveFoot) fail(`${theme}/${viewport.id}/share: scroll region bottom ${m.bodyBottom} overlaps the normal-flow footer top ${m.footTop} (scroll=${where})`)
      if (m.rowsUnderFoot !== 0) fail(`${theme}/${viewport.id}/share: ${m.rowsUnderFoot} hierarchy row(s) render under the footer (scroll=${where})`)
    }
    if (!footing.lastRowVisibleAboveFoot) fail(`${theme}/${viewport.id}/share: the last row is not fully visible above the footer when scrolled to the bottom`)
    if (footing.sessionRowsIntersectingFooter !== 0) fail(`${theme}/${viewport.id}/share: ${footing.sessionRowsIntersectingFooter} session row(s) intersect the footer bounding box`)

    // Capture the unmodified bounded production view at the verified bottom
    // position. Evidence must show the same scroll and footer geometry users see.
    await pause(120)
    await capture(page, gate, join(OUT, theme, viewport.id, 'share.png'), 'main', `${theme}/${viewport.id}/share`)

    // Preserve a second explicit bounded-list artifact for reviewers.
    await pause(120)
    await page.evaluate(() => { const b = document.querySelector('.swz-body'); if (b) b.scrollTop = b.scrollHeight })
    await pause(150)
    mkdirSync(join(OUT, theme, viewport.id), { recursive: true })
    await page.screenshot({ path: join(OUT, theme, viewport.id, 'share-list.png') })

    // Nested helper disclosure evidence: expand the owner's saved-helper group,
    // then the nested group its member anchors, and select the nested member.
    // The two groups are independent scopes, and the nested selection must stay
    // an explicit transcript id with no owner or parent widening.
    await page.evaluate(() => { const b = document.querySelector('.swz-body'); if (b) b.scrollTop = 0 })
    const ownerTrigger = '[data-group-id="hg_visual_owner1"] button[aria-expanded]'
    await wait(page, ownerTrigger, 'share helper group trigger', false)
    await page.$eval(ownerTrigger, (el) => el.click())
    await wait(page, '[data-thread-id="sess-visual-helper-001"]', 'share helper member', false)
    const nestedTrigger = '[data-thread-id="sess-visual-helper-001"] [data-group-id="hg_visual_child1"] button[aria-expanded]'
    await wait(page, nestedTrigger, 'share nested helper trigger', false)
    await page.$eval(nestedTrigger, (el) => el.click())
    await wait(page, '[data-thread-id="sess-visual-helper-003"]', 'share nested helper member', false)
    await page.$eval('[data-thread-id="sess-visual-helper-003"] input[type="checkbox"]', (el) => el.click())
    await page.waitForFunction(() => document.querySelector('[data-thread-id="sess-visual-helper-003"] input[type="checkbox"]')?.checked === true, { timeout: 10000 }).catch(() => fail('share: nested helper selection never registered'))
    // The nested disclosure must stay reachable inside the bounded chooser: the
    // tree may scroll horizontally in its own column, but it must never widen
    // the chooser or push the member control out of the left edge.
    const nestedFit = await page.evaluate(() => {
      const chooser = document.querySelector('[aria-label="choose sessions to publish"]')
      const row = document.querySelector('[data-thread-id="sess-visual-helper-003"]')
      const control = row?.querySelector('input[type="checkbox"]')
      const scroller = row?.closest('.share-helper-tree-scroll')
      if (!chooser || !row || !control) return { ok: false, why: 'nested row or chooser missing' }
      const chooserRect = chooser.getBoundingClientRect()
      const controlRect = control.getBoundingClientRect()
      return {
        ok: true,
        chooserOverflow: chooser.scrollWidth - chooser.clientWidth,
        controlLeftOverflow: chooserRect.left - controlRect.left,
        controlWidth: controlRect.width,
        inScroller: scroller !== null,
      }
    })
    if (!nestedFit.ok || !nestedFit.inScroller || nestedFit.chooserOverflow > 1 || nestedFit.controlLeftOverflow > 1 || nestedFit.controlWidth <= 0) {
      fail(`${theme}/${viewport.id}/share: nested helper disclosure fit ${JSON.stringify(nestedFit)}`)
    }
    // Bring the nested disclosure into the bounded chooser viewport so the
    // evidence shows it on the narrow viewport too.
    await page.$eval('[data-thread-id="sess-visual-helper-003"]', (el) => el.scrollIntoView({ block: 'center', inline: 'nearest' }))
    await pause(200)
    await capture(page, gate, join(OUT, theme, viewport.id, 'share-helper-nested.png'), 'main', `${theme}/${viewport.id}/share-helper-nested`)
  }
  if (diagnostics.length) fail(`${theme}/${viewport.id}/${kind}: browser diagnostics ${JSON.stringify(diagnostics.slice(0, 3))}`)
}

if (process.argv.includes('--self-test')) {
  const fixture = readFixture()
  console.log(`OK search-share visual self-test: ${fixture.sessions.length} sessions, ${fixture.discovery.length} discovery rows, feature bytes=search/share/discovery-route`)
  process.exit(0)
}
if (!CHROME) fail('CHROME_PATH is unset; set it to google-chrome or chromium')
const fixture = readFixture()
const chunks = assertProvenance()
mkdirSync(OUT, { recursive: true })
const puppeteer = (await import(process.env.PUPPETEER_CORE || 'puppeteer-core')).default
// The server's configuration, data, state and cache directories and its HOME are a throwaway root of this run,
// so it never opens the store of the person running the script. The mock data store supplies what it serves.
const sandbox = ownedServerSandbox('search-share-visual')
// It is started only when nothing answers on the port yet, and the wait ends when it answers or has exited,
// so the pages are never driven against a server this run did not start.
const server = await startOwnedServer({ port: PORT, portVariable: 'PEASANT_SEARCH_SHARE_PORT', start: () => spawn(BIN, ['web', 'start', '--port', PORT, '--foreground', '--no-browser', ...sandbox.args, '--mock-data-store=web,sessions,search'], { cwd: REPO, env: sandbox.env, stdio: ['ignore', 'ignore', 'pipe'] }) }).catch((error) => fail(error.message, true))
const browser = await puppeteer.launch({ executablePath: CHROME, headless: 'new', defaultViewport: null })
try {
  for (const chunk of chunks) {
    const chunkPath = `/_next/static/chunks/${relative(join(WEB, 'out/_next/static/chunks'), chunk.path).split('\\').join('/')}`
    const served = await fetch(`${ORIGIN}${chunkPath}`)
    const body = await served.text()
    if (served.status !== 200 || !chunk.signatures.every((signature) => body.includes(signature))) {
      fail(`served provenance: ${chunkPath} returned HTTP ${served.status} without the ${chunk.name} feature bytes; stop stale servers, rebuild this exact worktree, and rerun the visual harness`)
    }
  }
  console.log(`provenance chunks=${chunks.map((chunk) => relative(REPO, chunk.path)).join(',')} binaryBytes=search/share/discovery-route served=true`)
  const gate = new SurfaceGate(await browser.newPage())
  for (const theme of THEMES) for (const viewport of VIEWPORTS) for (const kind of ['search', 'share']) {
    const page = await browser.newPage()
    try { await applyDeterminism(page); await runSurface(page, fixture, theme, viewport, kind, gate); console.log(`OK ${theme}/${viewport.id}/${kind}`) } finally { await page.close() }
  }
  console.log(`captures=${OUT}/{dark,light}/{desktop,mobile}/{search,share}.png`)
} finally {
  await browser.close()
  server.kill('SIGTERM')
}
