import type { CSSProperties } from 'react';
import { isHarness } from '@peasant-labs/schema';
import { PROVIDER_ACCENT, resolveBrand } from '@/lib/ft-ui';

/** The property setup.css reads for a brand's mark in the first-sessions tree. */
export function markProperty(brand: string): `--${string}` {
  return `--setup-mark-${brand}`;
}

/**
 * The colour of each harness's mark, as style properties for the tree that draws
 * them. fairtrade's tree draws its marks in the text's colour, and the colours are
 * fairtrade's own, so they are handed over by name and never restated.
 */
export function harnessMarkColors(harnesses: readonly string[]): CSSProperties {
  const colors: Record<string, string> = {};
  for (const harness of harnesses) {
    const brand = resolveBrand(harness);
    if (brand !== null && isHarness(harness)) colors[markProperty(brand)] = `var(--${PROVIDER_ACCENT[harness]})`;
  }
  return colors as CSSProperties;
}
