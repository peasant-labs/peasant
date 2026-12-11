/* Served-build provenance: proves a running server serves THIS checkout's web build before a gate
   trusts a capture.

   A stale server, a server from another worktree, or a binary that embeds an earlier `web/out`
   silently invalidates every screenshot and computed-style probe. `assertServedBuild` fails first:
   `web/out` must not be older than the newest source, directory, public asset, dependency manifest, lockfile or Next config input (so a build that predates a
   later source change fails even though the markers exist), the route under test must be served
   referencing exactly the script chunks and stylesheets of the exported page that answers it, every
   one of them must be served byte for byte as `web/out` holds it, they must carry every marker the
   caller names (strings only the change under test brings into the bundle), and, when a binary is
   given, the binary must not be older than `web/out`. A chunk the page loads later at runtime (a
   lazy import) is not in its HTML, so it is not proven. Node-side only.
 */
import { createHash } from 'node:crypto'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const WEB_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..')

/** The newest modification time of any file under `dir`, with the file that has it. */
const newestFile = (dir) => {
  let newest = { mtimeMs: statSync(dir).mtimeMs, file: dir }
  for (const entry of readdirSync(dir, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile() && !entry.isDirectory()) continue
    const file = join(entry.parentPath ?? entry.path, entry.name)
    const { mtimeMs } = statSync(file)
    if (mtimeMs > newest.mtimeMs) newest = { mtimeMs, file }
  }
  return newest
}

// The script chunks and stylesheets an exported page's HTML references.
const chunksOf = (html) => [...new Set(html.match(/\/_next\/static\/(?:chunks\/[^"']+\.js|css\/[^"']+\.css)/g) || [])].sort()

/**
 * The markers the local shell brings into the served bundle: the offline notice's height variable
 * and the host live region's own announcements (`back`, `stillStopped`) from the shell manifest.
 * The `stopped` announcement repeats fairtrade's banner headline, so it proves nothing about this
 * build and is not a marker.
 * @param {{ announcements: { back: string, stillStopped: string } }} manifest
 * @returns {string[]}
 */
export function shellProvenanceMarkers(manifest) {
  return ['--app-notice-height', manifest.announcements.back, manifest.announcements.stillStopped]
}

const sha256 = (bytes) => createHash('sha256').update(bytes).digest('hex')

/**
 * Throws unless the server at `origin` serves this checkout's `web/out` for `route` carrying every
 * marker; returns the evidence for the log. `route` is the path the gate opens and `page` the
 * exported HTML file under `web/out` that the server answers it with: `/` is `index.html`, and a
 * transcript route such as `/projects/<project>/<session>/` is `projects/index.html`. A route other
 * than `/` must name its page. The assets checked are the script chunks and stylesheets that page's
 * HTML references, so a marker the route's own chunks carry is found and an asset only that route's
 * HTML references is proven; a chunk loaded later at runtime is not.
 * @param {{ origin: string, markers: readonly string[], bin?: string, webRoot?: string, route?: string, page?: string }} options
 * @returns {Promise<{ route: string, page: string, chunks: string[], markerChunks: Record<string, string[]>, binChecked: boolean }>}
 */
export async function assertServedBuild({ origin, markers, bin, webRoot = WEB_ROOT, route = '/', page = route === '/' ? 'index.html' : undefined }) {
  if (page === undefined) throw new Error(`assertServedBuild: route ${route} names no page; pass the exported HTML file under web/out that the server answers it with (a transcript route is projects/index.html)`)
  const outIndex = join(webRoot, 'out', page)
  if (!existsSync(outIndex)) throw new Error(`${outIndex} is missing; run make build`)
  const inputs = ['src', 'public', 'package.json', 'pnpm-lock.yaml', ...readdirSync(webRoot).filter((name) => /^next\.config\./.test(name))]
  const source = inputs.filter((name) => existsSync(join(webRoot, name))).map((name) => {
    const file = join(webRoot, name)
    return statSync(file).isDirectory() ? newestFile(file) : { mtimeMs: statSync(file).mtimeMs, file }
  }).reduce((latest, input) => input.mtimeMs > latest.mtimeMs ? input : latest, { mtimeMs: 0, file: null })
  if (source.mtimeMs > statSync(outIndex).mtimeMs) throw new Error(`${outIndex} is older than ${source.file}: web/out predates a source change; run make build`)
  if (bin) {
    if (!existsSync(bin)) throw new Error(`${bin} does not exist; run make build`)
    if (statSync(bin).mtimeMs < statSync(outIndex).mtimeMs) throw new Error(`${bin} is older than ${outIndex}: the binary embeds an earlier web build; run make build`)
  }
  const localChunks = chunksOf(readFileSync(outIndex, 'utf8'))
  const servedChunks = chunksOf(await (await fetch(`${origin}${route}`)).text())
  if (JSON.stringify(servedChunks) !== JSON.stringify(localChunks)) {
    throw new Error(`the server at ${origin} serves ${route} with chunks ${JSON.stringify(servedChunks)}, not this checkout's web/out/${page} ${JSON.stringify(localChunks)}; it is a stale server or another checkout`)
  }
  const bodies = await Promise.all(servedChunks.map(async (chunk) => {
    const response = await fetch(`${origin}${chunk}`)
    const body = Buffer.from(await response.arrayBuffer())
    const local = join(webRoot, 'out', ...decodeURIComponent(chunk).split('/').filter(Boolean))
    if (!response.ok || !existsSync(local) || sha256(body) !== sha256(readFileSync(local))) {
      throw new Error(`the server at ${origin} serves ${chunk} (HTTP ${response.status}) differently from this checkout's ${local}; the binary embeds another build of ${route}; run make build`)
    }
    return [chunk, body.toString('utf8')]
  }))
  const markerChunks = Object.fromEntries(markers.map((marker) => [marker, bodies.filter(([, body]) => body.includes(marker)).map(([chunk]) => chunk)]))
  const missing = markers.filter((marker) => markerChunks[marker].length === 0)
  if (missing.length) {
    throw new Error(`the bundle served at ${origin} for ${route} lacks ${JSON.stringify(missing)}: a stale build, or the text changed in the manifest (testdata/shell-chrome.yaml announcements) without the page`)
  }
  return { route, page, chunks: servedChunks, markerChunks, binChecked: !!bin }
}
