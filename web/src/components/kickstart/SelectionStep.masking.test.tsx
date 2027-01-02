import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import { FEEDBACK_MASK_ATTRIBUTE, isInsideMaskedElement } from '@/lib/feedback/masking';
import { MaskCategory, MaskMode } from '@/lib/feedback/types';
import type { KickstartField, KickstartScan } from '@/lib/kickstart/model';
import type { KickstartSessionApi } from '@/lib/kickstart/useKickstartSession';
import { KickstartFieldKind, KickstartLineKind, KickstartScanState } from '@/lib/kickstart/values';
import { ExampleLines } from './PrivacyStep';
import PreviewSlot, { PREVIEW_REGION_LABEL, PreviewSlotContent } from './PreviewSlot';
import { SelectionStep } from './SelectionStep';

const SAMPLE_PREVIEW_TEXT = 'First user prompt from disk';
const SAMPLE_EXAMPLE_LIST_LABEL = 'preview lines';
const SAMPLE_EXAMPLE_SECRET = 'secret API key sk-123';

function makeApi(overrides: Partial<KickstartSessionApi> = {}): KickstartSessionApi {
  return {
    session: null,
    opening: false,
    started: false,
    openError: null,
    scan: null,
    ingest: null,
    tree: { nodes: [] },
    treeLoading: false,
    treeError: null,
    ending: null,
    overwritten: [],
    refusal: [],
    committing: false,
    commitError: null,
    importError: null,
    answerError: null,
    pending: 0,
    answer: vi.fn(async () => true),
    selectIds: vi.fn(async () => true),
    resolve: vi.fn(async () => true),
    answerConnect: vi.fn(async () => true),
    commit: vi.fn(async () => {}),
    rescan: vi.fn(async () => {}),
    reloadTree: vi.fn(async () => {}),
    followImport: () => undefined,
    importNow: vi.fn(async () => {}),
    reopen: vi.fn(async () => {}),
    dismissOverwritten: vi.fn(),
    ...overrides,
  };
}

const FINISHED_SCAN: KickstartScan = {
  state: KickstartScanState.Done, phase: null, notice: null, done: 0, total: 0, error: null, lockedNodes: 0, droppedSelections: 0, droppedLabels: [],
};

function makeTreeField(): KickstartField {
  return {
    key: 'selection',
    kind: KickstartFieldKind.Tree,
    label: 'sessions to import',
    description: null,
    value: [],
    options: [],
    example: [],
    refusal: null,
  };
}

describe('kickstart preview masking', () => {
  afterEach(() => {
    cleanup();
  });

  it('marks .ks-preview inside SelectionStep as transcript-masked by default', () => {
    const { container } = render(<SelectionStep field={makeTreeField()} api={makeApi({ scan: FINISHED_SCAN })} />);
    const preview = container.querySelector('.ks-preview');
    expect(preview).not.toBeNull();
    expect(preview).toHaveAttribute(FEEDBACK_MASK_ATTRIBUTE, MaskCategory.TranscriptContent.wire);

    const inner = preview!.querySelector('.ks-help');
    expect(inner).not.toBeNull();
    expect(isInsideMaskedElement(inner!, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(inner!, MaskMode.Unmasked)).toBe(false);
  });

  it('marks PreviewSlot (SessionPreview container) as transcript-masked by default', () => {
    render(
      <PreviewSlot content={PreviewSlotContent.Viewer}>
        <p>{SAMPLE_PREVIEW_TEXT}</p>
      </PreviewSlot>,
    );
    const region = screen.getByRole('region', { name: PREVIEW_REGION_LABEL });
    expect(region).toHaveAttribute(FEEDBACK_MASK_ATTRIBUTE, MaskCategory.TranscriptContent.wire);

    const text = screen.getByText(SAMPLE_PREVIEW_TEXT);
    expect(isInsideMaskedElement(text, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(text, MaskMode.Unmasked)).toBe(false);
  });

  it('marks ExampleLines as transcript-masked by default', () => {
    render(
      <ExampleLines
        label={SAMPLE_EXAMPLE_LIST_LABEL}
        lines={[
          { kind: KickstartLineKind.Label, text: 'raw prompt' },
          { kind: KickstartLineKind.Text, text: SAMPLE_EXAMPLE_SECRET },
        ]}
      />,
    );
    const list = screen.getByRole('list', { name: SAMPLE_EXAMPLE_LIST_LABEL });
    expect(list).toHaveAttribute(FEEDBACK_MASK_ATTRIBUTE, MaskCategory.TranscriptContent.wire);

    const item = screen.getByText(SAMPLE_EXAMPLE_SECRET);
    expect(isInsideMaskedElement(item, MaskMode.Masked)).toBe(true);
    expect(isInsideMaskedElement(item, MaskMode.Unmasked)).toBe(false);
  });
});
