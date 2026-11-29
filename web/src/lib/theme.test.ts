import { describe, expect, it } from 'vitest';
import { parseTheme, THEME_VALUES } from './theme';

describe('parseTheme', () => {
  it('accepts every member of THEME_VALUES', () => {
    for (const theme of THEME_VALUES) {
      expect(parseTheme(theme)).toBe(theme);
    }
  });

  it('returns null for unrecognized or missing values', () => {
    expect(parseTheme('chartreuse')).toBeNull();
    expect(parseTheme('')).toBeNull();
    expect(parseTheme('DARK')).toBeNull();
    expect(parseTheme(null)).toBeNull();
    expect(parseTheme(undefined)).toBeNull();
  });
});
