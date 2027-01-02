import type { CSSProperties } from 'react';
import { isHarness } from '@peasant-labs/schema';
import { BrandMark, providerAccent } from '@peasant-labs/fairtrade/ui';

/** The property setup.css reads for a brand's mark in the first-sessions tree. */
export function markProperty(brand: string): `--${string}` {
  return `--setup-mark-${brand}`;
}

/**
 * The mark fairtrade draws for a harness, as `data-brand` names it. It is read off the
 * mark itself: fairtrade keeps the table of harnesses and marks, and exports no lookup
 * of it. Its `resolveBrand` knows the marks' own names only, not every harness id.
 */
function brandOf(harness: string): string | undefined {
  return BrandMark({ name: harness })?.props['data-brand'];
}

/**
 * The colour of each harness's mark, as style properties for the tree that draws
 * them. fairtrade's tree draws its marks in the text's colour, and the colours are
 * fairtrade's own, so they are handed over by name and never restated.
 */
export function harnessMarkColors(harnesses: readonly string[]): CSSProperties {
  const colors: Record<string, string> = {};
  for (const harness of harnesses) {
    if (!isHarness(harness)) continue;
    const brand = brandOf(harness);
    if (brand !== undefined) colors[markProperty(brand)] = `var(--${providerAccent(harness)})`;
  }
  return colors as CSSProperties;
}
