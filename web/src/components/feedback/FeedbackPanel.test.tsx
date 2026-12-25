import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import YAML from 'yaml';
import { FEEDBACK_COPY } from '@/lib/feedback/copy';
import { CaptureKind, ClipboardOutcome, MaskMode, type CaptureBatchResult, type CaptureRequest } from '@/lib/feedback/types';

const capture = vi.hoisted(() => ({
  captureFeedbackArtifacts: vi.fn(),
  copyPngToClipboard: vi.fn(),
  downloadPngBlob: vi.fn(),
}));
vi.mock('@/lib/feedback/capture', () => capture);
vi.mock('@/hooks/useTheme', () => ({ useTheme: () => ({ theme: 'dark' }) }));
vi.mock('@/contexts/WebSocketContext', () => ({ useConnectionState: () => ({ serverVersion: '0.14.2' }) }));

import { FeedbackProvider, useFeedbackControl } from './FeedbackProvider';

interface Opened {
  readonly template: string;
  readonly title: string;
  readonly detailsHas: string[];
  readonly environmentHas: string[];
  readonly environmentLacks: string[];
}
type Step = Record<string, unknown>;
interface Case {
  readonly name: string;
  /** Every screenshot fails with this. */
  readonly captureError?: string;
  /** Screenshots wait for `release`. */
  readonly holdCapture?: boolean;
  /** The browser refuses every download. */
  readonly blockDownloads?: boolean;
  /** The browser refuses to copy text. */
  readonly refuseCopy?: boolean;
  /** The panel covers the page. */
  readonly phone?: boolean;
  readonly search?: string;
  readonly steps: Step[];
}
const CASES_PATH = 'src/components/feedback/testdata/feedback_panel.yaml';
const fixture = YAML.parse(readFileSync(resolve(process.cwd(), CASES_PATH), 'utf8')) as { requiredNames: string[]; cases: Case[] };

/** Stands in for the sidebar's item, which LocalSidebar.test.tsx mounts. */
function Switch() {
  const control = useFeedbackControl();
  return control === null ? null : <button type="button" onClick={control.toggle}>{FEEDBACK_COPY.panel}</button>;
}

let releases: (() => void)[] = [];
let nextError: string | null = null;
const open = vi.fn(() => null);
const writeText = vi.fn(async (_text: string) => {});

beforeEach(() => {
  releases = [];
  nextError = null;
  vi.useFakeTimers({ toFake: ['Date'], now: new Date(2026, 11, 23, 14, 32, 5) });
  vi.stubGlobal('open', open);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  URL.createObjectURL = vi.fn(() => 'blob:shot');
  URL.revokeObjectURL = vi.fn();
  capture.copyPngToClipboard.mockResolvedValue(ClipboardOutcome.Copied);
});
afterEach(() => {
  cleanup();
  document.body.innerHTML = '';
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  window.history.replaceState({}, '', '/');
});

const panel = () => screen.queryByRole('complementary', { name: FEEDBACK_COPY.panel });
const named = (name: string) => within(panel()!).getByRole('button', { name });

/** Every screenshot asked for, as "<page or element id> <mask>". */
function captured(): string[] {
  const requests = capture.captureFeedbackArtifacts.mock.calls.map((call) => call[0] as CaptureRequest);
  return requests.map((request) =>
    `${request.capturePage ? 'page' : request.elements[0].el.id} ${request.maskMode.wire}`);
}

const PLAY: Record<string, (value: never) => void | Promise<unknown>> = {
  open: async () => {
    const control = await screen.findByRole('button', { name: FEEDBACK_COPY.panel });
    control.focus();
    fireEvent.click(control);
  },
  click: (name: string) => { fireEvent.click(named(name)); },
  type: ({ times = 1, ...fields }: Record<string, string> & { times?: number }) => {
    for (const [label, text] of Object.entries(fields)) {
      fireEvent.change(within(panel()!).getByRole('textbox', { name: label }), { target: { value: String(text).repeat(times) } });
    }
  },
  key: (key: string) => { fireEvent.keyDown(document.activeElement ?? document.body, { key }); },
  pick: (id: string) => { fireEvent.click(document.getElementById(id)!); },
  pickerCancel: () => { fireEvent.click(document.querySelector('.fbw-picker-cancel')!); },
  drop: (id: string) => { document.getElementById(id)!.remove(); },
  goTo: (path: string) => { window.history.replaceState({}, '', path); },
  failNext: (error: string) => { nextError = error; },
  inert: (inert: boolean) => { expect(document.querySelector('.asb-layout')!.hasAttribute('inert')).toBe(inert); },
  release: () => { releases.forEach((done) => done()); },
  text: (text: string) => waitFor(() => {
    const wanted = /^\/.*\/$/.test(text) ? text.slice(1, -1) : null;
    const found = within(panel()!).queryAllByText((_, node) => {
      const own = node?.textContent ?? '';
      return wanted === null ? own.trim() === text : own.includes(wanted);
    });
    expect(found.length, `text "${text}"`).toBeGreaterThan(0);
  }),
  noText: (texts: string[]) => {
    for (const text of texts) expect(panel()!.textContent).not.toContain(text);
  },
  value: (fields: Record<string, string>) => {
    for (const [label, text] of Object.entries(fields)) {
      expect(within(panel()!).getByRole('textbox', { name: label })).toHaveValue(text);
    }
  },
  focused: (name: string) => waitFor(() => {
    const active = document.activeElement!;
    const label = active.getAttribute('aria-label') ?? (active as HTMLInputElement).labels?.[0]?.textContent ?? active.textContent;
    expect(label).toBe(name);
  }),
  disabled: (name: string) => { expect(named(name)).toBeDisabled(); },
  button: (name: string) => { expect(named(name)).toBeEnabled(); },
  link: (name: string) => {
    expect(within(panel()!).getByRole('link', { name })).toHaveAttribute('href', (open.mock.calls as unknown[][])[0][0]);
  },
  panel: (shown: boolean) => {
    expect(panel() !== null).toBe(shown);
    expect(document.documentElement.hasAttribute('data-feedback-open')).toBe(shown);
  },
  docked: (docked: boolean) => waitFor(() => expect(document.documentElement.hasAttribute('data-feedback-docked')).toBe(docked)),
  captured: (wanted: string[]) => waitFor(() => expect(captured()).toEqual(wanted)),
  saved: (files: string[]) => { expect(capture.downloadPngBlob.mock.calls.map((call) => call[1])).toEqual(files); },
  copied: (length: number) => { expect(writeText.mock.calls[0][0]).toMatch(new RegExp(`^.{${length}}\n`)); },
  noSwitch: () => { expect(screen.queryByRole('button', { name: FEEDBACK_COPY.panel })).toBeNull(); },
  opened: (wanted: Opened) => {
    expect(open).toHaveBeenCalledExactlyOnceWith(expect.any(String), '_blank', 'noopener,noreferrer');
    const params = new URL((open.mock.calls as unknown[][])[0][0] as string).searchParams;
    expect(params.get('template')).toBe(wanted.template);
    expect(params.get('title')).toBe(wanted.title);
    for (const part of wanted.detailsHas) expect(params.get('details')).toContain(part);
    for (const part of wanted.environmentHas) expect(params.get('environment')).toContain(part);
    for (const part of wanted.environmentLacks) expect(params.get('environment')).not.toContain(part);
  },
};

/** One screenshot, as the browser would take it. */
function taken(request: CaptureRequest): CaptureBatchResult {
  return {
    errors: [],
    captures: [{
      id: 1,
      kind: request.capturePage ? CaptureKind.Page : CaptureKind.Element,
      elementId: request.elements[0]?.id ?? null,
      blob: new Blob(['png']),
      width: 10,
      height: 10,
      maskMode: request.maskMode,
    }],
  };
}

describe('the feedback panel', () => {
  it('retains the named cases', () => {
    expect(fixture.cases.map((row) => row.name)).toEqual(fixture.requiredNames);
  });

  it.each(fixture.cases)('$name', async (row) => {
    window.history.replaceState({}, '', `/projects/wren${row.search ?? '?q=secret'}`);
    capture.downloadPngBlob.mockImplementation(() => {
      if (row.blockDownloads) throw new Error('blocked');
    });
    writeText.mockImplementation(async () => {
      if (row.refuseCopy) throw new Error('refused');
    });
    vi.stubGlobal('matchMedia', () => ({ matches: row.phone === true, addEventListener: () => {}, removeEventListener: () => {} }));
    capture.captureFeedbackArtifacts.mockImplementation(async (request: CaptureRequest): Promise<CaptureBatchResult> => {
      if (row.holdCapture) await new Promise<void>((done) => releases.push(done));
      if (row.captureError !== undefined) return { captures: [], errors: [row.captureError] };
      if (nextError !== null) {
        const errors = [nextError];
        nextError = null;
        return { captures: [], errors };
      }
      return taken(request);
    });
    // Outside React's tree, so a case can take it away as another page would.
    const save = document.body.appendChild(document.createElement('button'));
    save.id = 'save-button';
    save.textContent = 'save';
    const secret = document.body.appendChild(document.createElement('p'));
    secret.id = 'secret-block';
    secret.setAttribute('data-feedback-mask', 'transcript-content');
    secret.textContent = 'a prompt';
    render(<FeedbackProvider><div className="asb-layout"><Switch /></div></FeedbackProvider>);
    await act(async () => {});
    for (const step of row.steps) {
      const [verb, value] = Object.entries(step)[0];
      const play = PLAY[verb];
      if (play === undefined) throw new Error(`unknown step ${verb}`);
      await act(async () => { await play(value as never); });
    }
  });

  // Reads the page after every change to it, outside act(), which would run the
  // effects before anyone could look: a browser shows the steps in between.
  it('never draws a screenshot with a released address or another picture', async () => {
    const live = new Map<string, Blob>();
    const pictures = new Map<Blob, MaskMode>();
    URL.createObjectURL = vi.fn((blob: Blob) => {
      const url = `blob:shot-${pictures.size}-${live.size}`;
      live.set(url, blob);
      return url;
    });
    URL.revokeObjectURL = vi.fn((url: string) => { live.delete(url); });
    let finish = () => {};
    capture.captureFeedbackArtifacts.mockImplementation(async (request: CaptureRequest) => {
      await new Promise<void>((done) => { finish = done; });
      const result = taken(request);
      pictures.set(result.captures[0].blob, request.maskMode);
      return result;
    });
    render(<FeedbackProvider><div className="asb-layout"><Switch /></div></FeedbackProvider>);

    const drawn: string[] = [];
    const look = () => {
      for (const image of panel()?.querySelectorAll('img') ?? []) {
        const blob = live.get(image.getAttribute('src')!);
        const picture = blob === undefined ? 'released' : pictures.get(blob) === MaskMode.Masked ? FEEDBACK_COPY.hidden : FEEDBACK_COPY.shown;
        const step = `${image.alt} | ${picture}`;
        if (drawn.at(-1) !== step) drawn.push(step);
      }
    };
    const watcher = new MutationObserver(look);
    watcher.observe(document.body, { subtree: true, childList: true, attributes: true });
    const arrives = async (label: string) => {
      const image = screen.findByRole('img', { name: `screenshot 1: the page, ${label}` });
      finish();
      await image;
    };

    fireEvent.click(await screen.findByRole('button', { name: FEEDBACK_COPY.panel }));
    await arrives(FEEDBACK_COPY.hidden);
    fireEvent.click(named('show transcripts: screenshot 1, the page'));
    fireEvent.click(named(FEEDBACK_COPY.confirmShow));
    await arrives(FEEDBACK_COPY.shown);
    fireEvent.click(named('hide: screenshot 1, the page'));
    await arrives(FEEDBACK_COPY.hidden);
    watcher.disconnect();

    expect(drawn).toEqual([FEEDBACK_COPY.hidden, FEEDBACK_COPY.shown, FEEDBACK_COPY.hidden]
      .map((label) => `screenshot 1: the page, ${label} | ${label}`));
  });
});
