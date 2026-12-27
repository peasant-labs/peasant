import { useEffect, useRef, type RefObject } from 'react';

/** Takes the reader to the top of a list when its page changes and that top is out of sight. */
export function useTopOnPage<Element extends HTMLElement>(page: number): RefObject<Element | null> {
  const top = useRef<Element>(null);
  const turned = useRef(page);
  useEffect(() => {
    if (turned.current === page) return;
    turned.current = page;
    const box = top.current?.getBoundingClientRect();
    if (box && box.top < 0) top.current?.scrollIntoView({ block: 'start' });
  }, [page]);
  return top;
}
