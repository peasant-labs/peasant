import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import YAML from 'yaml'
import { caseDependentFiles } from './assert-lint-project-case.mjs'

const FIXTURE = new URL('./testdata/lint-project-case.yaml', import.meta.url)
const MANIFEST = new URL('./testdata/lint-project-case.manifest.yaml', import.meta.url)
const fixture = YAML.parse(await readFile(FIXTURE, 'utf8'))
const manifest = YAML.parse(await readFile(MANIFEST, 'utf8'))
const names = fixture.cases.map((entry) => entry.name)
assert.equal(new Set(names).size, names.length, 'duplicate fixture case name')
assert.deepEqual([...names].sort(), [...manifest.requiredCaseNames].sort(), 'lint project case names')
for (const entry of fixture.cases) {
  const problems = caseDependentFiles({ include: entry.include, exclude: entry.exclude }, entry.files)
  assert.equal(problems.length > 0, entry.caseDependent, `${entry.name}: ${problems.join('; ') || 'no problem reported'}`)
}
console.log('lint project case fixture cases passed')
