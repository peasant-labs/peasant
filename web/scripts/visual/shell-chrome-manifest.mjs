/* The local shell manifest: loader and checks shared by the component tests and the mounted gates.

   testdata/shell-chrome.yaml names what the local app's sidebar must carry, what must not come
   back, which route-only sections must still resolve, which palette commands are forbidden or
   required, and what the offline notice's live region announces. This module is the one reader
   of that file. The DOM checks are self-contained
   functions (no imports, no closures) so the same code runs under jsdom in Vitest and in a real
   browser through puppeteer's page.evaluate.
 */
import { existsSync, readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import YAML from 'yaml'

const HERE = dirname(fileURLToPath(import.meta.url))
export const WEB_ROOT = resolve(HERE, '..', '..')
export const SHELL_CHROME_FIXTURE = join(HERE, 'testdata', 'shell-chrome.yaml')

/** The names the manifest must carry. A row deleted from the fixture fails the loader. */
export const REQUIRED_NAMES = Object.freeze({
  show: Object.freeze(['brand', 'home', 'search', 'docs', 'collectives', 'theme', 'settings']),
  hide: Object.freeze(['community', 'connection-pill', 'share-button', 'section-nav', 'header-row', 'feedback-launcher', 'online-switcher']),
  routes: Object.freeze(['/village', '/analytics', '/review', '/map']),
  paletteForbid: Object.freeze(['proj-changes:', 'proj-map:']),
  paletteRequire: Object.freeze(['nav:/', 'action:theme']),
})

/**
 * @typedef {{ selector: string, text?: string, labels?: { light: string, dark: string }, page?: string, icon?: boolean }} ShowItem
 * @typedef {{ selector?: string, text?: string[] }} HideItem
 * @typedef {{ mount: string, project?: boolean }} RouteItem
 * @typedef {{ forbid: string[], require: string[] }} PaletteRules
 * @typedef {{ stopped: string, stillStopped: string, back: string }} Announcements
 * @typedef {{ show: Record<string, ShowItem>, hide: Record<string, HideItem>, navigationOrder: string[], routes: Record<string, RouteItem>, palette: PaletteRules, announcements: Announcements }} ShellChromeManifest
 */

const fail = (what) => {
  throw new Error(`${SHELL_CHROME_FIXTURE}: ${what}`)
}

const record = (value, path) => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) fail(`${path} must be a mapping`)
  return value
}

const exactKeys = (value, allowed, required, path) => {
  const unknown = Object.keys(value).filter((key) => !allowed.includes(key))
  if (unknown.length) fail(`${path} has unknown fields: ${unknown.join(', ')}`)
  const missing = required.filter((key) => !(key in value))
  if (missing.length) fail(`${path} is missing required fields: ${missing.join(', ')}`)
}

const nonEmptyString = (value, path) => {
  if (typeof value !== 'string' || value.trim() === '') fail(`${path} must be a non-empty string`)
  return value
}

const stringList = (value, path) => {
  if (!Array.isArray(value) || value.length === 0) fail(`${path} must be a non-empty list`)
  value.forEach((entry, index) => nonEmptyString(entry, `${path}[${index}]`))
  return value
}

const requireNames = (section, names, path) => {
  const missing = names.filter((name) => !(name in section))
  if (missing.length) fail(`${path} is missing required names: ${missing.join(', ')}`)
}

/**
 * Parses and validates the manifest. Strict: unknown fields, missing required names and
 * malformed rows all throw.
 * @param {string} [source]
 * @returns {ShellChromeManifest}
 */
export function loadShellChromeManifest(source = readFileSync(SHELL_CHROME_FIXTURE, 'utf8')) {
  const document = YAML.parseDocument(source, { strict: true, uniqueKeys: true })
  if (document.errors.length) fail(`invalid YAML: ${document.errors.map((error) => error.message).join('; ')}`)
  const root = record(document.toJS(), 'root')
  exactKeys(root, ['show', 'hide', 'navigationOrder', 'routes', 'palette', 'announcements'], ['show', 'hide', 'navigationOrder', 'routes', 'palette', 'announcements'], 'root')
  stringList(root.navigationOrder, 'navigationOrder')
  requireNames(Object.fromEntries(root.navigationOrder.map((name) => [name, true])), ['sections', 'shortcuts'], 'navigationOrder')

  const show = record(root.show, 'show')
  requireNames(show, REQUIRED_NAMES.show, 'show')
  for (const [name, value] of Object.entries(show)) {
    const item = record(value, `show.${name}`)
    exactKeys(item, ['selector', 'text', 'labels', 'page', 'icon'], ['selector'], `show.${name}`)
    nonEmptyString(item.selector, `show.${name}.selector`)
    if ('icon' in item && item.icon !== true) fail(`show.${name}.icon must be true when present`)
    if ('text' in item) nonEmptyString(item.text, `show.${name}.text`)
    if ('page' in item) nonEmptyString(item.page, `show.${name}.page`)
    if ('labels' in item) {
      const labels = record(item.labels, `show.${name}.labels`)
      exactKeys(labels, ['light', 'dark'], ['light', 'dark'], `show.${name}.labels`)
      nonEmptyString(labels.light, `show.${name}.labels.light`)
      nonEmptyString(labels.dark, `show.${name}.labels.dark`)
    }
  }

  const hide = record(root.hide, 'hide')
  requireNames(hide, REQUIRED_NAMES.hide, 'hide')
  for (const [name, value] of Object.entries(hide)) {
    const item = record(value, `hide.${name}`)
    exactKeys(item, ['selector', 'text'], [], `hide.${name}`)
    if (!('selector' in item) && !('text' in item)) fail(`hide.${name} needs a selector or text to detect the item by`)
    if ('selector' in item) nonEmptyString(item.selector, `hide.${name}.selector`)
    if ('text' in item) stringList(item.text, `hide.${name}.text`)
  }

  const routes = record(root.routes, 'routes')
  requireNames(routes, REQUIRED_NAMES.routes, 'routes')
  for (const [path, value] of Object.entries(routes)) {
    if (!/^\/[a-z-]+$/.test(path)) fail(`routes.${path} must be a single-segment absolute path`)
    const item = record(value, `routes.${path}`)
    exactKeys(item, ['mount', 'project'], ['mount'], `routes.${path}`)
    nonEmptyString(item.mount, `routes.${path}.mount`)
    if ('project' in item && typeof item.project !== 'boolean') fail(`routes.${path}.project must be a boolean`)
  }

  const palette = record(root.palette, 'palette')
  exactKeys(palette, ['forbid', 'require'], ['forbid', 'require'], 'palette')
  stringList(palette.forbid, 'palette.forbid')
  stringList(palette.require, 'palette.require')
  const missingForbid = REQUIRED_NAMES.paletteForbid.filter((id) => !palette.forbid.includes(id))
  if (missingForbid.length) fail(`palette.forbid is missing required ids: ${missingForbid.join(', ')}`)
  const missingRequire = REQUIRED_NAMES.paletteRequire.filter((id) => !palette.require.includes(id))
  if (missingRequire.length) fail(`palette.require is missing required ids: ${missingRequire.join(', ')}`)

  const announcements = record(root.announcements, 'announcements')
  exactKeys(announcements, ['stopped', 'stillStopped', 'back'], ['stopped', 'stillStopped', 'back'], 'announcements')
  for (const key of ['stopped', 'stillStopped', 'back']) nonEmptyString(announcements[key], `announcements.${key}`)

  return /** @type {ShellChromeManifest} */ (root)
}

/**
 * Per show item, whether the page it links to exists in this web app's source. An item with no
 * `page` is always expected.
 * @param {ShellChromeManifest} manifest
 * @returns {Record<string, boolean>}
 */
export function shippedItems(manifest, webRoot = WEB_ROOT) {
  return Object.fromEntries(
    Object.entries(manifest.show).map(([name, item]) => [name, item.page === undefined || existsSync(join(webRoot, item.page))]),
  )
}

/**
 * The source file of the page that serves a route-only path, or null when the app has none.
 * @param {string} path
 */
export function routePageFile(path, webRoot = WEB_ROOT) {
  const candidates = [`src/app${path}/page.tsx`, `src/app${path}/[[...segments]]/page.tsx`]
  return candidates.find((candidate) => existsSync(join(webRoot, candidate))) ?? null
}

/**
 * Checks the mounted sidebar against the manifest and returns every failure (empty when it holds).
 * Self-contained so it can run in a browser via page.evaluate.
 * @param {ShellChromeManifest | { manifest: ShellChromeManifest, context: { theme: 'light' | 'dark', shipped: Record<string, boolean> } }} manifest
 * @param {{ theme: 'light' | 'dark', shipped: Record<string, boolean> }} [context]
 * @returns {string[]}
 */
export function chromeFailures(manifest, context) {
  // Playwright takes one evaluation argument; legacy callers pass two.
  if ('manifest' in manifest) {
    context = manifest.context
    manifest = manifest.manifest
  }
  if (!context) return ['no shell theme/shipped context was supplied']
  const failures = []
  const chrome = document.querySelector('.asb')
  if (!chrome) return ['no sidebar (.asb) is mounted']
  const textOf = (element) => (element.textContent || '').replace(/\s+/g, ' ').trim()

  for (const [name, item] of Object.entries(manifest.show)) {
    const element = document.querySelector(item.selector)
    if (context.shipped[name] === false) {
      if (element) failures.push(`${name}: shows, but ${item.page} does not exist, so the link is dead`)
      continue
    }
    if (!element) {
      failures.push(`${name}: missing (${item.selector})`)
      continue
    }
    if (item.text !== undefined && textOf(element) !== item.text) {
      failures.push(`${name}: reads ${JSON.stringify(textOf(element))}, expected ${JSON.stringify(item.text)}`)
    }
    if (item.labels) {
      const expected = item.labels[context.theme]
      const actual = element.getAttribute('aria-label') ?? textOf(element)
      if (actual !== expected) failures.push(`${name}: named ${JSON.stringify(actual)} in the ${context.theme} theme, expected ${JSON.stringify(expected)}`)
    }
    if (item.icon && !element.querySelector('svg')) failures.push(`${name}: has no leading glyph`)
  }

  const navigationOrder = [...chrome.querySelectorAll('.asb-scroll > nav')].map((nav) => nav.getAttribute('aria-label'))
  if (JSON.stringify(navigationOrder) !== JSON.stringify(manifest.navigationOrder)) {
    failures.push(`navigation order: expected ${manifest.navigationOrder.join(', ')}, received ${navigationOrder.join(', ')}`)
  }
  const scroller = chrome.querySelector('.asb-scroll')
  if (scroller?.nextElementSibling !== chrome.querySelector('.asb-panel > .asb-foot')) {
    failures.push('footer: must follow the navigation')
  }

  const chromeText = textOf(chrome)
  for (const [name, item] of Object.entries(manifest.hide)) {
    if (item.selector && document.querySelector(item.selector)) failures.push(`${name}: present (${item.selector})`)
    for (const text of item.text || []) {
      if (chromeText.includes(text)) failures.push(`${name}: the sidebar reads ${JSON.stringify(text)}`)
    }
  }

  // Nothing outside the page body may link to a route-only section: not the sidebar, the offline
  // notice, or any nav mounted beside them. The page body (<main>) may (a code-map breadcrumb links
  // to /map), and so may nothing in an open dialog (the palette is checked on its own).
  const hrefs = [...document.querySelectorAll('a[href]')]
    .filter((link) => !link.closest('main') && !link.closest('[role="dialog"]'))
    .map((link) => new URL(link.getAttribute('href'), 'http://local.invalid'))
    .filter((url) => url.origin === 'http://local.invalid')
    .map((url) => url.pathname.replace(/\/+$/, '') || '/')
  for (const path of Object.keys(manifest.routes)) {
    if (hrefs.some((href) => href === path || href.startsWith(`${path}/`))) failures.push(`route ${path}: the persistent chrome links to it`)
  }
  return failures
}

/**
 * Checks the open command palette's commands against the manifest's palette rules and returns
 * every failure. Self-contained so it can run in a browser via page.evaluate.
 * @param {ShellChromeManifest} manifest
 * @returns {string[]}
 */
export function paletteFailures(manifest) {
  const dialog = document.querySelector('[role="dialog"][aria-label="Command palette"]')
  if (!dialog) return ['the command palette is not open']
  const ids = [...dialog.querySelectorAll('[data-command-id]')].map((element) => element.getAttribute('data-command-id') || '')
  const failures = []
  for (const prefix of manifest.palette.forbid) {
    const offending = ids.filter((id) => id.startsWith(prefix))
    if (offending.length) failures.push(`the palette offers ${offending.join(', ')}`)
  }
  for (const id of manifest.palette.require) {
    if (!ids.includes(id)) failures.push(`the palette does not offer ${id}`)
  }
  const routeLinks = ids.filter((id) => Object.keys(manifest.routes).some((path) => id === `nav:${path}` || id.startsWith(`nav:${path}/`)))
  if (routeLinks.length) failures.push(`the palette links to route-only sections: ${routeLinks.join(', ')}`)
  return failures
}

/* ── Browser-only probes ─────────────────────────────────────────────────────────────────────────
   These read layout (rects, hit-testing, computed styles), which jsdom does not compute, so only the
   mounted gates run them. Self-contained for page.evaluate like the checks above. */

/**
 * Checks the sidebar's geometry. At 768px and up (fairtrade's sidebar breakpoint) the sidebar is a
 * column on the left, from the top of the screen to its bottom, and every item the manifest expects
 * is visible inside it and reachable by a pointer (the element at its centre is the item or inside
 * it). Below that it is a top bar of fairtrade's --nav-h across the screen, holding the brand and
 * the menu button; its items live in the drawer, and are held to the same rules while the drawer is
 * open. Nothing in the chrome overflows sideways. Returns every failure.
 * @param {ShellChromeManifest} manifest
 * @param {{ shipped: Record<string, boolean> }} context
 * @returns {string[]}
 */
export function chromeGeometryFailures(manifest, context) {
  const failures = []
  const chrome = document.querySelector('.asb')
  if (!chrome) return ['no sidebar (.asb) is mounted']
  const panel = chrome.querySelector('.asb-panel')
  const bar = chrome.querySelector('.asb-bar')
  const wide = window.matchMedia('(min-width: 768px)').matches
  const drawerOpen = chrome.getAttribute('data-drawer-open') === 'true'
  const visible = (element) => {
    if (!element) return false
    const rect = element.getBoundingClientRect()
    const style = getComputedStyle(element)
    return style.display !== 'none' && style.visibility !== 'hidden' && rect.width > 0 && rect.height > 0
  }
  const reachable = (name, element) => {
    const rect = element.getBoundingClientRect()
    if (rect.left < -0.5 || rect.right > window.innerWidth + 0.5) failures.push(`${name}: clipped horizontally (${rect.left}..${rect.right}px)`)
    const x = Math.max(0, Math.min(window.innerWidth - 1, rect.left + rect.width / 2))
    const y = Math.max(0, Math.min(window.innerHeight - 1, rect.top + rect.height / 2))
    const hit = document.elementFromPoint(x, y)
    if (!hit || (hit !== element && !element.contains(hit))) failures.push(`${name}: covered at its centre by ${hit ? hit.tagName.toLowerCase() + (hit.className ? '.' + String(hit.className).split(/\s+/).join('.') : '') : 'nothing'}`)
  }
  if (wide) {
    if (!visible(panel)) return ['the sidebar column is not visible on a wide screen']
    const box = panel.getBoundingClientRect()
    if (Math.abs(box.left) > 0.5) failures.push(`the sidebar starts ${box.left}px from the left edge`)
    if (Math.abs(box.top) > 0.5 || Math.abs(box.bottom - window.innerHeight) > 1) failures.push(`the sidebar spans ${box.top}..${box.bottom}px of a ${window.innerHeight}px screen`)
    if (visible(bar)) failures.push('the phone top bar shows on a wide screen')
  } else {
    if (!visible(bar)) return ['the top bar is not visible on a narrow screen']
    const navHeight = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--nav-h'))
    const box = bar.getBoundingClientRect()
    if (!Number.isFinite(navHeight) || navHeight <= 0) failures.push('--nav-h is not defined on the root')
    else if (Math.abs(box.height - navHeight) > 0.5) failures.push(`the top bar is ${box.height}px tall, not one ${navHeight}px row`)
    if (Math.abs(box.top) > 0.5 || box.left < -0.5 || box.right > window.innerWidth + 0.5) failures.push(`the top bar spans ${box.left}..${box.right}px from ${box.top}px in a ${window.innerWidth}px screen`)
    for (const [name, selector] of [['brand', '.asb-bar .asb-brand'], ['menu', '.asb-bar .asb-menu']]) {
      const element = chrome.querySelector(selector)
      if (!visible(element)) failures.push(`${name}: not visible in the top bar`)
      else if (!drawerOpen) reachable(name, element)
    }
    if (!drawerOpen) {
      if (visible(panel)) failures.push('the drawer shows while closed')
      return failures
    }
    if (!visible(panel)) return [...failures, 'the drawer is open but not visible']
  }
  // The aside holds three things: the column its items scroll in, which must not overflow
  // sideways, and two controls fairtrade centres on the aside's edge on purpose: the resize
  // separator and the collapse handle. Each may reach past the edge by at most half its width, and
  // nothing may reach further.
  const column = panel.querySelector(':scope > .asb-scroll')
  if (!column) failures.push('the sidebar has no scroll column (.asb-scroll)')
  else if (column.scrollWidth > column.clientWidth + 0.5) failures.push(`the sidebar overflows: scrollWidth ${column.scrollWidth} > clientWidth ${column.clientWidth}`)
  const edge = panel.getBoundingClientRect().left + panel.clientLeft + panel.clientWidth
  let overhang = 0
  for (const [name, control] of [['resize separator', panel.querySelector(':scope > .asb-resize')], ['collapse handle', panel.querySelector('.asb-toggle')]]) {
    if (!visible(control)) continue
    const rect = control.getBoundingClientRect()
    const reach = Math.max(0, rect.right - edge)
    if (reach > rect.width / 2 + 0.5) failures.push(`the ${name} reaches ${reach}px past the sidebar's edge, more than half its ${rect.width}px width`)
    overhang = Math.max(overhang, reach)
  }
  if (panel.scrollWidth > panel.clientWidth + Math.ceil(overhang) + 0.5) failures.push(`the sidebar overflows: scrollWidth ${panel.scrollWidth} > clientWidth ${panel.clientWidth} plus the edge controls' ${overhang}px`)
  for (const [name, item] of Object.entries(manifest.show)) {
    if (context.shipped[name] === false) continue
    const element = document.querySelector(item.selector)
    if (!element) continue // chromeFailures reports a missing item
    if (!visible(element)) {
      failures.push(`${name}: not visible`)
      continue
    }
    const rect = element.getBoundingClientRect()
    const box = panel.getBoundingClientRect()
    if (rect.left < box.left - 0.5 || rect.right > box.right + 0.5) failures.push(`${name}: outside the sidebar (${rect.left}..${rect.right}px vs ${box.left}..${box.right}px)`)
    // A tall list may scroll inside the column; an item below the fold is not covered, only unseen.
    if (rect.bottom <= window.innerHeight && rect.top >= 0) reachable(name, element)
  }
  return failures
}

export const APP_SHELL_GEOMETRY_FIXTURE = join(WEB_ROOT, 'src', 'components', 'testdata', 'app-shell-geometry.yaml')

/**
 * The media query of "a screen with room to pin the offline notice", read from the one place the
 * app declares it: globals.css's `@custom-variant notice-pinned (…)`, which
 * src/components/testdata/app-shell-geometry.yaml records (and AppShellGeometry.test.ts holds
 * globals.css to). Node-side; the gates pass the result into chromeClearance.
 * @returns {string} e.g. `(min-height: 40rem) and (min-width: 48rem)`
 */
export function loadNoticePinnedQuery(fixturePath = APP_SHELL_GEOMETRY_FIXTURE) {
  const document = YAML.parseDocument(readFileSync(fixturePath, 'utf8'), { strict: true, uniqueKeys: true })
  if (document.errors.length) throw new Error(`${fixturePath}: invalid YAML: ${document.errors.map((error) => error.message).join('; ')}`)
  const variant = document.toJS()?.noticePinnedVariant
  const match = typeof variant === 'string' ? variant.match(/^@custom-variant notice-pinned \(@media (.+)\);$/) : null
  if (!match) throw new Error(`${fixturePath}: noticePinnedVariant must read "@custom-variant notice-pinned (@media <query>);", got ${JSON.stringify(variant)}`)
  return match[1]
}

/**
 * Checks that the page body clears the chrome above it. On a wide screen nothing sits above the
 * page (the sidebar is a column beside it); on a narrow one the sidebar's top bar does. <main> is
 * fairtrade's page column (AppSidebarLayout's `.asb-main`) and starts right under that chrome, with
 * no top padding of its own. Its first child is fairtrade's notice slot (`.asb-notice`), where the
 * page notices mount, and the page body follows the slot inside <main>. So the offline notice,
 * while it shows, is the top of <main>, not something above it: what must clear the notice is the
 * page body. The body starts exactly where the slot ends, the slot holds the notice and nothing
 * else (the page notices never stack), and no part of the body starts higher up, so nothing in the
 * page lies under the notice. The notice is pinned (position:sticky) at the chrome's bottom where
 * the screen has room — `pinnedQuery`, the notice-pinned variant (loadNoticePinnedQuery) — and on
 * screen there however far the page is scrolled; anywhere else it scrolls with the page (never
 * fixed, never sticky). The root's scroll-padding-top keeps focused elements clear of what stays on
 * screen: the pinned notice where it is pinned, the top bar (fairtrade's --nav-h) elsewhere. <main>
 * is not focusable at rest (no tabindex): a click in the page must never make it the focus. Returns
 * every failure and the measured fields; `chrome` is the chrome plus the notice, where the page
 * body must start. Self-contained for page.evaluate.
 * @param {string} pinnedQuery
 * @returns {{ failures: string[], chrome: number, header: number, notice: number, mainTop: number, bodyTop: number | null,
 *   scrollPaddingTop: number, noticeShown: boolean, pinnedViewport: boolean, noticePinned: boolean, noticeTop: number | null,
 *   documentTop: number | null }}
 */
export function chromeClearance(pinnedQuery) {
  const failures = []
  const chrome = document.querySelector('.asb')
  const main = document.querySelector('main')
  if (typeof pinnedQuery !== 'string' || !pinnedQuery.startsWith('(')) {
    return { failures: [`chromeClearance needs the notice-pinned media query, got ${JSON.stringify(pinnedQuery)}`], chrome: 0, header: 0, notice: 0, mainTop: 0, bodyTop: null, scrollPaddingTop: 0, noticeShown: false, pinnedViewport: false, noticePinned: false, noticeTop: null, documentTop: null }
  }
  const pinnedViewport = window.matchMedia(pinnedQuery).matches
  const empty = { chrome: 0, header: 0, notice: 0, mainTop: 0, bodyTop: null, scrollPaddingTop: 0, noticeShown: false, pinnedViewport, noticePinned: false, noticeTop: null, documentTop: null }
  if (!chrome || !main) return { failures: ['the sidebar or <main> is not mounted'], ...empty }
  const bar = chrome.querySelector('.asb-bar')
  const barShown = !!bar && getComputedStyle(bar).display !== 'none'
  const headerHeight = barShown ? bar.getBoundingClientRect().height : 0
  const navHeight = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--nav-h'))
  const section = document.querySelector('section[aria-label="peasant is not running"]')
  // The host wrapper around fairtrade's banner is what the page positions and measures.
  const notice = section ? section.parentElement : null
  let noticeHeight = 0
  let noticePinned = false
  let noticeTop = null
  let documentTop = null
  if (notice) {
    const box = notice.getBoundingClientRect()
    noticeHeight = box.height
    noticeTop = box.top
    documentTop = box.top + window.scrollY
    const position = getComputedStyle(notice).position
    noticePinned = position === 'sticky'
    if (chrome.contains(notice)) failures.push('the offline notice is inside the sidebar')
    for (let el = notice; el && el !== document.documentElement; el = el.parentElement) {
      if (getComputedStyle(el).position === 'fixed') { failures.push(`the notice rides in a fixed ${el === notice ? 'box of its own' : el.tagName.toLowerCase()}`); break }
    }
    if (pinnedViewport && !noticePinned) failures.push(`on a ${window.innerWidth}×${window.innerHeight} screen the notice must be pinned (sticky) at the top of the page, but it is position:${position}`)
    if (!pinnedViewport && noticePinned) failures.push(`on a ${window.innerWidth}×${window.innerHeight} screen the notice must scroll with the page, but it is sticky`)
    // Pinned, it rides at the chrome's bottom on screen however far the page is scrolled; in the
    // page flow, it starts there on the page.
    if (noticePinned && Math.abs(box.top - headerHeight) > 1) failures.push(`the pinned notice sits ${box.top}px down the screen, not at the ${headerHeight}px chrome bottom`)
    if (!noticePinned && Math.abs(documentTop - headerHeight) > 1) failures.push(`the notice starts ${documentTop}px down the page, not at the ${headerHeight}px chrome bottom`)
  }
  // <main> is the page column: it starts at the chrome's bottom whether or not the notice shows.
  const mainTop = main.getBoundingClientRect().top + window.scrollY
  if (Math.abs(mainTop - headerHeight) > 1) failures.push(`<main> starts ${mainTop}px down the page, not at the ${headerHeight}px chrome bottom`)
  // fairtrade's notice slot leads <main>; the notice must be in it, so it is the top of the column.
  const slot = main.firstElementChild?.classList.contains('asb-notice') ? main.firstElementChild : null
  if (notice && (!slot || !slot.contains(notice))) failures.push('the offline notice is not in the notice slot at the top of <main>, so the page body need not start under it')
  // The slot is static in the page flow, so its box marks where the notice sits in the flow even
  // while the notice itself is pinned to the screen further down a scrolled page.
  const slotBox = slot ? slot.getBoundingClientRect() : null
  if (notice && slotBox && Math.abs(slotBox.height - noticeHeight) > 1) failures.push(`the notice slot is ${slotBox.height}px tall around a ${noticeHeight}px notice, so something stacks with the notice above the page`)
  // The page body: every element in <main>'s flow after the slot (an absolute or fixed box is not in
  // the flow and is placed by its own rule).
  const body = [...main.children].filter((el) => el !== slot && !['absolute', 'fixed'].includes(getComputedStyle(el).position))
  const expected = headerHeight + noticeHeight
  const where = slotBox ? slotBox.bottom + window.scrollY : headerHeight
  const bodyTop = body.length ? body[0].getBoundingClientRect().top + window.scrollY : null
  if (bodyTop === null) failures.push('<main> holds no page body after the notice slot')
  else if (Math.abs(bodyTop - where) > 1) failures.push(`the page body starts ${bodyTop}px down the page, but the notice slot ends at ${where}px`)
  if (notice && bodyTop !== null && Math.abs(bodyTop - expected) > 1) failures.push(`the page body starts ${bodyTop}px down the page, but the chrome plus the notice is ${expected}px`)
  for (const el of body) {
    const top = el.getBoundingClientRect().top + window.scrollY
    if (top < where - 1) failures.push(`<${el.tagName.toLowerCase()} class="${el.className}"> in the page body starts ${top}px down the page, above the ${where}px the notice slot ends at, so it lies under the notice`)
  }
  const mainPadding = Number.parseFloat(getComputedStyle(main).paddingTop)
  if (mainPadding > 0.5) failures.push(`<main> pads its top by ${mainPadding}px; nothing fixed sits over it`)
  // What stays on screen while the page scrolls: the pinned notice where pinned, the top bar elsewhere.
  const fixedHeight = pinnedViewport ? noticeHeight : navHeight
  const scrollPaddingTop = Number.parseFloat(getComputedStyle(document.documentElement).scrollPaddingTop)
  if (!Number.isFinite(scrollPaddingTop) || Math.abs(scrollPaddingTop - fixedHeight) > 1) {
    failures.push(`the root's scroll-padding-top is ${getComputedStyle(document.documentElement).scrollPaddingTop}, but ${Math.round(fixedHeight)}px stays on screen at the top (${pinnedViewport ? 'the pinned notice' : 'the top bar'}), so focused elements can scroll under it`)
  }
  // The notice's focus move is the one moment <main> may carry a tabindex (it drops it on blur).
  if (main.hasAttribute('tabindex') && document.activeElement !== main) {
    failures.push(`<main> carries tabindex="${main.getAttribute('tabindex')}" at rest, so a click in the page would focus it`)
  }
  return { failures, chrome: expected, header: headerHeight, notice: noticeHeight, mainTop, bodyTop, scrollPaddingTop, noticeShown: !!notice, pinnedViewport, noticePinned, noticeTop, documentTop }
}
