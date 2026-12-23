'use client';

import { useEffect, useRef } from 'react';

/** Controls that already do something with Enter, or that a person types into. */
const OWNS_ENTER = 'a[href], button, select, textarea, summary, [contenteditable="true"], [role="switch"], [role="dialog"] *, input:not([type="radio"]):not([type="checkbox"])';
const TAKES_TEXT = 'input:not([type="radio"]):not([type="checkbox"]), textarea, select, [contenteditable="true"]';

/**
 * Enter runs the page's one primary action, as its `enter` hint says. A focused
 * control that has its own use for Enter keeps it, and a held key runs nothing.
 */
export function useEnterAction(action: (() => void) | null): void {
  const latest = useRef(action);
  useEffect(() => {
    latest.current = action;
  });
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'Enter' || event.repeat || event.defaultPrevented || event.isComposing) return;
      if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
      if (event.target instanceof Element && event.target.closest(OWNS_ENTER) !== null) return;
      // A dialog over the page has actions of its own.
      if (latest.current === null || document.querySelector('[aria-modal="true"]') !== null) return;
      event.preventDefault();
      latest.current();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);
}

/** `/` moves to the search box, unless the person is typing somewhere. */
export function useSlashFocus(focus: () => void): void {
  const latest = useRef(focus);
  useEffect(() => {
    latest.current = focus;
  });
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== '/' || event.metaKey || event.ctrlKey || event.altKey || event.defaultPrevented) return;
      if (event.target instanceof Element && event.target.closest(TAKES_TEXT) !== null) return;
      event.preventDefault();
      latest.current();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);
}
