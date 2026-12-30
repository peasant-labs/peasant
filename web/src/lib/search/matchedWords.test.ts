import { describe, expect, it } from 'vitest';
import { loadNamedCases } from '@/test/namedCases';
import { matchedWords } from './matchedWords';

interface Case { name: string; query: string; text: string; shows: string }

const FIXTURE = 'src/lib/search/testdata/matched_words.yaml';

describe('matchedWords', () => {
  it.each(loadNamedCases<Case>(FIXTURE))('$name', ({ query, text, shows }) => {
    expect(matchedWords(text, query).map((part) => (part.matched ? `«${part.text}»` : part.text)).join('')).toBe(shows);
  });
});
