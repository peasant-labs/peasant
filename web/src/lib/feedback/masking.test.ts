import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import {
  parseStrictYAML,
  requireExactRequiredFields,
  requireRecord,
  requireUniqueNames,
} from '@/test/strictYaml';
import {
  buildMaskStyleCss,
  conditionalFeedbackMaskProps,
  FEEDBACK_EXCLUDE_SELECTORS,
  FEEDBACK_MASK_ATTRIBUTE,
  FEEDBACK_MASK_TARGETS,
  feedbackMaskProps,
  isInsideMaskedElement,
  replaceMaskedContent,
  selectorsForMaskMode,
} from './masking';
import { ALL_MASK_CATEGORIES, ALL_MASK_MODES, MaskCategory, MaskMode } from './types';

const FIXTURE_PATH = 'src/lib/feedback/testdata/masking_cases.yaml';

const CATEGORY_BY_WIRE: Readonly<Record<string, MaskCategory>> = Object.fromEntries(
  ALL_MASK_CATEGORIES.map((member) => [member.wire, member]),
);

const MODE_BY_WIRE: Readonly<Record<string, MaskMode>> = Object.fromEntries(
  ALL_MASK_MODES.map((member) => [member.wire, member]),
);

function loadInventory(root: Record<string, unknown>, key: string): Record<string, unknown>[] {
  const inventory = requireRecord(root[key], `masking_cases.${key}`);
  requireExactRequiredFields(inventory, ['requiredNames', 'cases'], `masking_cases.${key}`);
  const requiredNames = inventory.requiredNames;
  if (
    !Array.isArray(requiredNames) ||
    requiredNames.length === 0 ||
    requiredNames.some((name) => typeof name !== 'string' || name.length === 0) ||
    new Set(requiredNames).size !== requiredNames.length
  ) {
    throw new Error(`masking_cases.${key}.requiredNames must be unique non-empty strings`);
  }
  if (!Array.isArray(inventory.cases) || inventory.cases.length === 0) {
    throw new Error(`masking_cases.${key}.cases must be a non-empty array`);
  }
  const cases = inventory.cases.map((row, index) => requireRecord(row, `masking_cases.${key}.cases[${index}]`));
  requireUniqueNames(cases, `masking_cases.${key}.cases`);
  const names = cases.map((row) => row.name as string);
  const missing = (requiredNames as string[]).filter((name) => !names.includes(name));
  const undeclared = names.filter((name) => !(requiredNames as string[]).includes(name));
  if (missing.length > 0 || undeclared.length > 0) {
    throw new Error(
      `masking_cases.${key} cases must match requiredNames (missing: ${missing.join(', ') || 'none'}; undeclared: ${undeclared.join(', ') || 'none'})`,
    );
  }
  return cases;
}

interface MatchCase {
  name: string;
  html: string;
  target: string;
  mode: string;
  expectedMasked: boolean;
}

interface ReplaceCase {
  name: string;
  html: string;
  pick: string;
  mode: string;
  expected: string;
}

interface CssCase {
  name: string;
  mode: string;
  mustContain: string[];
  mustNotContain: string[];
}

interface PropsCase {
  name: string;
  category: string;
  expectedWire: string;
}

interface ConditionalPropsCase {
  name: string;
  category: string | null;
  enabled: boolean | null;
  expectedWire: string | null;
}

function loadFixture() {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8'), 'masking_cases'),
    'masking_cases',
  );
  requireExactRequiredFields(root, ['matchCases', 'replaceCases', 'cssCases', 'propsCases', 'conditionalPropsCases'], 'masking_cases');

  const matchCases = loadInventory(root, 'matchCases').map((row, index) => {
    requireExactRequiredFields(row, ['name', 'html', 'target', 'mode', 'expectedMasked'], `matchCases[${index}]`);
    if (typeof row.mode !== 'string' || !(row.mode in MODE_BY_WIRE)) {
      throw new Error(`matchCases[${index}].mode is invalid`);
    }
    return row as unknown as MatchCase;
  });

  const replaceCases = loadInventory(root, 'replaceCases').map((row, index) => {
    requireExactRequiredFields(row, ['name', 'html', 'pick', 'mode', 'expected'], `replaceCases[${index}]`);
    if (typeof row.mode !== 'string' || !(row.mode in MODE_BY_WIRE)) {
      throw new Error(`replaceCases[${index}].mode is invalid`);
    }
    return row as unknown as ReplaceCase;
  });

  const cssCases = loadInventory(root, 'cssCases').map((row, index) => {
    requireExactRequiredFields(row, ['name', 'mode', 'mustContain', 'mustNotContain'], `cssCases[${index}]`);
    if (typeof row.mode !== 'string' || !(row.mode in MODE_BY_WIRE)) {
      throw new Error(`cssCases[${index}].mode is invalid`);
    }
    return row as unknown as CssCase;
  });

  const propsCases = loadInventory(root, 'propsCases').map((row, index) => {
    requireExactRequiredFields(row, ['name', 'category', 'expectedWire'], `propsCases[${index}]`);
    if (typeof row.category !== 'string' || !(row.category in CATEGORY_BY_WIRE)) {
      throw new Error(`propsCases[${index}].category is invalid`);
    }
    if (typeof row.expectedWire !== 'string' || !(row.expectedWire in CATEGORY_BY_WIRE)) {
      throw new Error(`propsCases[${index}].expectedWire is invalid`);
    }
    return row as unknown as PropsCase;
  });

  const conditionalPropsCases = loadInventory(root, 'conditionalPropsCases').map((row, index) => {
    requireExactRequiredFields(row, ['name', 'category', 'enabled', 'expectedWire'], `conditionalPropsCases[${index}]`);
    if (row.category !== null && (typeof row.category !== 'string' || !(row.category in CATEGORY_BY_WIRE))) {
      throw new Error(`conditionalPropsCases[${index}].category is invalid`);
    }
    if (row.enabled !== null && typeof row.enabled !== 'boolean') {
      throw new Error(`conditionalPropsCases[${index}].enabled is invalid`);
    }
    if (row.expectedWire !== null && (typeof row.expectedWire !== 'string' || !(row.expectedWire in CATEGORY_BY_WIRE))) {
      throw new Error(`conditionalPropsCases[${index}].expectedWire is invalid`);
    }
    return row as unknown as ConditionalPropsCase;
  });

  return { matchCases, replaceCases, cssCases, propsCases, conditionalPropsCases };
}

const fixture = loadFixture();

describe('masking', () => {
  afterEach(() => {
    document.body.innerHTML = '';
  });

  it('derives targets and attribute props for every MaskCategory without leaf-class selectors', () => {
    expect(FEEDBACK_EXCLUDE_SELECTORS).toEqual(['[data-feedback-widget]', '[data-fb]', '.asb-scrim']);
    for (const category of ALL_MASK_CATEGORIES) {
      expect(feedbackMaskProps(category)).toEqual({ [FEEDBACK_MASK_ATTRIBUTE]: category.wire });
      expect(FEEDBACK_MASK_TARGETS[category.wire]).toContain(`[${FEEDBACK_MASK_ATTRIBUTE}="${category.wire}"]`);
    }
    expect(FEEDBACK_MASK_TARGETS[MaskCategory.TranscriptContent.wire]).toEqual([
      `[${FEEDBACK_MASK_ATTRIBUTE}="${MaskCategory.TranscriptContent.wire}"]`,
    ]);
    expect(FEEDBACK_MASK_TARGETS[MaskCategory.SensitiveInputs.wire]).toEqual([
      `[${FEEDBACK_MASK_ATTRIBUTE}="${MaskCategory.SensitiveInputs.wire}"]`,
      'input[type="password"]',
      '.asb-account',
      '.srow-error',
    ]);
    expect(selectorsForMaskMode(MaskMode.Masked)).toEqual([
      ...FEEDBACK_MASK_TARGETS[MaskCategory.TranscriptContent.wire],
      ...FEEDBACK_MASK_TARGETS[MaskCategory.SensitiveInputs.wire],
    ]);
    expect(selectorsForMaskMode(MaskMode.Unmasked)).toEqual([
      ...FEEDBACK_MASK_TARGETS[MaskCategory.SensitiveInputs.wire],
    ]);
  });

  it.each(fixture.matchCases)('match: $name', (c) => {
    document.body.innerHTML = c.html;
    const el = document.body.querySelector(c.target);
    expect(el).not.toBeNull();
    expect(isInsideMaskedElement(el!, MODE_BY_WIRE[c.mode])).toBe(c.expectedMasked);
  });

  it.each(fixture.replaceCases)('replace: $name', (c) => {
    document.body.innerHTML = c.html;
    const el = document.body.querySelector(c.pick)!;
    replaceMaskedContent(el, (part) => isInsideMaskedElement(part, MODE_BY_WIRE[c.mode]));
    expect(document.body.innerHTML).toBe(c.expected);
  });

  it.each(fixture.cssCases)('css: $name', (c) => {
    const css = buildMaskStyleCss(MODE_BY_WIRE[c.mode]);
    for (const snippet of c.mustContain) {
      expect(css).toContain(snippet);
    }
    for (const snippet of c.mustNotContain) {
      expect(css).not.toContain(snippet);
    }
  });

  it('transcript mask obscures only text and non-SVG media while sensitive inputs keep solid background blocks', () => {
    const maskedCss = buildMaskStyleCss(MaskMode.Masked);
    const [transcriptSection, sensitiveSection] = maskedCss.split('[data-feedback-mask="sensitive-inputs"],');
    // A shadow keeps the shape of the letters, so blurred text can be read back.
    expect(maskedCss.match(/text-shadow: [^;]+;/g)).toEqual(['text-shadow: none !important;', 'text-shadow: none !important;']);
    expect(transcriptSection).toContain('text-decoration-thickness: 1em !important;');
    expect(transcriptSection).not.toContain('background:');
    expect(transcriptSection).toContain('[data-feedback-mask="transcript-content"] svg {\n  color: var(--ink-2) !important;\n}');
    expect(transcriptSection).toContain('[data-feedback-mask="transcript-content"] img');
    const transcriptMediaRule = transcriptSection.slice(
      transcriptSection.indexOf('[data-feedback-mask="transcript-content"]:is('),
    );
    expect(transcriptMediaRule).toContain('visibility: hidden !important;');
    expect(transcriptMediaRule).not.toContain('svg');
    expect(sensitiveSection).toContain('background: var(--surface-2) !important;');
    expect(sensitiveSection).toContain('[data-feedback-mask="sensitive-inputs"] svg');
  });

  it.each(fixture.propsCases)('props: $name', (c) => {
    expect(feedbackMaskProps(CATEGORY_BY_WIRE[c.category])).toEqual({
      [FEEDBACK_MASK_ATTRIBUTE]: c.expectedWire,
    });
  });

  it.each(fixture.conditionalPropsCases)('conditionalProps: $name', (c) => {
    const category = c.category === null ? undefined : CATEGORY_BY_WIRE[c.category];
    const props =
      c.enabled === null ? conditionalFeedbackMaskProps(category) : conditionalFeedbackMaskProps(category, c.enabled);
    expect(props).toEqual(c.expectedWire === null ? {} : { [FEEDBACK_MASK_ATTRIBUTE]: c.expectedWire });
  });
});
