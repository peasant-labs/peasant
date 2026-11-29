import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { parseStrictYAML, requireExactRequiredFields, requireRecord, requireUniqueNames } from '@/test/strictYaml';
import { isGroupIn } from './groupIds';

const FIXTURE_PATH = 'src/lib/table/testdata/group_ids_cases.yaml';

interface IsGroupInCase {
  name: string;
  groupId: string;
  wire: string;
  expected: boolean;
}

function loadCases(): IsGroupInCase[] {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8'), 'group_ids_cases'),
    'group_ids_cases',
  );
  requireExactRequiredFields(root, ['requiredNames', 'cases'], 'group_ids_cases');
  const requiredNames = root.requiredNames;
  if (!Array.isArray(requiredNames) || requiredNames.some((name) => typeof name !== 'string' || name.length === 0)) {
    throw new Error('group_ids_cases.requiredNames must be non-empty strings');
  }
  if (!Array.isArray(root.cases)) throw new Error('group_ids_cases.cases must be an array');
  const cases = root.cases.map((row, index) => {
    const record = requireRecord(row, `group_ids_cases.cases[${index}]`);
    requireExactRequiredFields(record, ['name', 'groupId', 'wire', 'expected'], `group_ids_cases.cases[${index}]`);
    if (typeof record.name !== 'string' || typeof record.groupId !== 'string' || typeof record.wire !== 'string' || typeof record.expected !== 'boolean') {
      throw new Error(`group_ids_cases.cases[${index}] has a field of the wrong type`);
    }
    return record as unknown as IsGroupInCase;
  });
  requireUniqueNames(cases as unknown as Record<string, unknown>[], 'group_ids_cases.cases');
  const names = cases.map((row) => row.name);
  const missing = (requiredNames as string[]).filter((name) => !names.includes(name));
  const undeclared = names.filter((name) => !(requiredNames as string[]).includes(name));
  if (missing.length > 0 || undeclared.length > 0) {
    throw new Error(`group_ids_cases cases must match requiredNames (missing: ${missing.join(', ') || 'none'}; undeclared: ${undeclared.join(', ') || 'none'})`);
  }
  return cases;
}

describe('isGroupIn', () => {
  for (const row of loadCases()) {
    it(row.name, () => {
      expect(isGroupIn(row.groupId, { wire: row.wire })).toBe(row.expected);
    });
  }
});
