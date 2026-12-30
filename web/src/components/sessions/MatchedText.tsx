import { matchedWords } from '@/lib/search/matchedWords';

/** The text a search quotes, with the words it matched in bold. No underline: that is a link. */
export function MatchedText({ text, query }: { text: string; query: string }) {
  return matchedWords(text, query).map((part, index) => (part.matched
    ? <mark key={index} className="bg-transparent font-bold text-inherit">{part.text}</mark>
    : part.text));
}
