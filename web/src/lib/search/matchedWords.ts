/** A piece of the text a search quotes: words that were searched, or the text around them. */
export interface TextPart {
  text: string;
  matched: boolean;
}

/** The words of a text as the search index compares them: without case, accents or signs. */
const wordsOf = (text: string): string[] =>
  text.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase().match(/[\p{L}\p{N}\p{Co}]+/gu) ?? [];

const STARTS_WITH_A_WORD = /^[\p{L}\p{N}\p{Co}]/u;
const ENDS_WITH_A_WORD = /[\p{L}\p{M}\p{N}\p{Co}]$/u;

/** Whether searched terms cover every one of the words. Terms that overlap are one match. */
function covered(words: readonly string[], terms: readonly (readonly string[])[]): boolean {
  let end = 0;
  for (let at = 0; at < words.length && at <= end; at += 1) {
    for (const term of terms) if (term.every((word, index) => words[at + index] === word)) end = Math.max(end, at + term.length);
  }
  return words.length > 0 && end === words.length;
}

/**
 * Splits the text a search quotes into the words it matched and the rest.
 *
 * The server puts [ and ] around each match, and the text can have brackets of
 * its own. Only a pair right around searched words is a mark: the server marks
 * every one of them, so in `[[rain]]` the inner pair is the mark. A pair that
 * can't be told for sure stays in the text.
 */
export function matchedWords(text: string, query: string): TextPart[] {
  const terms = query.split(/\s+/).map(wordsOf).filter((words) => words.length > 0);
  const parts: TextPart[] = [];
  const add = (piece: string, matched: boolean) => { if (piece) parts.push({ text: piece, matched }); };
  let from = 0;
  for (let open = text.indexOf('['); open !== -1; open = text.indexOf('[', open + 1)) {
    if (!STARTS_WITH_A_WORD.test(text.slice(open + 1, open + 3))) continue;
    for (let close = text.indexOf(']', open); close !== -1; close = text.indexOf(']', close + 1)) {
      const inside = text.slice(open + 1, close);
      if (!ENDS_WITH_A_WORD.test(inside) || !covered(wordsOf(inside), terms)) continue;
      add(text.slice(from, open), false);
      add(inside, true);
      from = close + 1;
      open = close;
      break;
    }
  }
  add(text.slice(from), false);
  return parts;
}
