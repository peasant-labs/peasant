import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import YAML from 'yaml'
import { checkSource } from './assert-no-opacity-disabled.mjs'

const FIXTURE = new URL('./testdata/no-opacity-disabled.yaml', import.meta.url)
const MANIFEST = new URL('./testdata/no-opacity-disabled.manifest.yaml', import.meta.url)
const fixture = YAML.parse(await readFile(FIXTURE, 'utf8'))
const manifest = YAML.parse(await readFile(MANIFEST, 'utf8'))
const names = fixture.cases.map((entry) => entry.name)
assert.equal(new Set(names).size, names.length, 'duplicate fixture case name')
assert.deepEqual([...names].sort(), [...manifest.requiredCaseNames].sort(), 'opacity disabled guard case names')
for (const entry of fixture.cases) {
  if (entry.rejected) assert.throws(() => checkSource(entry.source, entry.path), /fades a disabled control with opacity/, entry.name)
  else assert.doesNotThrow(() => checkSource(entry.source, entry.path), entry.name)
}
console.log('opacity disabled guard fixture cases passed')
