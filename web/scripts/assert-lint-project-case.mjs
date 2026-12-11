// The typed lint project, tsconfig.eslint.json, is matched by TypeScript. TypeScript ignores letter
// case on a case-insensitive filesystem (the macOS and Windows defaults) and keeps it on Linux.
// ESLint's own ignores keep letter case everywhere. So a project pattern that selects different
// files once letter case is ignored lets Linux CI lint a file that a macOS checkout leaves outside
// the project, and `pnpm lint` and `next build` then fail on macOS only.
//
// This guard runs on any filesystem. It lists the project's files with TypeScript's own matcher
// twice over the same source tree, once keeping letter case and once ignoring it, and fails when
// the two lists differ.
import { readdirSync } from 'node:fs'
import { sep } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript'

const ROOT = '/project'
const EXTENSIONS = ['.ts', '.tsx']

/** A directory reader over a fixed list of root-relative file paths. */
function treeEntries(files) {
  const tree = new Map([[ROOT, { files: [], directories: [] }]])
  for (const file of files) {
    const parts = file.split('/')
    let directory = ROOT
    for (const part of parts.slice(0, -1)) {
      const child = `${directory}/${part}`
      if (!tree.has(child)) {
        tree.set(child, { files: [], directories: [] })
        tree.get(directory).directories.push(part)
      }
      directory = child
    }
    tree.get(directory).files.push(parts.at(-1))
  }
  return (path) => tree.get(path.replace(/\/$/, '')) ?? { files: [], directories: [] }
}

/** The files a lint project's include and exclude select with letter case kept or ignored. */
function projectFiles({ include = [], exclude = [] }, files, caseSensitive) {
  // matchFiles is the matcher TypeScript uses to read tsconfig include and exclude; it is not in
  // the published typings, so fail plainly if an upgrade removes it.
  if (typeof ts.matchFiles !== 'function') throw new Error('typescript no longer exposes matchFiles; update assert-lint-project-case.mjs to the new matcher')
  return ts.matchFiles(ROOT, EXTENSIONS, exclude, include, caseSensitive, ROOT, undefined, treeEntries(files), (path) => path)
    .map((path) => path.slice(ROOT.length + 1))
}

/**
 * The files the project selects only when letter case is kept, and only when it is ignored. Both
 * lists are empty when the project selects the same files on every filesystem.
 */
export function caseDependentFiles(project, files) {
  const kept = new Set(projectFiles(project, files, true))
  const ignored = new Set(projectFiles(project, files, false))
  return {
    keptOnly: [...kept].filter((file) => !ignored.has(file)),
    ignoredOnly: [...ignored].filter((file) => !kept.has(file)),
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const web = new URL('../', import.meta.url)
  const path = fileURLToPath(new URL('tsconfig.eslint.json', web))
  const { config, error } = ts.readConfigFile(path, ts.sys.readFile)
  if (error) throw new Error(`${path}: ${ts.flattenDiagnosticMessageText(error.messageText, '\n')}`)
  // The guard reads include and exclude from this file itself; a pattern inherited through extends
  // would go unchecked, so the file must name both.
  if (!Array.isArray(config.include) || !Array.isArray(config.exclude)) {
    throw new Error(`${path} names no include or exclude of its own; the lint-project guard reads both from this file, so keep them here`)
  }
  const files = readdirSync(fileURLToPath(new URL('src/', web)), { recursive: true })
    .filter((file) => EXTENSIONS.some((extension) => file.endsWith(extension)))
    .map((file) => `src/${file.split(sep).join('/')}`)
  // A matcher that selects nothing would report no difference; a TypeScript upgrade that moves
  // matchFiles' arguments must fail here, not pass with nothing checked.
  if (projectFiles(config, files, true).length === 0) {
    throw new Error(`TypeScript's matcher selected no file of ${files.length} under src/ for tsconfig.eslint.json; check ts.matchFiles' arguments in assert-lint-project-case.mjs against this TypeScript version`)
  }
  const { keptOnly, ignoredOnly } = caseDependentFiles(config, files)
  const problems = [
    ...keptOnly.map((file) => `${file} is in the lint project only when letter case is kept`),
    ...ignoredOnly.map((file) => `${file} is in the lint project only when letter case is ignored`),
  ]
  if (problems.length) {
    throw new Error(`tsconfig.eslint.json selects files by letter case, so lint fails on a case-insensitive filesystem; name the files exactly instead:\n  ${problems.join('\n  ')}`)
  }
}
