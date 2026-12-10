// A disabled control takes its look from fairtrade: its buttons build the disabled state from
// tokens (an unavailable ink and border), so it reads as unavailable in both themes. Fading a
// control with opacity instead dims its border, text and focus ring alike, and no fairtrade
// release can reach it. This guard fails when web source fades a disabled control again: a
// Tailwind class whose variant names the disabled state and sets opacity, or a CSS rule whose
// selector names it and sets opacity. Put the control on fairtrade's classes instead.
import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

// One class token: variants joined by colons, then the utility. A variant naming the disabled
// state (disabled, aria-disabled, group-disabled, data-[disabled] and the like) before an opacity
// utility is the faded state.
const DISABLED_OPACITY_CLASS = /(?:^|[\s"'`{(])((?:[^\s"'`:]+:)*[^\s"'`:]*disabled[^\s"'`:]*:(?:[^\s"'`:]+:)*!?opacity-[^\s"'`)}]+)/g
// A CSS rule with no nested block: its selector, then its declarations.
const CSS_RULE = /([^{}]+)\{([^{}]*)\}/g
// :not(:disabled) names the enabled state, so it is removed before the selector is read.
const NEGATION = /:not\([^)]*\)/g
const SOURCE = /\.(?:tsx?|jsx?|mjs|css)$/
const TEST = /\.(?:test|spec|stories)\.[^.]+$/

/** Throws naming each faded disabled state in one source file. */
export function checkSource(source, path) {
  const found = []
  if (path.endsWith('.css')) {
    for (const [, selector, body] of source.matchAll(CSS_RULE)) {
      if (/disabled/.test(selector.replace(NEGATION, '')) && /(?:^|[;\s])opacity\s*:/.test(body)) found.push(`${selector.trim()} { opacity }`)
    }
  } else {
    for (const [, token] of source.matchAll(DISABLED_OPACITY_CLASS)) found.push(token)
  }
  if (found.length) {
    throw new Error(`${path}: ${found.join(', ')} fades a disabled control with opacity; put the control on fairtrade's button classes so its disabled state comes from fairtrade`)
  }
}

export function checkDirectory(directory) {
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const path = join(directory, entry.name)
    if (entry.isDirectory()) checkDirectory(path)
    else if (entry.isFile() && SOURCE.test(entry.name) && !TEST.test(entry.name)) checkSource(readFileSync(path, 'utf8'), path)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  checkDirectory(fileURLToPath(new URL('../src/', import.meta.url)))
}
