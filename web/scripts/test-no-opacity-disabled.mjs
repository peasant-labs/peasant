import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { readFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import YAML from 'yaml'
import { checkDirectory, findFadedDisabled } from './assert-no-opacity-disabled.mjs'

const FIXTURE = new URL('./testdata/no-opacity-disabled.yaml', import.meta.url)
const MANIFEST = new URL('./testdata/no-opacity-disabled.manifest.yaml', import.meta.url)
const fixture = YAML.parse(await readFile(FIXTURE, 'utf8'))
const manifest = YAML.parse(await readFile(MANIFEST, 'utf8'))
const names = fixture.cases.map((entry) => entry.name)
assert.equal(new Set(names).size, names.length, 'duplicate fixture case name')
assert.deepEqual([...names].sort(), [...manifest.requiredCaseNames].sort(), 'opacity disabled guard case names')
for (const entry of fixture.cases) {
  assert.deepEqual(findFadedDisabled(entry.source, entry.path), entry.reports, entry.name)
}

// The directory check names every faded file in one failure, not only the first it reads.
const directory = mkdtempSync(join(tmpdir(), 'opacity-disabled-guard-'))
try {
  const faded = fixture.cases.filter((entry) => entry.reports.length > 0)
  faded.forEach((entry, i) => writeFileSync(join(directory, `${i}-${entry.path}`), entry.source))
  assert.throws(() => checkDirectory(directory), (error) => faded.every((entry, i) => error.message.includes(`${i}-${entry.path}:`)), 'every faded file is named')
} finally {
  rmSync(directory, { recursive: true, force: true })
}
console.log('opacity disabled guard fixture cases passed')
