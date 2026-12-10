// A disabled control takes its look from fairtrade: its buttons build the disabled state from
// tokens (an unavailable ink and border), so it reads as unavailable in both themes. Fading a
// control with opacity instead dims its border, text and focus ring alike, and no fairtrade
// release can reach it. This guard fails when web source fades a disabled control again:
//
// - a Tailwind class whose variant names the disabled state and sets opacity
//   (disabled:opacity-40, aria-disabled:opacity-50, group-disabled:opacity-60), or whose variant
//   names only the enabled state, so the opacity the class restores is the disabled fade
//   (opacity-50 enabled:opacity-100);
// - a class string or inline opacity that the same flag as a disabled or aria-disabled attribute
//   switches (busy && 'opacity-40', busy ? 'opacity-50' : '', style={{ opacity: busy ? 0.5 : 1 }});
// - a CSS rule whose selector names the disabled state and sets opacity or an opacity filter.
//
// It reads source text, so a fade built some other way (a class computed in another module, or a
// row that is not a control) is outside what it can see. Put the control on fairtrade's classes.
import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

// One class token: variants joined by colons, then the opacity utility.
const OPACITY_CLASS = /(?:^|[\s"'`{(])((?:[^\s"'`:]+:)+!?opacity-[^\s"'`)}]+)/g
// A variant that names the disabled state. not-disabled and its kin name the enabled state.
const DISABLED_VARIANT = /^(?!not-).*disabled/
// A variant that names the enabled state, and the interaction variants that make an enabled-only
// opacity a hover or focus effect rather than the disabled fade.
const ENABLED_VARIANT = /^(?:enabled|not-(?:aria-)?disabled)$/
const INTERACTION_VARIANT = /(?:hover|focus|active|visited|checked|open|selected|pressed|expanded)/
// A fade dims a control part-way; opacity-0 hides a glyph and opacity-100 shows it.
const FADE = String.raw`opacity-(?!0\b|100\b)[\w.[\]/]+`
// The expression a disabled or aria-disabled attribute reads.
const DISABLED_ATTRIBUTE = /\b(?:aria-)?disabled=\{([^{}]+)\}/g
const IDENTIFIER = /[A-Za-z_$][\w$]*/g
const NOT_A_FLAG = new Set(['true', 'false', 'null', 'undefined', 'typeof', 'void'])
// A CSS rule with no nested block: its selector, then its declarations.
const CSS_RULE = /([^{}]+)\{([^{}]*)\}/g
const CSS_COMMENT = /\/\*[\s\S]*?\*\//g
const CSS_OPACITY = /(?:^|[;\s])(?:opacity\s*:|filter\s*:[^;]*\bopacity\()/
// :not(:disabled) names the enabled state, so it is removed before the selector is read.
const NEGATION = /:not\([^)]*\)/g
const SOURCE = /\.(?:tsx?|jsx?|mjs|css)$/
const TEST = /\.(?:test|spec|stories)\.[^.]+$/

const escapeRegExp = (text) => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

function fadedClassTokens(source) {
  const found = []
  for (const [, token] of source.matchAll(OPACITY_CLASS)) {
    const variants = token.split(':').slice(0, -1)
    const disabled = variants.some((variant) => DISABLED_VARIANT.test(variant))
    const enabledOnly = variants.some((variant) => ENABLED_VARIANT.test(variant)) && !variants.some((variant) => INTERACTION_VARIANT.test(variant))
    if (disabled || enabledOnly) found.push(token)
  }
  return found
}

function switchedFades(source) {
  const flags = new Set()
  for (const [, expression] of source.matchAll(DISABLED_ATTRIBUTE)) {
    for (const [name] of expression.matchAll(IDENTIFIER)) if (!NOT_A_FLAG.has(name)) flags.add(name)
  }
  const found = []
  for (const flag of flags) {
    const name = escapeRegExp(flag)
    const switched = new RegExp(String.raw`\b${name}\b[^;\n'"\`]{0,40}?(?:&&|\?)\s*['"\`]([^'"\`]*\b${FADE}[^'"\`]*)['"\`]`, 'g')
    for (const [, classes] of source.matchAll(switched)) found.push(`${flag} switches '${classes.trim()}'`)
    const inline = new RegExp(String.raw`\bopacity\s*:\s*[^?,}\n]*\b${name}\b[^?,}\n]*\?`)
    if (inline.test(source)) found.push(`${flag} switches an inline opacity`)
  }
  return found
}

function fadedCssRules(source) {
  const found = []
  for (const [, selector, body] of source.replace(CSS_COMMENT, '').matchAll(CSS_RULE)) {
    if (/disabled/.test(selector.replace(NEGATION, '')) && CSS_OPACITY.test(body)) found.push(`${selector.trim()} { opacity }`)
  }
  return found
}

/** Names each faded disabled state in one source file; empty when there is none. */
export function findFadedDisabled(source, path) {
  return path.endsWith('.css') ? fadedCssRules(source) : [...fadedClassTokens(source), ...switchedFades(source)]
}

/** Throws naming every source file under the directory that fades a disabled control. */
export function checkDirectory(directory) {
  const problems = []
  const visit = (dir) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, entry.name)
      if (entry.isDirectory()) visit(path)
      else if (entry.isFile() && SOURCE.test(entry.name) && !TEST.test(entry.name)) {
        const found = findFadedDisabled(readFileSync(path, 'utf8'), path)
        if (found.length) problems.push(`${path}: ${found.join(', ')}`)
      }
    }
  }
  visit(directory)
  if (problems.length) {
    throw new Error(`these files fade a disabled control with opacity; put each control on fairtrade's button classes so its disabled state comes from fairtrade:\n${problems.join('\n')}`)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  checkDirectory(fileURLToPath(new URL('../src/', import.meta.url)))
}
