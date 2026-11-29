/** Canonical UI theme values shared by the theme hook, feedback context, and tests. */
export const THEME_VALUES = ['light', 'dark'] as const;
export type Theme = (typeof THEME_VALUES)[number];

/** Parses a candidate theme string against {@link THEME_VALUES}, returning `null` if unrecognized. */
export function parseTheme(value: string | null | undefined): Theme | null {
  if (typeof value !== 'string') return null;
  for (const candidate of THEME_VALUES) {
    if (candidate === value) return candidate;
  }
  return null;
}
