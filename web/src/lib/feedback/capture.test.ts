import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { parseTheme } from '@/lib/theme';
import {
  parseStrictYAML,
  requireExactRequiredFields,
  requireRecord,
  requireUniqueNames,
} from '@/test/strictYaml';
import {
  captureFeedbackArtifacts,
  copyPngToClipboard,
  downloadPngBlob,
  type SnapdomCaptureOptions,
  type SnapdomFn,
} from './capture';
import { FEEDBACK_EXCLUDE_SELECTORS, FEEDBACK_MASK_ATTRIBUTE } from './masking';
import {
  ALL_CLIPBOARD_OUTCOMES,
  CaptureKind,
  ClipboardOutcome,
  MaskCategory,
  MaskMode,
  type FeedbackTheme,
} from './types';

const FIXTURE_PATH = 'src/lib/feedback/testdata/capture_cases.yaml';

const OUTCOME_BY_WIRE: Readonly<Record<string, ClipboardOutcome>> = Object.fromEntries(
  ALL_CLIPBOARD_OUTCOMES.map((member) => [member.wire, member]),
);

function loadInventory(root: Record<string, unknown>, key: string): Record<string, unknown>[] {
  const inventory = requireRecord(root[key], `capture_cases.${key}`);
  requireExactRequiredFields(inventory, ['requiredNames', 'cases'], `capture_cases.${key}`);
  const requiredNames = inventory.requiredNames;
  if (
    !Array.isArray(requiredNames) ||
    requiredNames.length === 0 ||
    requiredNames.some((name) => typeof name !== 'string' || name.length === 0) ||
    new Set(requiredNames).size !== requiredNames.length
  ) {
    throw new Error(`capture_cases.${key}.requiredNames must be unique non-empty strings`);
  }
  if (!Array.isArray(inventory.cases) || inventory.cases.length === 0) {
    throw new Error(`capture_cases.${key}.cases must be a non-empty array`);
  }
  const cases = inventory.cases.map((row, index) => requireRecord(row, `capture_cases.${key}.cases[${index}]`));
  requireUniqueNames(cases, `capture_cases.${key}.cases`);
  const names = cases.map((row) => row.name as string);
  const missing = (requiredNames as string[]).filter((name) => !names.includes(name));
  const undeclared = names.filter((name) => !(requiredNames as string[]).includes(name));
  if (missing.length > 0 || undeclared.length > 0) {
    throw new Error(
      `capture_cases.${key} cases must match requiredNames (missing: ${missing.join(', ') || 'none'}; undeclared: ${undeclared.join(', ') || 'none'})`,
    );
  }
  return cases;
}

interface BackgroundCase {
  name: string;
  bodyBg: string;
  htmlBg: string;
  canvasVar: string;
  theme: FeedbackTheme;
  expectedBackground: string;
}

interface HiddenTextCase {
  name: string;
  html: string;
  pick: string;
  engineHandsOver: string;
  pictures: number;
}

interface ClipboardCase {
  name: string;
  isSecureContext: boolean;
  hasClipboard: boolean;
  clipboardRejects: boolean;
  downloadThrows: boolean;
  expectWriteCalled: boolean;
  expectDownloadClicked: boolean;
  expectedOutcome: ClipboardOutcome;
}

function loadFixture(): { hiddenTextCases: HiddenTextCase[]; backgroundCases: BackgroundCase[]; clipboardCases: ClipboardCase[] } {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8'), 'capture_cases'),
    'capture_cases',
  );
  requireExactRequiredFields(root, ['hiddenTextCases', 'backgroundCases', 'clipboardCases'], 'capture_cases');

  const hiddenTextCases = loadInventory(root, 'hiddenTextCases').map((row, index) => {
    requireExactRequiredFields(row, ['name', 'html', 'pick', 'engineHandsOver', 'pictures'], `hiddenTextCases[${index}]`);
    if (typeof row.engineHandsOver !== 'string' || !(row.engineHandsOver in ENGINE_COPIES)) {
      throw new Error(`hiddenTextCases[${index}].engineHandsOver is invalid`);
    }
    return row as unknown as HiddenTextCase;
  });

  const backgroundCases = loadInventory(root, 'backgroundCases').map((row, index): BackgroundCase => {
    requireExactRequiredFields(
      row,
      ['name', 'bodyBg', 'htmlBg', 'canvasVar', 'theme', 'expectedBackground'],
      `backgroundCases[${index}]`,
    );
    const theme = typeof row.theme === 'string' ? parseTheme(row.theme) : null;
    if (
      typeof row.name !== 'string' ||
      typeof row.bodyBg !== 'string' ||
      typeof row.htmlBg !== 'string' ||
      typeof row.canvasVar !== 'string' ||
      !theme ||
      typeof row.expectedBackground !== 'string'
    ) {
      throw new Error(`backgroundCases[${index}] has invalid field types`);
    }
    return {
      name: row.name,
      bodyBg: row.bodyBg,
      htmlBg: row.htmlBg,
      canvasVar: row.canvasVar,
      theme,
      expectedBackground: row.expectedBackground,
    };
  });

  const clipboardCases = loadInventory(root, 'clipboardCases').map((row, index) => {
    requireExactRequiredFields(
      row,
      [
        'name',
        'isSecureContext',
        'hasClipboard',
        'clipboardRejects',
        'downloadThrows',
        'expectWriteCalled',
        'expectDownloadClicked',
        'expectedOutcome',
      ],
      `clipboardCases[${index}]`,
    );
    const outcome = typeof row.expectedOutcome === 'string' ? OUTCOME_BY_WIRE[row.expectedOutcome] : undefined;
    if (
      typeof row.isSecureContext !== 'boolean' ||
      typeof row.hasClipboard !== 'boolean' ||
      typeof row.clipboardRejects !== 'boolean' ||
      typeof row.downloadThrows !== 'boolean' ||
      typeof row.expectWriteCalled !== 'boolean' ||
      typeof row.expectDownloadClicked !== 'boolean' ||
      !outcome
    ) {
      throw new Error(`clipboardCases[${index}] has invalid field types`);
    }
    return {
      name: row.name as string,
      isSecureContext: row.isSecureContext,
      hasClipboard: row.hasClipboard,
      clipboardRejects: row.clipboardRejects,
      downloadThrows: row.downloadThrows,
      expectWriteCalled: row.expectWriteCalled,
      expectDownloadClicked: row.expectDownloadClicked,
      expectedOutcome: outcome,
    };
  });

  return { hiddenTextCases, backgroundCases, clipboardCases };
}

function makeBox(width: number, height: number): DOMRect {
  return {
    top: 0,
    left: 0,
    width,
    height,
    right: width,
    bottom: height,
    x: 0,
    y: 0,
    toJSON: () => ({ width, height }),
  } as DOMRect;
}

/** What the capture engine does before it draws: it copies the element and knows where each part came from. */
function copyOf(el: Element): { clone: Element; nodeMap: Map<Node, Node> } {
  const clone = el.cloneNode(true) as Element;
  const sources = [el, ...el.querySelectorAll('*')];
  return { clone, nodeMap: new Map([clone, ...clone.querySelectorAll('*')].map((part, index) => [part, sources[index]])) };
}

type EngineCopy = Parameters<NonNullable<SnapdomCaptureOptions['plugins']>[number]['afterClone']>[0];

function handOver(options: SnapdomCaptureOptions | undefined, copy: EngineCopy): void {
  for (const plugin of options?.plugins ?? []) plugin.afterClone(copy);
}

/** What a capture engine hands over before it draws, by what goes wrong with it. `null` is nothing at all. */
const ENGINE_COPIES: Readonly<Record<string, (el: Element) => EngineCopy | null>> = {
  'a whole copy': copyOf,
  'a copy with a part moved to the top': (el) => {
    const copy = copyOf(el);
    const moved = copy.clone.querySelector('.bar');
    if (moved) copy.clone.append(moved);
    return copy;
  },
  'a copy with no sources': (el) => ({ clone: copyOf(el).clone }),
  'a copy with the wrong sources': (el) => {
    const { clone, nodeMap } = copyOf(el);
    return { clone, nodeMap: new Map([...nodeMap.keys()].map((part) => [part, document.body])) };
  },
  'an empty copy': () => ({ clone: null, nodeMap: new Map() }),
  'nothing': () => null,
};

/** The copy a picture was drawn from. */
function copyFor(el: Element, options: SnapdomCaptureOptions | undefined): void {
  handOver(options, copyOf(el));
}

const FIXTURE = loadFixture();

describe('capture', () => {
  const originalCreateObjectURL = URL.createObjectURL;
  const originalRevokeObjectURL = URL.revokeObjectURL;

  afterEach(() => {
    document.head.innerHTML = '';
    document.body.innerHTML = '';
    document.body.style.backgroundColor = '';
    document.documentElement.style.backgroundColor = '';
    document.documentElement.style.removeProperty('--canvas');
    delete document.documentElement.dataset.theme;
    URL.createObjectURL = originalCreateObjectURL;
    URL.revokeObjectURL = originalRevokeObjectURL;
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('has no static import of @zumer/snapdom', () => {
    const source = readFileSync(resolve(process.cwd(), 'src/lib/feedback/capture.ts'), 'utf8');
    expect(source).not.toMatch(/^\s*import\s+[\s\S]*?from\s+['"]@zumer\/snapdom['"]/m);
    expect(source).toContain("import('@zumer/snapdom')");
  });

  it('lazy-snapdom-not-imported-until-capture', async () => {
    const loadSnapdom = vi.fn<() => Promise<SnapdomFn>>();
    const result = await captureFeedbackArtifacts(
      { elements: [], capturePage: false, maskMode: MaskMode.Masked },
      { loadSnapdom, waitForPaint: async () => {} },
    );

    expect(loadSnapdom).not.toHaveBeenCalled();
    expect(result).toEqual({ captures: [], errors: [] });
    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).toBeNull();
  });

  it('waits two animation frames before loading snapdom and inserts mask style before waiting', async () => {
    const target = document.createElement('div');
    target.getBoundingClientRect = () => makeBox(100, 40);
    document.body.appendChild(target);

    const rafQueue: FrameRequestCallback[] = [];
    vi.spyOn(window, 'requestAnimationFrame').mockImplementation((cb) => {
      rafQueue.push(cb);
      return rafQueue.length;
    });

    const blob = new Blob(['el-png'], { type: 'image/png' });
    let stylePresentAtSnapdom = false;
    const snapdomMock: SnapdomFn = vi.fn(async (el, options) => {
      copyFor(el, options);
      stylePresentAtSnapdom = document.querySelector('style[data-feedback-widget="mask-style"]') !== null;
      return {
        meta: { w0: 100, h0: 40, targetW: 100, targetH: 40 },
        toBlob: async () => blob,
      };
    });
    const loadSnapdom = vi.fn(async () => snapdomMock);

    const capturePromise = captureFeedbackArtifacts(
      { elements: [{ id: 1, el: target }], capturePage: false, maskMode: MaskMode.Masked },
      { loadSnapdom },
    );

    await Promise.resolve();
    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).not.toBeNull();
    expect(rafQueue).toHaveLength(1);
    expect(loadSnapdom).not.toHaveBeenCalled();

    // First frame: still waiting for the second paint frame before capturing.
    rafQueue.shift()!(16);
    await Promise.resolve();
    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).not.toBeNull();
    expect(rafQueue).toHaveLength(1);
    expect(loadSnapdom).not.toHaveBeenCalled();

    // Second frame: capture proceeds under the mask stylesheet, then removes it.
    rafQueue.shift()!(32);
    const result = await capturePromise;

    expect(loadSnapdom).toHaveBeenCalledTimes(1);
    expect(stylePresentAtSnapdom).toBe(true);
    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).toBeNull();
    expect(result.errors).toEqual([]);
    expect(result.captures).toHaveLength(1);
  });

  it('captures without hanging when window has no requestAnimationFrame', async () => {
    const target = document.createElement('div');
    target.getBoundingClientRect = () => makeBox(80, 30);
    document.body.appendChild(target);

    const snapdomMock: SnapdomFn = vi.fn(async (el, options) => {
      copyFor(el, options);
      return {
        meta: { w0: 80, h0: 30, targetW: 80, targetH: 30 },
        toBlob: async () => new Blob(['el-png'], { type: 'image/png' }),
      };
    });

    const result = await captureFeedbackArtifacts(
      { elements: [{ id: 1, el: target }], capturePage: false, maskMode: MaskMode.Masked },
      { loadSnapdom: async () => snapdomMock, win: {} as Window },
    );

    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).toBeNull();
    expect(result.errors).toEqual([]);
    expect(result.captures).toHaveLength(1);
  });

  it('captures elements and viewport-clipped page under mask style with monotonic ids then cleans up', async () => {
    const target1 = document.createElement('div');
    target1.className = 'card';
    target1.getBoundingClientRect = () => makeBox(320, 180);
    const target2 = document.createElement('button');
    target2.className = 'action';
    target2.getBoundingClientRect = () => makeBox(120, 40);
    document.body.append(target1, target2);

    const el1Blob = new Blob(['el1-png'], { type: 'image/png' });
    const el2Blob = new Blob(['el2-png'], { type: 'image/png' });
    const pageBlob = new Blob(['page-png'], { type: 'image/png' });
    const calls: Array<{ el: Element; options: SnapdomCaptureOptions | undefined; stylePresent: boolean; styleText: string }> = [];

    const snapdomMock: SnapdomFn = vi.fn(async (el, options) => {
      copyFor(el, options);
      const styleEl = document.querySelector('style[data-feedback-widget="mask-style"]');
      calls.push({
        el,
        options,
        stylePresent: styleEl !== null,
        styleText: styleEl?.textContent ?? '',
      });
      if (el === document.documentElement) {
        return {
          meta: { w0: 1280, h0: 720, targetW: 1280, targetH: 720 },
          toBlob: async () => pageBlob,
        };
      }
      if (el === target2) {
        return {
          meta: { w0: 120, h0: 40, targetW: 120, targetH: 40 },
          toBlob: async () => el2Blob,
        };
      }
      return {
        meta: { w0: 320, h0: 180, targetW: 320, targetH: 180 },
        toBlob: async () => el1Blob,
      };
    });

    const result = await captureFeedbackArtifacts(
      {
        elements: [
          { id: 1, el: target1 },
          { id: 2, el: target2 },
        ],
        capturePage: true,
        maskMode: MaskMode.Masked,
        nextCaptureId: 10,
      },
      { loadSnapdom: async () => snapdomMock, waitForPaint: async () => {} },
    );

    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).toBeNull();
    expect(result.errors).toEqual([]);
    expect(result.captures).toEqual([
      { id: 10, kind: CaptureKind.Element, elementId: 1, blob: el1Blob, width: 320, height: 180, maskMode: MaskMode.Masked },
      { id: 11, kind: CaptureKind.Element, elementId: 2, blob: el2Blob, width: 120, height: 40, maskMode: MaskMode.Masked },
      { id: 12, kind: CaptureKind.Page, elementId: null, blob: pageBlob, width: 1280, height: 720, maskMode: MaskMode.Masked },
    ]);

    expect(calls).toHaveLength(3);
    expect(calls[0].el).toBe(target1);
    expect(calls[0].stylePresent).toBe(true);
    expect(calls[0].styleText).toContain(`[${FEEDBACK_MASK_ATTRIBUTE}="${MaskCategory.TranscriptContent.wire}"]`);
    expect(calls[0].options?.exclude).toEqual([...FEEDBACK_EXCLUDE_SELECTORS]);
    expect(calls[0].options?.clip).toBeUndefined();

    expect(calls[1].el).toBe(target2);
    expect(calls[1].options?.clip).toBeUndefined();

    expect(calls[2].el).toBe(document.documentElement);
    expect(calls[2].stylePresent).toBe(true);
    expect(calls[2].options?.exclude).toEqual([...FEEDBACK_EXCLUDE_SELECTORS]);
    expect(calls[2].options?.clip).toBe('viewport');
  });

  it.each(FIXTURE.hiddenTextCases)('hidden or no picture: $name', async (c) => {
    document.body.innerHTML = c.html;
    const target = document.body.querySelector(c.pick)!;
    const drawn: string[] = [];
    const toBlob = vi.fn(async () => new Blob(['png'], { type: 'image/png' }));
    const snapdomMock: SnapdomFn = async (el, options) => {
      const copy = ENGINE_COPIES[c.engineHandsOver](el);
      if (copy !== null) handOver(options, copy);
      drawn.push(copy?.clone?.textContent ?? '');
      return { toBlob };
    };

    const result = await captureFeedbackArtifacts(
      { elements: [{ id: 1, el: target }], capturePage: true, maskMode: MaskMode.Masked },
      { loadSnapdom: async () => snapdomMock, waitForPaint: async () => {} },
    );

    expect(result.captures).toHaveLength(c.pictures);
    expect(result.errors).toHaveLength(2 - c.pictures);
    for (const error of result.errors) expect(error).toContain('could not hide the transcript text');
    expect(toBlob).toHaveBeenCalledTimes(c.pictures);
    if (c.pictures > 0) expect(drawn.join(' ')).not.toContain('secret');
    // The page itself keeps its text: only the copy changes.
    expect(document.body.innerHTML).toBe(c.html);
  });

  it.each(FIXTURE.backgroundCases)('background: $name', async (c) => {
    const target = document.createElement('div');
    target.getBoundingClientRect = () => makeBox(120, 48);
    document.body.appendChild(target);

    document.body.style.backgroundColor = c.bodyBg;
    document.documentElement.style.backgroundColor = c.htmlBg;
    if (c.canvasVar) {
      document.documentElement.style.setProperty('--canvas', c.canvasVar);
    } else {
      document.documentElement.style.removeProperty('--canvas');
    }
    document.documentElement.dataset.theme = c.theme;

    const seenBackgrounds: Array<string | null | undefined> = [];
    const seenDprs: Array<number | undefined> = [];
    const snapdomMock: SnapdomFn = vi.fn(async (_el, options) => {
      seenBackgrounds.push(options?.backgroundColor);
      seenDprs.push(options?.dpr);
      return {
        meta: { w0: 120, h0: 48, targetW: 120, targetH: 48 },
        toBlob: async () => new Blob(['png'], { type: 'image/png' }),
      };
    });

    await captureFeedbackArtifacts(
      { elements: [{ id: 1, el: target }], capturePage: false, maskMode: MaskMode.Masked },
      { loadSnapdom: async () => snapdomMock, waitForPaint: async () => {} },
    );

    expect(seenBackgrounds).toEqual([c.expectedBackground]);
    // Element captures render at least 2x so small targets stay legible.
    expect(seenDprs.every((dpr) => dpr !== undefined && dpr >= 2)).toBe(true);
    expect(seenBackgrounds[0]).not.toBe('transparent');
    expect(seenBackgrounds[0]).not.toBe('rgba(0, 0, 0, 0)');
  });

  it('mask-style-removed-even-on-capture-throw', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);

    const loadRejecting = vi.fn(async () => {
      expect(document.querySelector('style[data-feedback-widget="mask-style"]')).not.toBeNull();
      throw new Error('chunk load failed');
    });

    const loadFailure = await captureFeedbackArtifacts(
      { elements: [{ id: 1, el: target }], capturePage: false, maskMode: MaskMode.Masked },
      { loadSnapdom: loadRejecting, waitForPaint: async () => {} },
    );

    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).toBeNull();
    expect(loadFailure.captures).toEqual([]);
    expect(loadFailure.errors).toEqual(['chunk load failed']);
  });

  it('collects per-capture errors without throwing and preserves partial captures', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    const pageBlob = new Blob(['page-png'], { type: 'image/png' });

    const snapdomMock: SnapdomFn = vi.fn(async (el, options) => {
      if (el === target) {
        throw new Error('element tainted');
      }
      copyFor(el, options);
      return {
        meta: { w0: 1024, h0: 768, targetW: 1024, targetH: 768 },
        toBlob: async () => pageBlob,
      };
    });

    const result = await captureFeedbackArtifacts(
      { elements: [{ id: 1, el: target }], capturePage: true, maskMode: MaskMode.Unmasked },
      { loadSnapdom: async () => snapdomMock, waitForPaint: async () => {} },
    );

    expect(document.querySelector('style[data-feedback-widget="mask-style"]')).toBeNull();
    expect(result.captures).toEqual([
      { id: 1, kind: CaptureKind.Page, elementId: null, blob: pageBlob, width: 1024, height: 768, maskMode: MaskMode.Unmasked },
    ]);
    expect(result.errors).toEqual(['Element capture failed: element tainted']);
  });

  it('calls navigator.clipboard.write synchronously before any await', async () => {
    const blob = new Blob(['png-bytes'], { type: 'image/png' });
    const receivedItems: Array<Record<string, unknown>> = [];
    class FakeClipboardItem {
      readonly items: Record<string, unknown>;
      constructor(items: Record<string, unknown>) {
        this.items = items;
        receivedItems.push(items);
      }
    }
    vi.stubGlobal('ClipboardItem', FakeClipboardItem);

    let writeCalledSync = false;
    const write = vi.fn(async () => {
      writeCalledSync = true;
    });

    const outcomePromise = copyPngToClipboard(blob, {
      navigator: { clipboard: { write } },
      isSecureContext: true,
    });
    expect(writeCalledSync).toBe(true);
    expect(write).toHaveBeenCalledTimes(1);
    expect(receivedItems).toHaveLength(1);
    await expect(receivedItems[0]['image/png']).resolves.toBe(blob);
    await expect(outcomePromise).resolves.toBe(ClipboardOutcome.Copied);
  });

  it('defaults explicit undefined navigator option to the global navigator', async () => {
    const blob = new Blob(['png-bytes'], { type: 'image/png' });
    class FakeClipboardItem {
      constructor(public readonly items: Record<string, unknown>) {}
    }
    vi.stubGlobal('ClipboardItem', FakeClipboardItem);

    const write = vi.fn(async () => {});
    vi.stubGlobal('navigator', { clipboard: { write } });

    const outcome = await copyPngToClipboard(blob, {
      navigator: undefined,
      isSecureContext: true,
    });

    expect(write).toHaveBeenCalledTimes(1);
    expect(outcome).toBe(ClipboardOutcome.Copied);
  });

  it.each(FIXTURE.clipboardCases)('clipboard: $name', async (c) => {
    const blob = new Blob(['png-bytes'], { type: 'image/png' });
    class FakeClipboardItem {
      constructor(public readonly items: Record<string, unknown>) {}
    }
    vi.stubGlobal('ClipboardItem', FakeClipboardItem);

    if (c.downloadThrows) {
      URL.createObjectURL = vi.fn(() => {
        throw new Error('createObjectURL unavailable');
      });
    } else {
      URL.createObjectURL = vi.fn(() => 'blob:mock-url');
      URL.revokeObjectURL = vi.fn();
    }
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const write = vi.fn(async () => {
      if (c.clipboardRejects) {
        throw new DOMException('NotAllowedError');
      }
    });

    const outcome = await copyPngToClipboard(blob, {
      navigator: c.hasClipboard ? { clipboard: { write } } : {},
      isSecureContext: c.isSecureContext,
    });

    expect(write).toHaveBeenCalledTimes(c.expectWriteCalled ? 1 : 0);
    expect(clickSpy).toHaveBeenCalledTimes(c.expectDownloadClicked ? 1 : 0);
    expect(outcome).toBe(c.expectedOutcome);
  });

  it('downloadPngBlob creates, clicks, and removes an anchor and revokes the object URL', () => {
    vi.useFakeTimers();
    try {
      const blob = new Blob(['png-bytes'], { type: 'image/png' });
      URL.createObjectURL = vi.fn(() => 'blob:shot-1');
      URL.revokeObjectURL = vi.fn();
      let downloadedAttr = '';
      let hrefAttr = '';
      const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
        downloadedAttr = this.download;
        hrefAttr = this.href;
      });

      downloadPngBlob(blob, 'feedback-shot.png', document);

      expect(clickSpy).toHaveBeenCalledTimes(1);
      expect(downloadedAttr).toBe('feedback-shot.png');
      expect(hrefAttr).toBe('blob:shot-1');
      expect(document.body.querySelector('a')).toBeNull();

      vi.advanceTimersByTime(1000);
      expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:shot-1');
    } finally {
      vi.useRealTimers();
    }
  });
});
