import { ALL_MASK_CATEGORIES, MaskCategory, MaskMode } from './types';

/** Elements excluded from all feedback captures (the widget itself and the dev overlay). */
export const FEEDBACK_EXCLUDE_SELECTORS: readonly string[] = Object.freeze([
  '[data-feedback-widget]',
  '[data-fb]',
  // The shade behind fairtrade's sidebar on a phone, where the sidebar opens the panel.
  '.asb-scrim',
]);

export const FEEDBACK_MASK_ATTRIBUTE = 'data-feedback-mask' as const;

export type FeedbackMaskProps = {
  readonly [FEEDBACK_MASK_ATTRIBUTE]: MaskCategory['wire'];
};

const NO_MASK_PROPS: Partial<FeedbackMaskProps> = Object.freeze({});

/** Returns the typed mask attribute props for a Peasant mount point. */
export function feedbackMaskProps(category: MaskCategory): FeedbackMaskProps {
  return { [FEEDBACK_MASK_ATTRIBUTE]: category.wire };
}

/** Returns the typed mask attribute props when `category` is defined and `enabled` is true. */
export function conditionalFeedbackMaskProps(
  category: MaskCategory | undefined,
  enabled = true,
): Partial<FeedbackMaskProps> {
  return enabled && category ? feedbackMaskProps(category) : NO_MASK_PROPS;
}

function maskAttributeSelector(category: MaskCategory): string {
  return `[${FEEDBACK_MASK_ATTRIBUTE}="${category.wire}"]`;
}

const EXTRA_SELECTORS_BY_CATEGORY: Readonly<Record<MaskCategory['wire'], readonly string[]>> = Object.freeze({
  [MaskCategory.TranscriptContent.wire]: Object.freeze([]),
  [MaskCategory.SensitiveInputs.wire]: Object.freeze([
    'input[type="password"]',
    // The signed-in name in fairtrade's sidebar, which takes no attribute of ours.
    '.asb-account',
  ]),
});

/**
 * Canonical CSS selectors masked during capture, derived from `ALL_MASK_CATEGORIES`.
 * `TranscriptContent` is masked by default and toggleable after explicit warning;
 * `SensitiveInputs` stays masked in every mode.
 */
export const FEEDBACK_MASK_TARGETS: Readonly<Record<MaskCategory['wire'], readonly string[]>> = Object.freeze(
  Object.fromEntries(
    ALL_MASK_CATEGORIES.map((category) => [
      category.wire,
      Object.freeze([maskAttributeSelector(category), ...EXTRA_SELECTORS_BY_CATEGORY[category.wire]]),
    ]),
  ) as Record<MaskCategory['wire'], readonly string[]>,
);

const MASKED_SELECTORS: readonly string[] = Object.freeze(
  ALL_MASK_CATEGORIES.flatMap((category) => FEEDBACK_MASK_TARGETS[category.wire]),
);

function staysMaskedWhenUnmasked(category: MaskCategory): boolean {
  const wire = category.wire;
  switch (wire) {
    case MaskCategory.TranscriptContent.wire:
      return false;
    case MaskCategory.SensitiveInputs.wire:
      return true;
    default: {
      const exhaustive: never = wire;
      throw new TypeError(`Unknown mask category: ${String(exhaustive)}`);
    }
  }
}

const UNMASKED_SELECTORS: readonly string[] = Object.freeze(
  ALL_MASK_CATEGORIES.filter(staysMaskedWhenUnmasked).flatMap(
    (category) => FEEDBACK_MASK_TARGETS[category.wire],
  ),
);

/** Returns the active mask selectors for the given `MaskMode`. */
export function selectorsForMaskMode(mode: MaskMode): readonly string[] {
  const wire = mode.wire;
  switch (wire) {
    case MaskMode.Masked.wire:
      return MASKED_SELECTORS;
    case MaskMode.Unmasked.wire:
      return UNMASKED_SELECTORS;
    default: {
      const exhaustive: never = wire;
      throw new TypeError(`Unknown mask mode: ${String(exhaustive)}`);
    }
  }
}

/** True when `el` is or sits inside an element covered by `mode` masking. */
export function isInsideMaskedElement(el: Element, mode: MaskMode = MaskMode.Masked): boolean {
  const selectors = selectorsForMaskMode(mode);
  if (selectors.length === 0) return false;
  return el.closest(selectors.join(', ')) !== null;
}

const MASK_BAR_COLOR = 'var(--ink-3)';
const MASK_BLOCK_BACKGROUND = 'var(--surface-2)';

function buildCategoryMaskRules(category: MaskCategory): string {
  const selectors = FEEDBACK_MASK_TARGETS[category.wire];
  const wire = category.wire;
  switch (wire) {
    case MaskCategory.TranscriptContent.wire: {
      // Mask only text and non-UI content media so card chrome, borders,
      // layout, and UI icons (<svg>) remain legible when reporting UI bugs.
      const textTargets = selectors
        .flatMap((selector) => [selector, `${selector} *:not(svg):not(svg *)`])
        .join(',\n');
      const iconTargets = selectors.map((selector) => `${selector} svg`).join(',\n');
      const svgTextTargets = selectors
        .flatMap((selector) => [`${selector} svg text`, `${selector} svg tspan`])
        .join(',\n');
      const mediaTargets = selectors
        .flatMap((selector) => [
          `${selector}:is(img, canvas, video)`,
          `${selector} img`,
          `${selector} canvas`,
          `${selector} video`,
        ])
        .join(',\n');
      return [
        `${textTargets} {`,
        '  color: transparent !important;',
        '  -webkit-text-fill-color: transparent !important;',
        // A solid bar for each line. Never a blur: it keeps the shape of the letters,
        // and these images go into a public issue.
        '  text-shadow: none !important;',
        // Longhands: Safari drops a shorthand that has a thickness.
        '  text-decoration-line: line-through !important;',
        '  text-decoration-style: solid !important;',
        `  text-decoration-color: ${MASK_BAR_COLOR} !important;`,
        '  text-decoration-thickness: 1em !important;',
        '  caret-color: transparent !important;',
        '}',
        `${iconTargets} {`,
        '  color: var(--ink-2) !important;',
        '}',
        `${svgTextTargets} {`,
        '  fill: transparent !important;',
        '}',
        `${mediaTargets} {`,
        '  visibility: hidden !important;',
        '}',
      ].join('\n');
    }
    case MaskCategory.SensitiveInputs.wire: {
      const blockTargets = selectors.flatMap((selector) => [selector, `${selector} *`]).join(',\n');
      const mediaTargets = selectors
        .flatMap((selector) => [
          `${selector}:is(img, svg, canvas, video)`,
          `${selector} img`,
          `${selector} svg`,
          `${selector} canvas`,
          `${selector} video`,
        ])
        .join(',\n');
      return [
        `${blockTargets} {`,
        '  color: transparent !important;',
        '  -webkit-text-fill-color: transparent !important;',
        '  text-shadow: none !important;',
        `  background: ${MASK_BLOCK_BACKGROUND} !important;`,
        '}',
        `${mediaTargets} {`,
        '  visibility: hidden !important;',
        '}',
      ].join('\n');
    }
    default: {
      const exhaustive: never = wire;
      throw new TypeError(`Unknown mask category: ${String(exhaustive)}`);
    }
  }
}

/**
 * Generates temporary stylesheet rules that put a solid bar over transcript prose in place
 * (preserving layout chrome and SVG icons) while blocking sensitive inputs solidly
 * and hiding content media.
 */
export function buildMaskStyleCss(mode: MaskMode): string {
  const activeCategories =
    mode.wire === MaskMode.Masked.wire
      ? ALL_MASK_CATEGORIES
      : ALL_MASK_CATEGORIES.filter(staysMaskedWhenUnmasked);
  if (activeCategories.length === 0) return '';
  return activeCategories.map(buildCategoryMaskRules).join('\n');
}
