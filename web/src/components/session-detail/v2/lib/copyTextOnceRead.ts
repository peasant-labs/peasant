/** What a reader is told when the browser refuses a copy. */
export const COPY_REFUSED = 'the browser did not allow the copy. try again.';

/**
 * Copies text that is still being read. The clipboard write starts inside the
 * click and waits for the text, because a browser can refuse one that starts
 * later (Safari does). Without `ClipboardItem` the write has to come after.
 *
 * Rejects when the text can't be read or the browser refuses the write. The
 * clipboard then keeps what it had.
 */
export async function copyTextOnceRead(text: Promise<string>): Promise<void> {
  if (typeof ClipboardItem !== 'undefined' && typeof navigator.clipboard.write === 'function') {
    const plain = text.then((value) => new Blob([value], { type: 'text/plain' }));
    await navigator.clipboard.write([new ClipboardItem({ 'text/plain': plain })]);
    return;
  }
  await navigator.clipboard.writeText(await text);
}
