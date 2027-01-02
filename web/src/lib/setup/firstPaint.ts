import { SETUP_EXITED_KEY } from './exit';

/**
 * What the browser remembers so that a page is drawn without waiting for the
 * server to say whether setup was saved. Until that is known, and while the person
 * is sent to setup, the shell draws nothing (globals.css, `.first-run-hold`): an
 * install with no setup would otherwise show home for a moment first. A browser
 * that has seen a saved setup, and a tab in which setup was left, do not wait.
 *
 * Kept in a module with no client directive, so the root layout can inline the
 * script's text.
 */
export const SETUP_SAVED_KEY = 'peasant.setup-saved';

/** On the root element while pages are drawn without waiting. */
export const PAGES_OPEN_ATTRIBUTE = 'data-pages-open';

/** Runs in the document head, before the body is painted. */
export const FIRST_PAINT_SCRIPT = `(function(){try{if(localStorage.getItem(${JSON.stringify(SETUP_SAVED_KEY)})!==null||sessionStorage.getItem(${JSON.stringify(SETUP_EXITED_KEY)})!==null){document.documentElement.setAttribute(${JSON.stringify(PAGES_OPEN_ATTRIBUTE)},"")}}catch(e){}})();`;

/** The server said setup is saved: the next load draws its page at once. */
export function rememberSetupSaved(): void {
  document.documentElement.setAttribute(PAGES_OPEN_ATTRIBUTE, '');
  try {
    window.localStorage.setItem(SETUP_SAVED_KEY, '1');
  } catch {
    // Storage is off: the next load waits for the server's answer.
  }
}

/** The server said no setup is saved, and the person goes to setup. */
export function forgetSetupSaved(): void {
  document.documentElement.removeAttribute(PAGES_OPEN_ATTRIBUTE);
  try {
    window.localStorage.removeItem(SETUP_SAVED_KEY);
  } catch {
    // Storage is off, so nothing was remembered.
  }
}
