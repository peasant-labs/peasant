import {
  buildMaskStyleCss,
  FEEDBACK_EXCLUDE_SELECTORS,
  holdsMaskedText,
  isInsideMaskedElement,
  replaceMaskedContent,
} from './masking';
import {
  CaptureKind,
  ClipboardOutcome,
  type CaptureArtifact,
  type CaptureBatchResult,
  type CaptureRequest,
  type FeedbackTheme,
  type MaskMode,
} from './types';

const MASK_STYLE_ATTR = 'data-feedback-widget';
const MASK_STYLE_VALUE = 'mask-style';
const PNG_MIME = 'image/png';
const DEFAULT_PNG_FILENAME = 'peasant-feedback.png';
const OBJECT_URL_REVOKE_DELAY_MS = 1000;

const MIN_ELEMENT_CAPTURE_DPR = 2;
const DEFAULT_DARK_BACKGROUND = '#0b0b0a';
const DEFAULT_LIGHT_BACKGROUND = '#fbfaf7';

const DEFAULT_BACKGROUND_BY_THEME: Readonly<Record<FeedbackTheme, string>> = Object.freeze({
  light: DEFAULT_LIGHT_BACKGROUND,
  dark: DEFAULT_DARK_BACKGROUND,
});
const DEFAULT_BACKGROUND_LOOKUP: ReadonlyMap<string, string> = new Map(Object.entries(DEFAULT_BACKGROUND_BY_THEME));

const CssColorKeyword = Object.freeze({
  Transparent: 'transparent',
  None: 'none',
} as const);

/** Runs on the copy of the page that the image is drawn from, before it is drawn. */
export interface SnapdomPlugin {
  readonly name: string;
  /** `nodeMap` leads from a part of the copy to the part of the page it stands for. */
  afterClone(context: { readonly clone?: Element | null; readonly nodeMap?: unknown }): void;
}

export interface SnapdomCaptureOptions {
  plugins?: SnapdomPlugin[];
  backgroundColor?: string | null;
  exclude?: string | ((el: Element) => boolean) | Array<string | ((el: Element) => boolean)>;
  excludeMode?: 'hide' | 'remove';
  clip?: 'viewport' | { x: number; y: number; width: number; height: number } | null;
  scale?: number;
  dpr?: number;
  format?: 'png';
}

export interface SnapdomCaptureResult {
  readonly meta?: Readonly<{
    readonly w0: number;
    readonly h0: number;
    readonly targetW: number;
    readonly targetH: number;
  }>;
  toBlob(options?: { format?: 'png'; type?: 'png'; scale?: number; dpr?: number }): Promise<Blob>;
}

export type SnapdomFn = (element: Element, options?: SnapdomCaptureOptions) => Promise<SnapdomCaptureResult>;

export interface CaptureDeps {
  loadSnapdom?: () => Promise<SnapdomFn>;
  waitForPaint?: () => Promise<void>;
  doc?: Document;
  win?: Window;
}

async function defaultLoadSnapdom(): Promise<SnapdomFn> {
  const mod = await import('@zumer/snapdom');
  return mod.snapdom;
}

/** The longest wait for the page to stop moving. A page that never stops is taken as it is. */
const SETTLE_LIMIT_MS = 600;

/** Resolves once what is moving has arrived: on a phone, the sidebar that opened the panel slides away. */
async function settle(win: Window): Promise<void> {
  const moving = win.document?.getAnimations?.().filter((animation) =>
    animation.effect?.getComputedTiming().endTime !== Infinity) ?? [];
  if (moving.length === 0) return;
  await Promise.race([
    Promise.allSettled(moving.map((animation) => animation.finished)),
    new Promise((resolve) => setTimeout(resolve, SETTLE_LIMIT_MS)),
  ]);
}

async function defaultWaitForPaint(win: Window): Promise<void> {
  await nextPaint(win);
  await settle(win);
}

function nextPaint(win: Window): Promise<void> {
  return new Promise((resolve) => {
    if (typeof win.requestAnimationFrame === 'function') {
      // Two frames: the first lets React's commit (dialog and scrim removal) reach
      // layout, the second runs after that frame has painted.
      win.requestAnimationFrame(() => win.requestAnimationFrame(() => resolve()));
    } else {
      resolve();
    }
  });
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof Error && err.message) return err.message;
  if (typeof err === 'string' && err) return err;
  return fallback;
}

function resolveDimension(primary: number | undefined, fallback: number): number {
  if (typeof primary === 'number' && Number.isFinite(primary) && primary > 0) {
    return Math.round(primary);
  }
  if (Number.isFinite(fallback) && fallback > 0) {
    return Math.round(fallback);
  }
  return 0;
}

function isTransparentColor(raw: string): boolean {
  const value = raw.trim().toLowerCase();
  if (!value || value === CssColorKeyword.Transparent || value === CssColorKeyword.None) {
    return true;
  }
  const slashAlpha = value.match(/\/\s*([0-9.]+%?)\s*\)$/);
  if (slashAlpha) {
    return Number.parseFloat(slashAlpha[1]) <= 0;
  }
  const rgbaMatch = value.match(/^(?:rgba|hsla)\([^,]+,[^,]+,[^,]+,\s*([0-9.]+)\s*\)$/);
  if (rgbaMatch) {
    return Number.parseFloat(rgbaMatch[1]) <= 0;
  }
  if (/^#[0-9a-f]{4}$/.test(value)) {
    return value.endsWith('0');
  }
  if (/^#[0-9a-f]{8}$/.test(value)) {
    return value.endsWith('00');
  }
  return false;
}

/**
 * Resolves an opaque background color for captures so dark/light element shots
 * never get transparent corners: `body` background -> `html` background ->
 * `--canvas` CSS custom property -> theme fallback.
 */
export function resolveOpaqueBackgroundColor(doc: Document, win?: Window): string {
  const getStyle = win && typeof win.getComputedStyle === 'function'
    ? win.getComputedStyle.bind(win)
    : typeof getComputedStyle === 'function'
      ? getComputedStyle
      : null;

  if (getStyle) {
    if (doc.body) {
      const bodyBg = getStyle(doc.body).backgroundColor;
      if (bodyBg && !isTransparentColor(bodyBg)) {
        return bodyBg;
      }
    }
    if (doc.documentElement) {
      const htmlBg = getStyle(doc.documentElement).backgroundColor;
      if (htmlBg && !isTransparentColor(htmlBg)) {
        return htmlBg;
      }
      const canvasVar = getStyle(doc.documentElement).getPropertyValue('--canvas').trim();
      if (canvasVar && !isTransparentColor(canvasVar)) {
        return canvasVar;
      }
    }
    if (doc.body) {
      const bodyCanvasVar = getStyle(doc.body).getPropertyValue('--canvas').trim();
      if (bodyCanvasVar && !isTransparentColor(bodyCanvasVar)) {
        return bodyCanvasVar;
      }
    }
  }

  const domTheme = doc.documentElement?.dataset?.theme;
  return (domTheme !== undefined ? DEFAULT_BACKGROUND_LOOKUP.get(domTheme) : undefined) ?? DEFAULT_DARK_BACKGROUND;
}

const MASK_PLUGIN_NAME = 'peasant-replace-masked-content';
const MASK_NOT_APPLIED = 'peasant could not hide the transcript text, so it took no screenshot';

/**
 * Whether a part of the copy stands for something the page hides. It is asked of the
 * page, not of the copy: the engine moves some parts of the copy, such as a bar that
 * scrolls, away from the ancestor that says they are hidden. A part with no known source
 * counts as hidden.
 */
function hiddenInPage(copy: Element, sources: ReadonlyMap<Node, Node>, mode: MaskMode): boolean {
  for (let node: Element | null = copy; node !== null; node = node.parentElement) {
    const source = sources.get(node);
    if (source instanceof Element) return isInsideMaskedElement(source, mode);
  }
  return true;
}

/**
 * Takes one picture with the hidden text replaced in the copy it is drawn from. There
 * is no picture when that did not happen, or when the copy still holds a hidden text.
 */
async function snapMasked(
  snapdomFn: SnapdomFn,
  root: Element,
  mode: MaskMode,
  options: SnapdomCaptureOptions,
): Promise<{ result: SnapdomCaptureResult; blob: Blob }> {
  let hidden = false;
  const result = await snapdomFn(root, {
    ...options,
    plugins: [{
      name: MASK_PLUGIN_NAME,
      afterClone: ({ clone, nodeMap }) => {
        if (!clone || !(nodeMap instanceof Map)) return;
        replaceMaskedContent(clone, (copy) => hiddenInPage(copy, nodeMap, mode));
        hidden = !holdsMaskedText(clone, root, mode);
      },
    }],
  });
  if (!hidden) throw new Error(MASK_NOT_APPLIED);
  return { result, blob: await result.toBlob({ format: 'png' }) };
}

/**
 * Lazily loads `@zumer/snapdom` and captures the requested element and/or visible
 * viewport under a temporary privacy-masking `<style>` element that is always
 * removed in `finally`. Per-capture failures are collected into `errors` without throwing.
 */
export async function captureFeedbackArtifacts(
  request: CaptureRequest,
  deps: CaptureDeps = {},
): Promise<CaptureBatchResult> {
  if (request.elements.length === 0 && !request.capturePage) {
    return { captures: [], errors: [] };
  }

  const doc =
    deps.doc ?? request.elements[0]?.el.ownerDocument ?? (typeof document !== 'undefined' ? document : undefined);
  if (!doc) {
    return { captures: [], errors: ['Document is unavailable for capture'] };
  }
  const win = deps.win ?? doc.defaultView ?? (typeof window !== 'undefined' ? window : undefined);

  const styleEl = doc.createElement('style');
  styleEl.setAttribute(MASK_STYLE_ATTR, MASK_STYLE_VALUE);
  styleEl.textContent = buildMaskStyleCss(request.maskMode);
  const styleParent = doc.head ?? doc.documentElement;
  styleParent?.appendChild(styleEl);

  try {
    await (deps.waitForPaint ? deps.waitForPaint() : win ? defaultWaitForPaint(win) : Promise.resolve());

    let snapdomFn: SnapdomFn;
    try {
      snapdomFn = await (deps.loadSnapdom ?? defaultLoadSnapdom)();
    } catch (err) {
      return {
        captures: [],
        errors: [errorMessage(err, 'Failed to load capture engine')],
      };
    }

    const captures: CaptureArtifact[] = [];
    const errors: string[] = [];
    const exclude = [...FEEDBACK_EXCLUDE_SELECTORS];
    const backgroundColor = resolveOpaqueBackgroundColor(doc, win);
    // Picked elements are often a few dozen CSS pixels wide; render them at
    // least 2x so text stays legible when the image is pasted into an issue.
    const elementCaptureDpr = Math.max(MIN_ELEMENT_CAPTURE_DPR, win?.devicePixelRatio ?? 1);
    let nextId = request.nextCaptureId ?? 1;

    for (const target of request.elements) {
      try {
        const { result, blob } = await snapMasked(snapdomFn, target.el, request.maskMode, {
          backgroundColor,
          dpr: elementCaptureDpr,
          exclude,
          excludeMode: 'remove',
          format: 'png',
        });
        const rect = target.el.getBoundingClientRect();
        captures.push({
          id: nextId++,
          kind: CaptureKind.Element,
          elementId: target.id,
          blob,
          width: resolveDimension(result.meta?.targetW ?? result.meta?.w0, rect.width),
          height: resolveDimension(result.meta?.targetH ?? result.meta?.h0, rect.height),
          maskMode: request.maskMode,
        });
      } catch (err) {
        errors.push(`Element capture failed: ${errorMessage(err, 'unknown error')}`);
      }
    }

    if (request.capturePage) {
      const pageRoot = doc.documentElement ?? doc.body;
      if (!pageRoot) {
        errors.push('Page capture failed: document root element is unavailable');
      } else {
        try {
          const fallbackWidth = win?.innerWidth ?? pageRoot.clientWidth;
          const fallbackHeight = win?.innerHeight ?? pageRoot.clientHeight;
          const { result, blob } = await snapMasked(snapdomFn, pageRoot, request.maskMode, {
            backgroundColor,
            exclude,
            excludeMode: 'remove',
            clip: 'viewport',
            format: 'png',
          });
          captures.push({
            id: nextId++,
            kind: CaptureKind.Page,
            elementId: null,
            blob,
            width: resolveDimension(result.meta?.targetW ?? result.meta?.w0, fallbackWidth),
            height: resolveDimension(result.meta?.targetH ?? result.meta?.h0, fallbackHeight),
            maskMode: request.maskMode,
          });
        } catch (err) {
          errors.push(`Page capture failed: ${errorMessage(err, 'unknown error')}`);
        }
      }
    }

    return { captures, errors };
  } finally {
    styleEl.remove();
  }
}

/** Triggers a browser download for a PNG `Blob`. */
export function downloadPngBlob(
  blob: Blob,
  filename: string,
  doc: Document | undefined = typeof document !== 'undefined' ? document : undefined,
): void {
  if (!doc || typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') {
    throw new Error('Download is unavailable in this environment');
  }
  const url = URL.createObjectURL(blob);
  const anchor = doc.createElement('a');
  anchor.href = url;
  anchor.download = filename;
  anchor.rel = 'noopener';
  anchor.style.display = 'none';
  const parent = doc.body ?? doc.documentElement;
  parent?.appendChild(anchor);
  try {
    anchor.click();
  } finally {
    anchor.remove();
    setTimeout(() => {
      if (typeof URL.revokeObjectURL === 'function') {
        URL.revokeObjectURL(url);
      }
    }, OBJECT_URL_REVOKE_DELAY_MS);
  }
}

function tryDownloadFallback(blob: Blob, doc?: Document): ClipboardOutcome {
  try {
    downloadPngBlob(blob, DEFAULT_PNG_FILENAME, doc);
    return ClipboardOutcome.Downloaded;
  } catch {
    return ClipboardOutcome.Failed;
  }
}

export interface CopyPngNavigator {
  readonly clipboard?: {
    readonly write?: (items: ClipboardItem[]) => Promise<void>;
  };
}

export interface CopyPngOptions {
  readonly navigator?: CopyPngNavigator;
  readonly isSecureContext?: boolean;
  readonly doc?: Document;
}

/**
 * Copies a PNG `Blob` to the clipboard, calling `navigator.clipboard.write()`
 * synchronously before any `await` so Safari preserves user-gesture activation.
 * Automatically falls back to downloading the PNG when clipboard access is
 * missing, insecure, or rejected.
 */
export async function copyPngToClipboard(
  blob: Blob,
  options: CopyPngOptions = {},
): Promise<ClipboardOutcome> {
  const nav: CopyPngNavigator | undefined =
    options.navigator ?? (typeof navigator !== 'undefined' ? navigator : undefined);
  const isSecure = options.isSecureContext ?? (typeof window !== 'undefined' ? window.isSecureContext : false);
  const doc = options.doc ?? (typeof document !== 'undefined' ? document : undefined);

  if (!isSecure || !nav?.clipboard || typeof nav.clipboard.write !== 'function' || typeof ClipboardItem === 'undefined') {
    return tryDownloadFallback(blob, doc);
  }

  let writePromise: Promise<void>;
  try {
    const item = new ClipboardItem({ [PNG_MIME]: Promise.resolve(blob) });
    writePromise = nav.clipboard.write([item]);
  } catch {
    return tryDownloadFallback(blob, doc);
  }

  try {
    await writePromise;
    return ClipboardOutcome.Copied;
  } catch {
    return tryDownloadFallback(blob, doc);
  }
}
