/**
 * What a reader calls a review that a session started and that folds under it.
 * It is one kind of the sessions another session starts, not a word for all of
 * them. Every text of this app that names it takes the word from here.
 */
export const HelperThreadWord = Object.freeze({ One: 'helper thread', Many: 'helper threads' } as const);

/** "1 helper thread", "1,204 helper threads". */
export function helperThreadCount(count: number): string {
  return `${count.toLocaleString('en-US')} ${count === 1 ? HelperThreadWord.One : HelperThreadWord.Many}`;
}
