import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import YAML from 'yaml';
import { ALL_FEEDBACK_KINDS, ALL_ISSUE_FORM_FIELD_IDS, IssueFormFieldId, type FeedbackKind } from './types';
import { parseStrictYAML, requireExactFields, requireExactRequiredFields, requireRecord } from '@/test/strictYaml';

function findKindByWire(wire: unknown, path: string): FeedbackKind {
  if (typeof wire !== 'string') throw new Error(`${path} must be a string`);
  const match = ALL_FEEDBACK_KINDS.find((item) => item.wire === wire);
  if (!match) throw new Error(`${path} has unknown kind ${JSON.stringify(wire)}`);
  return match;
}

interface IssueFormExpectation {
  readonly name: string;
  readonly type: string;
  readonly labels: readonly string[];
  readonly problemPrompt: string;
  readonly expectationsPrompt: string;
  readonly problemExample: string;
  readonly expectationsExample: string;
}

const ISSUE_FORMS_PATH = 'src/lib/feedback/testdata/issue_forms.yaml';

const ISSUE_FORM_FIELDS = [
  'kind',
  'name',
  'type',
  'labels',
  'problemPrompt',
  'expectationsPrompt',
  'problemExample',
  'expectationsExample',
] as const;

function requireString(value: unknown, path: string): string {
  if (typeof value !== 'string' || value.length === 0) throw new Error(`${path} must be a non-empty string`);
  return value;
}

/** Per-kind form expectations from testdata/issue_forms.yaml; every feedback kind must have exactly one row. */
function loadIssueFormExpectations(): Map<FeedbackKind, IssueFormExpectation> {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), ISSUE_FORMS_PATH), 'utf8'), 'issue forms'),
    'issue forms',
  );
  requireExactFields(root, ['forms'], 'issue forms');
  if (!Array.isArray(root.forms)) throw new Error('issue forms.forms must be an array');
  const byKind = new Map<FeedbackKind, IssueFormExpectation>();
  root.forms.forEach((raw, idx) => {
    const rowPath = `issue forms.forms[${idx}]`;
    const row = requireRecord(raw, rowPath);
    requireExactRequiredFields(row, ISSUE_FORM_FIELDS, rowPath);
    const kind = findKindByWire(row.kind, `${rowPath}.kind`);
    if (byKind.has(kind)) throw new Error(`${rowPath} repeats kind ${kind.wire}`);
    if (!Array.isArray(row.labels)) throw new Error(`${rowPath}.labels must be an array`);
    byKind.set(kind, {
      name: requireString(row.name, `${rowPath}.name`),
      type: requireString(row.type, `${rowPath}.type`),
      labels: row.labels.map((label, i) => requireString(label, `${rowPath}.labels[${i}]`)),
      problemPrompt: requireString(row.problemPrompt, `${rowPath}.problemPrompt`),
      expectationsPrompt: requireString(row.expectationsPrompt, `${rowPath}.expectationsPrompt`),
      // YAML block scalars end with a newline; the forms and the app compare without it.
      problemExample: requireString(row.problemExample, `${rowPath}.problemExample`).trimEnd(),
      expectationsExample: requireString(row.expectationsExample, `${rowPath}.expectationsExample`).trimEnd(),
    });
  });
  const missing = ALL_FEEDBACK_KINDS.filter((kind) => !byKind.has(kind)).map((kind) => kind.wire);
  if (missing.length > 0) throw new Error(`issue forms has no row for kind(s): ${missing.join(', ')}`);
  return byKind;
}

describe('in-app issue forms', () => {
  it('form-ids-and-labels-match', () => {
    const expectedIds = ALL_ISSUE_FORM_FIELD_IDS.map((field) => field.wire);
    const expectedLabels = ALL_ISSUE_FORM_FIELD_IDS.map((field) => field.label);
    const expectedMeta = loadIssueFormExpectations();

    for (const kind of ALL_FEEDBACK_KINDS) {
      const templatePath = resolve(process.cwd(), '../.github/ISSUE_TEMPLATE', kind.template);
      const doc = requireRecord(YAML.parse(readFileSync(templatePath, 'utf8')), kind.template);
      const expected = expectedMeta.get(kind)!;

      expect(doc.name).toBe(expected.name);
      expect(doc.type).toBe(expected.type);
      expect(doc.labels).toEqual(expected.labels);
      expect(typeof doc.description).toBe('string');
      expect((doc.description as string).length).toBeGreaterThan(0);
      expect(Array.isArray(doc.body)).toBe(true);

      const blocks = doc.body as unknown[];
      const warningBlock = requireRecord(blocks[0], `${kind.template}.body[0]`);
      expect(warningBlock.type).toBe('markdown');
      expect('id' in warningBlock).toBe(false);

      const textareaBlocks = blocks.slice(1);
      const actualIds: string[] = [];
      const actualLabels: string[] = [];

      for (const [idx, rawBlock] of textareaBlocks.entries()) {
        const block = requireRecord(rawBlock, `${kind.template}.body[${idx + 1}]`);
        expect(block.type).toBe('textarea');
        expect(typeof block.id).toBe('string');
        actualIds.push(block.id as string);

        const attrs = requireRecord(block.attributes, `${kind.template}.body[${idx + 1}].attributes`);
        expect(typeof attrs.label).toBe('string');
        actualLabels.push(attrs.label as string);
        expect('render' in attrs).toBe(false);

        const validations = requireRecord(block.validations, `${kind.template}.body[${idx + 1}].validations`);
        // No screenshot is needed to report something, and no link can bring one.
        expect(validations.required).toBe(block.id !== IssueFormFieldId.Screenshots.wire);

        if (block.id === IssueFormFieldId.Details.wire) {
          expect(attrs.value).toContain('## Problem Statement');
          // GitHub puts a linked value back over an image pasted here, so nothing asks for one.
          expect(`${attrs.description} ${attrs.value}`).not.toMatch(/image|screenshot/i);
          expect(attrs.value).toContain(`${expected.problemPrompt}\n${expected.problemExample}`);
          expect(attrs.value).toContain('## User Requirements and Expectations');
          expect(attrs.value).toContain(`${expected.expectationsPrompt}\n${expected.expectationsExample}`);
          expect(attrs.value).toContain('<!-- optional: what would ensure user satisfaction -->');
        } else if (block.id === IssueFormFieldId.Environment.wire) {
          expect(attrs.value).toContain('<!-- user system -->');
          expect(String(attrs.description)).toContain('peasant version');
        } else {
          expect('value' in attrs).toBe(false);
        }
      }

      expect(actualIds).toEqual(expectedIds);
      expect(actualLabels).toEqual(expectedLabels);
    }
  });
});
