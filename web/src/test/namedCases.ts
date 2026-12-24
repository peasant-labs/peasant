import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from './strictYaml';

/**
 * The `cases` of a YAML fixture, checked against the names its manifest
 * (`<file>.manifest.yaml`) requires, so a deleted case fails.
 */
export function loadNamedCases<Case extends { name: string }>(path: string): Case[] {
  const read = (file: string) => requireRecord(parseStrictYAML(readFileSync(resolve(process.cwd(), file), 'utf8'), file), file);
  const fixture = read(path);
  const manifest = read(path.replace(/\.yaml$/, '.manifest.yaml'));
  requireExactRequiredFields(fixture, ['cases'], path);
  requireExactRequiredFields(manifest, ['requiredNames'], `${path} manifest`);
  const rows = (fixture.cases as unknown[]).map((row, index) => requireRecord(row, `${path}.cases[${index}]`));
  requireUniqueNames(rows, `${path}.cases`);
  const missing = (manifest.requiredNames as string[]).filter((name) => !rows.some((row) => row.name === name));
  if (missing.length > 0) throw new Error(`${path} is missing required cases: ${missing.join(', ')}`);
  return rows as unknown as Case[];
}
