import { useEffect, type RefObject } from 'react';

const TYPING = 'input:not([type="checkbox"], [type="radio"], [type="button"]), textarea, select, [contenteditable=""], [contenteditable="true"]';

/**
 * `/` moves focus to a search box. The key is left alone while the reader is
 * typing, while a dialog is open, and when it is part of a browser shortcut.
 */
export function useSlashFocus(target: RefObject<HTMLInputElement | null>): void {
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== '/' || event.metaKey || event.ctrlKey || event.altKey || event.defaultPrevented) return;
      if (event.target instanceof Element && event.target.closest(TYPING)) return;
      if (!target.current || document.querySelector('[role="dialog"], dialog[open]')) return;
      event.preventDefault();
      target.current.focus();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [target]);
}
