/** What an element says, with « and » around the words it marks. */
export function markedText(element: Element): string {
  const copy = element.cloneNode(true) as Element;
  copy.querySelectorAll('mark').forEach((mark) => mark.replaceWith(`«${mark.textContent}»`));
  return copy.textContent ?? '';
}
