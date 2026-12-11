// Test for the license classifier, the copyleft guard's brain: PERMISSIVE and
// RECIPROCAL may ship; WEAK (LGPL), STRONG (GPL/AGPL/SSPL) and UNKNOWN fail the notices
// build closed. Run: node scripts/gen-web-notices.test.mjs (wired into the
// notices CI gate). Cases live in testdata/license-classification.yaml; the
// manifest names every case so one cannot be dropped silently.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import YAML from 'yaml'
import { SHIPPABLE, classify } from './gen-web-notices.mjs'

const FIXTURE = new URL('./testdata/license-classification.yaml', import.meta.url)
const MANIFEST = new URL('./testdata/license-classification.manifest.yaml', import.meta.url)
const fixture = YAML.parse(await readFile(FIXTURE, 'utf8'))
const manifest = YAML.parse(await readFile(MANIFEST, 'utf8'))
const names = fixture.cases.map((entry) => entry.name)
assert.equal(new Set(names).size, names.length, 'duplicate fixture case name')
assert.deepEqual([...names].sort(), [...manifest.requiredCaseNames].sort(), 'license classification case names')
assert.deepEqual([...SHIPPABLE].sort(), ['PERMISSIVE', 'RECIPROCAL'], 'only permissive and reciprocal licenses ship')

for (const entry of fixture.cases) {
  assert.equal(classify(entry.spdx), entry.bucket, `${entry.name}: ${JSON.stringify(entry.spdx)}`)
}
console.log('license classification fixture cases passed')
