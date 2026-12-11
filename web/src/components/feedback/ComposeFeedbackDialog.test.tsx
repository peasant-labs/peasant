import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import {
  parseStrictYAML,
  requireExactFields,
  requireExactRequiredFields,
  requireRecord,
  requireUniqueNames,
} from '@/test/strictYaml';
import { canSubmitFeedback } from '@/lib/feedback/stateMachine';
import {
  ALL_CLIPBOARD_OUTCOMES,
  ALL_FEEDBACK_KINDS,
  CaptureKind,
  ClipboardOutcome,
  FeedbackKind,
  FeedbackStep,
  MaskMode,
  type CaptureArtifact,
  type PickedElementInfo,
} from '@/lib/feedback/types';
import {
  ComposeFeedbackDialog,
  ComposeFeedbackLabels,
  captureImageAlt,
  captureIndexLabel,
  clipboardMarkerTextFor,
  copyCaptureAriaLabel,
  downloadCaptureAriaLabel,
  removeCaptureAriaLabel,
  type ComposeFeedbackDialogProps,
  type ComposeFeedbackViewProps,
  type SubmittedFeedbackViewProps,
} from './ComposeFeedbackDialog';

const FIXTURE_PATH = 'src/components/feedback/testdata/compose_dialog_cases.yaml';
const ABSENT_DESCRIPTION_FIELD = 'description';
const ABSENT_URL_PREVIEW_LABEL = /preview github issue url/i;
const ABSENT_BACK_BUTTON_LABEL = /^back$/i;

interface SubmitCase {
  name: string;
  step: typeof FeedbackStep.Compose | typeof FeedbackStep.Capturing;
  expectedEnabled: boolean;
}

interface KindCase {
  name: string;
  initialKind: FeedbackKind;
  targetKind: FeedbackKind;
  expectedTitle: string;
}

interface SubmittedOutcomeCase {
  name: string;
  outcome: ClipboardOutcome;
  expectedLabel: string;
  submittedUrl: string;
  hasCapture: boolean;
}

interface PickLimitCase {
  name: string;
  pickedCount: number;
  expectedLabel: string;
  expectedDisabled: boolean;
  expectedReason?: string;
}

interface TemplatePreviewCase {
  name: string;
  instruction: string;
  bodyPreview: string;
  expectedFragments: readonly string[];
}

interface SubmittedPreviewCase {
  name: string;
  captureCount: number;
  initialCopiedIndex: number;
  expectedMarker: string;
  copyTargetIndex: number;
  expectedNextMarker: string;
}

function assertRequiredInventory(
  section: Record<string, unknown>,
  label: string,
): Record<string, unknown>[] {
  requireExactRequiredFields(section, ['requiredNames', 'cases'], label);
  const requiredNames = section.requiredNames;
  if (
    !Array.isArray(requiredNames) ||
    requiredNames.length === 0 ||
    requiredNames.some((n) => typeof n !== 'string' || n.length === 0) ||
    new Set(requiredNames).size !== requiredNames.length
  ) {
    throw new Error(`${label}.requiredNames must be unique non-empty strings`);
  }
  if (!Array.isArray(section.cases) || section.cases.length === 0) {
    throw new Error(`${label}.cases must be a non-empty array`);
  }
  const rows = section.cases.map((row, idx) => requireRecord(row, `${label}.cases[${idx}]`));
  requireUniqueNames(rows, `${label}.cases`);
  const names = rows.map((r) => r.name as string);
  const missing = (requiredNames as string[]).filter((n) => !names.includes(n));
  const undeclared = names.filter((n) => !(requiredNames as string[]).includes(n));
  if (missing.length > 0 || undeclared.length > 0) {
    throw new Error(
      `${label} cases mismatch requiredNames (missing: ${missing.join(', ') || 'none'}; undeclared: ${undeclared.join(', ') || 'none'})`,
    );
  }
  return rows;
}

function loadFixture() {
  const root = requireRecord(
    parseStrictYAML(readFileSync(resolve(process.cwd(), FIXTURE_PATH), 'utf8'), 'compose dialog fixture'),
    'compose dialog fixture',
  );
  requireExactRequiredFields(
    root,
    ['submitCases', 'kindCases', 'submittedOutcomeCases', 'pickLimitCases', 'templatePreviewCases', 'submittedPreviewCases'],
    'compose dialog fixture',
  );

  const submitRows = assertRequiredInventory(requireRecord(root.submitCases, 'submitCases'), 'submitCases');
  const submitCases: SubmitCase[] = submitRows.map((row, idx) => {
    requireExactRequiredFields(row, ['name', 'step', 'expectedEnabled'], `submitCases[${idx}]`);
    if (
      (row.step !== FeedbackStep.Compose && row.step !== FeedbackStep.Capturing) ||
      typeof row.expectedEnabled !== 'boolean'
    ) {
      throw new Error(`submitCases[${idx}] has invalid field types`);
    }
    return {
      name: row.name as string,
      step: row.step,
      expectedEnabled: row.expectedEnabled,
    };
  });

  const kindRows = assertRequiredInventory(requireRecord(root.kindCases, 'kindCases'), 'kindCases');
  const kindCases: KindCase[] = kindRows.map((row, idx) => {
    requireExactRequiredFields(row, ['name', 'initialKind', 'targetKind', 'expectedTitle'], `kindCases[${idx}]`);
    const initialKind = ALL_FEEDBACK_KINDS.find((k) => k.wire === row.initialKind);
    const targetKind = ALL_FEEDBACK_KINDS.find((k) => k.wire === row.targetKind);
    if (!initialKind || !targetKind || typeof row.expectedTitle !== 'string') {
      throw new Error(`kindCases[${idx}] has invalid field types`);
    }
    return {
      name: row.name as string,
      initialKind,
      targetKind,
      expectedTitle: row.expectedTitle,
    };
  });

  const outcomeRows = assertRequiredInventory(
    requireRecord(root.submittedOutcomeCases, 'submittedOutcomeCases'),
    'submittedOutcomeCases',
  );
  const submittedOutcomeCases: SubmittedOutcomeCase[] = outcomeRows.map((row, idx) => {
    requireExactRequiredFields(
      row,
      ['name', 'outcome', 'expectedLabel', 'submittedUrl', 'hasCapture'],
      `submittedOutcomeCases[${idx}]`,
    );
    const outcome = ALL_CLIPBOARD_OUTCOMES.find((o) => o.wire === row.outcome);
    if (
      !outcome ||
      typeof row.expectedLabel !== 'string' ||
      typeof row.submittedUrl !== 'string' ||
      typeof row.hasCapture !== 'boolean'
    ) {
      throw new Error(`submittedOutcomeCases[${idx}] has invalid field types`);
    }
    return {
      name: row.name as string,
      outcome,
      expectedLabel: row.expectedLabel,
      submittedUrl: row.submittedUrl,
      hasCapture: row.hasCapture,
    };
  });

  const pickLimitRows = assertRequiredInventory(
    requireRecord(root.pickLimitCases, 'pickLimitCases'),
    'pickLimitCases',
  );
  const pickLimitCases: PickLimitCase[] = pickLimitRows.map((row, idx) => {
    requireExactFields(
      row,
      ['name', 'pickedCount', 'expectedLabel', 'expectedDisabled', 'expectedReason'],
      `pickLimitCases[${idx}]`,
    );
    if (
      typeof row.pickedCount !== 'number' ||
      typeof row.expectedLabel !== 'string' ||
      typeof row.expectedDisabled !== 'boolean'
    ) {
      throw new Error(`pickLimitCases[${idx}] has invalid field types`);
    }
    return {
      name: row.name as string,
      pickedCount: row.pickedCount,
      expectedLabel: row.expectedLabel,
      expectedDisabled: row.expectedDisabled,
      expectedReason: typeof row.expectedReason === 'string' ? row.expectedReason : undefined,
    };
  });

  const templatePreviewRows = assertRequiredInventory(
    requireRecord(root.templatePreviewCases, 'templatePreviewCases'),
    'templatePreviewCases',
  );
  const templatePreviewCases: TemplatePreviewCase[] = templatePreviewRows.map((row, idx) => {
    requireExactRequiredFields(
      row,
      ['name', 'instruction', 'bodyPreview', 'expectedFragments'],
      `templatePreviewCases[${idx}]`,
    );
    if (
      typeof row.instruction !== 'string' ||
      typeof row.bodyPreview !== 'string' ||
      !Array.isArray(row.expectedFragments) ||
      row.expectedFragments.some((item) => typeof item !== 'string')
    ) {
      throw new Error(`templatePreviewCases[${idx}] has invalid field types`);
    }
    return {
      name: row.name as string,
      instruction: row.instruction,
      bodyPreview: row.bodyPreview,
      expectedFragments: row.expectedFragments as string[],
    };
  });

  const submittedPreviewRows = assertRequiredInventory(
    requireRecord(root.submittedPreviewCases, 'submittedPreviewCases'),
    'submittedPreviewCases',
  );
  const submittedPreviewCases: SubmittedPreviewCase[] = submittedPreviewRows.map((row, idx) => {
    requireExactRequiredFields(
      row,
      ['name', 'captureCount', 'initialCopiedIndex', 'expectedMarker', 'copyTargetIndex', 'expectedNextMarker'],
      `submittedPreviewCases[${idx}]`,
    );
    if (
      typeof row.captureCount !== 'number' ||
      typeof row.initialCopiedIndex !== 'number' ||
      typeof row.expectedMarker !== 'string' ||
      typeof row.copyTargetIndex !== 'number' ||
      typeof row.expectedNextMarker !== 'string'
    ) {
      throw new Error(`submittedPreviewCases[${idx}] has invalid field types`);
    }
    return {
      name: row.name as string,
      captureCount: row.captureCount,
      initialCopiedIndex: row.initialCopiedIndex,
      expectedMarker: row.expectedMarker,
      copyTargetIndex: row.copyTargetIndex,
      expectedNextMarker: row.expectedNextMarker,
    };
  });

  return { submitCases, kindCases, submittedOutcomeCases, pickLimitCases, templatePreviewCases, submittedPreviewCases };
}

const FIXTURE = loadFixture();

function makeElement(id: number): PickedElementInfo {
  return {
    id,
    selector: `button.primary-action-${id}`,
    label: `button.primary-action-${id}`,
    section: 'Toolbar',
    textSnippet: `publish transcript ${id}`,
    box: { top: 10 * id, left: 20, width: 140, height: 36 },
  };
}

function makeCapture(
  id = 1,
  kind: CaptureKind = CaptureKind.Element,
  elementId: number | null = kind === CaptureKind.Element ? 1 : null,
  maskMode: MaskMode = MaskMode.Masked,
): CaptureArtifact {
  return {
    id,
    kind,
    elementId,
    blob: new Blob(['png-bytes'], { type: 'image/png' }),
    width: 320,
    height: 180,
    maskMode,
  };
}

function makeComposeView(overrides: Partial<ComposeFeedbackViewProps> = {}): ComposeFeedbackViewProps {
  return {
    kind: FeedbackKind.Problem,
    title: '',
    pickedElementCount: 0,
    maskMode: MaskMode.Masked,
    captureError: null,
    canSubmit: canSubmitFeedback({ step: FeedbackStep.Compose }),
    issueBodyPreview:
      '# Bug Report\n\n## Problem Statement\n\n<!-- paste image -->\n\n<!-- what happened -->\n\n## User Requirements and Expectations\n\n<!-- what was the expected behaviour, bullet points. -->\n\n<!-- optional: what would ensure user satisfaction -->\n\n## System Information\n\n```text\npeasant version: 0.9.4\n```',
    truncated: false,
    onChangeKind: vi.fn(),
    onTitleChange: vi.fn(),
    onRemoveCapture: vi.fn(),
    onRequestUnmask: vi.fn(),
    onRemask: vi.fn(),
    onCaptureScreen: vi.fn(),
    onReopenPicker: vi.fn(),
    onSubmit: vi.fn(),
    ...overrides,
  };
}

function makeComposeProps(
  overrides: {
    open?: boolean;
    captures?: readonly CaptureArtifact[];
    onClose?: () => void;
    compose?: Partial<ComposeFeedbackViewProps>;
  } = {},
): Extract<ComposeFeedbackDialogProps, { step: typeof FeedbackStep.Compose }> {
  return {
    open: overrides.open ?? true,
    step: FeedbackStep.Compose,
    captures: overrides.captures ?? [],
    onClose: overrides.onClose ?? vi.fn(),
    compose: makeComposeView(overrides.compose),
  };
}

function makeSubmittedProps(
  overrides: {
    open?: boolean;
    captures?: readonly CaptureArtifact[];
    onClose?: () => void;
    submitted?: Partial<SubmittedFeedbackViewProps>;
  } = {},
): Extract<ComposeFeedbackDialogProps, { step: typeof FeedbackStep.Submitted }> {
  return {
    open: overrides.open ?? true,
    step: FeedbackStep.Submitted,
    captures: overrides.captures ?? [],
    onClose: overrides.onClose ?? vi.fn(),
    submitted: {
      pickedElementCount: 0,
      maskMode: MaskMode.Masked,
      captureError: null,
      onCaptureScreen: vi.fn(),
      onReopenPicker: vi.fn(),
      onRequestUnmask: vi.fn(),
      onRemask: vi.fn(),
      onRemoveCapture: vi.fn(),
      submittedUrl: null,
      clipboardOutcome: ClipboardOutcome.NotNeeded,
      copiedCaptureId: null,
      onCopyCapture: vi.fn(),
      onDownloadCapture: vi.fn(),
      ...overrides.submitted,
    },
  };
}

describe('ComposeFeedbackDialog', () => {
  let nextUrlId = 0;
  let createObjectURLSpy: Mock<typeof URL.createObjectURL>;
  let revokeObjectURLSpy: Mock<typeof URL.revokeObjectURL>;
  const origCreate = URL.createObjectURL;
  const origRevoke = URL.revokeObjectURL;

  beforeEach(() => {
    nextUrlId = 0;
    createObjectURLSpy = vi.fn<typeof URL.createObjectURL>(() => `blob:test-capture-${++nextUrlId}`);
    revokeObjectURLSpy = vi.fn<typeof URL.revokeObjectURL>();
    URL.createObjectURL = createObjectURLSpy;
    URL.revokeObjectURL = revokeObjectURLSpy;
  });

  afterEach(() => {
    cleanup();
    URL.createObjectURL = origCreate;
    URL.revokeObjectURL = origRevoke;
  });

  describe('submit gating', () => {
    it.each(FIXTURE.submitCases)('$name', (c) => {
      const props = makeComposeProps({
        compose: { canSubmit: canSubmitFeedback({ step: c.step }) },
      });
      render(<ComposeFeedbackDialog {...props} />);
      const button = screen.getByRole('button', { name: ComposeFeedbackLabels.OpenIssue });
      if (c.expectedEnabled) {
        expect(button).toBeEnabled();
        fireEvent.click(button);
        expect(props.compose.onSubmit).toHaveBeenCalledTimes(1);
      } else {
        expect(button).toBeDisabled();
        fireEvent.click(button);
        expect(props.compose.onSubmit).not.toHaveBeenCalled();
      }
    });
  });

  describe('kind switching', () => {
    it.each(FIXTURE.kindCases)('$name', (c) => {
      const props = makeComposeProps({
        compose: { kind: c.initialKind },
      });
      render(<ComposeFeedbackDialog {...props} />);
      expect(screen.getByRole('dialog', { name: c.expectedTitle })).toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: c.targetKind.label }));
      expect(props.compose.onChangeKind).toHaveBeenCalledWith(c.targetKind);
    });
  });

  describe('template preview', () => {
    it.each(FIXTURE.templatePreviewCases)('$name', (c) => {
      const props = makeComposeProps({
        compose: { issueBodyPreview: c.bodyPreview },
      });
      render(<ComposeFeedbackDialog {...props} />);
      expect(screen.getByText(c.instruction)).toBeInTheDocument();
      expect(screen.queryByLabelText(ABSENT_DESCRIPTION_FIELD, { exact: false })).toBeNull();
      const preview = screen.getByLabelText(ComposeFeedbackLabels.TemplatePreview);
      expect(preview.tagName).toBe('PRE');
      expect(preview).toHaveClass('fbw-template-preview');
      for (const fragment of c.expectedFragments) {
        expect(preview.textContent).toContain(fragment);
      }
    });

    it('renders .fbw-template-preview at body font size while keeping monospace font', () => {
      const css = readFileSync(resolve(process.cwd(), 'src/components/feedback/feedback-dialogs.css'), 'utf8');
      const block = css.match(/\.fbw-template-preview\s*\{[^}]*\}/)?.[0] ?? '';
      expect(block).toContain('font-family: var(--font-mono);');
      expect(block).toContain('font-size: var(--fs-body);');
      expect(block).not.toContain('font-size: var(--fs-label);');
    });
  });

  describe('submitted state', () => {
    it.each(FIXTURE.submittedOutcomeCases)('$name', (c) => {
      const captures = c.hasCapture ? [makeCapture(1, CaptureKind.Element, 1)] : [];
      const props = makeSubmittedProps({
        captures,
        submitted: {
          clipboardOutcome: c.outcome,
          submittedUrl: c.submittedUrl,
        },
      });
      render(<ComposeFeedbackDialog {...props} />);

      expect(screen.getByText(c.expectedLabel)).toBeInTheDocument();
      expect(screen.getByText(ComposeFeedbackLabels.PasteHint)).toBeInTheDocument();

      const fallbackLink = screen.getByRole('link', { name: ComposeFeedbackLabels.OpenIssue });
      expect(fallbackLink).toHaveAttribute('href', c.submittedUrl);

      if (c.hasCapture) {
        const copyBtn = screen.getByRole('button', { name: copyCaptureAriaLabel(1, CaptureKind.Element.label) });
        const downloadBtn = screen.getByRole('button', { name: downloadCaptureAriaLabel(1, CaptureKind.Element.label) });
        fireEvent.click(copyBtn);
        fireEvent.click(downloadBtn);
        expect(props.submitted.onCopyCapture).toHaveBeenCalledWith(1);
        expect(props.submitted.onDownloadCapture).toHaveBeenCalledWith(1);
      } else {
        expect(screen.queryByRole('button', { name: new RegExp(ComposeFeedbackLabels.CopyImage, 'i') })).toBeNull();
        expect(screen.queryByRole('button', { name: new RegExp(ComposeFeedbackLabels.Download, 'i') })).toBeNull();
      }

      fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.Done }));
      expect(props.onClose).toHaveBeenCalledTimes(1);
    });

    it.each(FIXTURE.submittedPreviewCases)('$name', (c) => {
      const captures = Array.from({ length: c.captureCount }, (_, idx) => {
        const isLast = idx === c.captureCount - 1;
        return makeCapture(idx + 1, isLast ? CaptureKind.Page : CaptureKind.Element, isLast ? null : idx + 1);
      });
      const initialCopiedId = captures[c.initialCopiedIndex - 1].id;
      const targetCaptureId = captures[c.copyTargetIndex - 1].id;
      const onCopyCapture = vi.fn();

      const baseProps = makeComposeProps({ captures });
      const { rerender } = render(<ComposeFeedbackDialog {...baseProps} />);
      expect(createObjectURLSpy).toHaveBeenCalledTimes(c.captureCount);
      expect(revokeObjectURLSpy).not.toHaveBeenCalled();

      rerender(
        <ComposeFeedbackDialog
          {...makeSubmittedProps({
            captures,
            onClose: baseProps.onClose,
            submitted: {
              clipboardOutcome: ClipboardOutcome.Copied,
              submittedUrl: 'https://github.com/peasant-labs/peasant/issues/new?template=in-app-problem.yml',
              copiedCaptureId: initialCopiedId,
              onCopyCapture,
            },
          })}
        />,
      );

      // Transitioning to Submitted keeps the exact same object URLs alive without revoking them.
      expect(revokeObjectURLSpy).not.toHaveBeenCalled();
      const expectedMarker = clipboardMarkerTextFor(c.initialCopiedIndex - 1, c.captureCount);
      expect(expectedMarker).toBe(c.expectedMarker);
      expect(screen.getByText(expectedMarker)).toBeInTheDocument();

      const imgs = screen.getAllByRole('img');
      expect(imgs).toHaveLength(c.captureCount);
      imgs.forEach((img, idx) => {
        expect(img).toHaveAttribute('src', `blob:test-capture-${idx + 1}`);
        expect(screen.getByText(`image ${idx + 1}`)).toBeInTheDocument();
        expect(screen.getByRole('button', { name: new RegExp(`^copy image ${idx + 1}\\b`, 'i') })).toBeInTheDocument();
        expect(screen.getByRole('button', { name: new RegExp(`^download image ${idx + 1}\\b`, 'i') })).toBeInTheDocument();
      });

      fireEvent.click(screen.getByRole('button', { name: new RegExp(`^copy image ${c.copyTargetIndex}\\b`, 'i') }));
      expect(onCopyCapture).toHaveBeenCalledWith(targetCaptureId);

      rerender(
        <ComposeFeedbackDialog
          {...makeSubmittedProps({
            captures,
            onClose: baseProps.onClose,
            submitted: {
              clipboardOutcome: ClipboardOutcome.Copied,
              submittedUrl: 'https://github.com/peasant-labs/peasant/issues/new?template=in-app-problem.yml',
              copiedCaptureId: targetCaptureId,
              onCopyCapture,
            },
          })}
        />,
      );

      const expectedNextMarker = clipboardMarkerTextFor(c.copyTargetIndex - 1, c.captureCount);
      expect(expectedNextMarker).toBe(c.expectedNextMarker);
      expect(screen.getByText(expectedNextMarker)).toBeInTheDocument();
      expect(revokeObjectURLSpy).not.toHaveBeenCalled();

      // Closing the pane revokes every object URL.
      rerender(
        <ComposeFeedbackDialog
          {...makeComposeProps({
            open: false,
            captures: [],
            onClose: baseProps.onClose,
          })}
        />,
      );
      expect(revokeObjectURLSpy).toHaveBeenCalledTimes(c.captureCount);
    });
  });

  describe('pick limit gating', () => {
    it.each(FIXTURE.pickLimitCases)('$name', (c) => {
      const pickedElements = Array.from({ length: c.pickedCount }, (_, i) => makeElement(i + 1));
      const props = makeComposeProps({
        compose: { pickedElementCount: pickedElements.length },
      });
      render(<ComposeFeedbackDialog {...props} />);

      const button = screen.getByRole('button', { name: c.expectedLabel });
      if (c.expectedDisabled) {
        expect(button).toBeDisabled();
        expect(screen.getByText(c.expectedReason!)).toBeInTheDocument();
      } else {
        expect(button).toBeEnabled();
        fireEvent.click(button);
        expect(props.compose.onReopenPicker).toHaveBeenCalledTimes(1);
      }
    });
  });

  it('unmask-requires-warning-confirmation', () => {
    const props = makeComposeProps({
      captures: [makeCapture(1, CaptureKind.Element, 1, MaskMode.Masked)],
      compose: { maskMode: MaskMode.Masked },
    });
    const { rerender } = render(<ComposeFeedbackDialog {...props} />);

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.UnmaskTranscript }));
    expect(props.compose.onRequestUnmask).not.toHaveBeenCalled();
    expect(screen.getByText(ComposeFeedbackLabels.UnmaskWarning)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.KeepMasked }));
    expect(props.compose.onRequestUnmask).not.toHaveBeenCalled();
    expect(screen.queryByText(ComposeFeedbackLabels.UnmaskWarning)).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.UnmaskTranscript }));
    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.ConfirmUnmask }));
    expect(props.compose.onRequestUnmask).toHaveBeenCalledTimes(1);

    rerender(
      <ComposeFeedbackDialog
        {...makeComposeProps({
          ...props,
          captures: [makeCapture(2, CaptureKind.Element, 1, MaskMode.Unmasked)],
          compose: { ...props.compose, maskMode: MaskMode.Unmasked },
        })}
      />,
    );
    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.MaskTranscript }));
    expect(props.compose.onRemask).toHaveBeenCalledTimes(1);
  });

  it('creates preview object URLs, numbers captures, and revokes URLs on capture change and unmount', () => {
    const firstCapture = makeCapture(10, CaptureKind.Element, 1);
    const secondCapture = makeCapture(11, CaptureKind.Page, null);
    const props = makeComposeProps({
      captures: [firstCapture],
    });

    const { rerender, unmount } = render(<ComposeFeedbackDialog {...props} />);
    expect(createObjectURLSpy).toHaveBeenCalledTimes(1);
    expect(createObjectURLSpy).toHaveBeenCalledWith(firstCapture.blob);
    const img = screen.getByRole('img', {
      name: captureImageAlt(1, CaptureKind.Element.label, MaskMode.Masked.label),
    });
    expect(img).toHaveAttribute('src', 'blob:test-capture-1');
    expect(screen.getByText(captureIndexLabel(1))).toBeInTheDocument();
    expect(revokeObjectURLSpy).not.toHaveBeenCalled();

    fireEvent.click(
      screen.getByRole('button', { name: removeCaptureAriaLabel(1, CaptureKind.Element.label) }),
    );
    expect(props.compose.onRemoveCapture).toHaveBeenCalledWith(10);

    rerender(
      <ComposeFeedbackDialog
        {...makeComposeProps({
          ...props,
          captures: [secondCapture],
        })}
      />,
    );
    expect(revokeObjectURLSpy).toHaveBeenCalledWith('blob:test-capture-1');
    expect(createObjectURLSpy).toHaveBeenCalledTimes(2);
    expect(
      screen.getByRole('img', { name: captureImageAlt(1, CaptureKind.Page.label, MaskMode.Masked.label) }),
    ).toHaveAttribute('src', 'blob:test-capture-2');

    unmount();
    expect(revokeObjectURLSpy).toHaveBeenCalledWith('blob:test-capture-2');
  });

  it('shows unmask bar and capture controls when captures exist without preview URLs, then renders preview once ready', () => {
    Object.defineProperty(URL, 'createObjectURL', { value: undefined, configurable: true, writable: true });
    const capture = makeCapture(10, CaptureKind.Element, 1);
    const props = makeComposeProps({
      captures: [capture],
    });

    const { rerender } = render(<ComposeFeedbackDialog {...props} />);

    expect(screen.queryByRole('img')).toBeNull();
    expect(screen.getByText(MaskMode.Masked.label)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: ComposeFeedbackLabels.UnmaskTranscript })).toBeInTheDocument();
    expect(screen.getByText(captureIndexLabel(1))).toBeInTheDocument();
    expect(screen.getByText(CaptureKind.Element.label)).toBeInTheDocument();
    expect(screen.getByText(`${capture.width}×${capture.height}`)).toBeInTheDocument();

    fireEvent.click(
      screen.getByRole('button', { name: removeCaptureAriaLabel(1, CaptureKind.Element.label) }),
    );
    expect(props.compose.onRemoveCapture).toHaveBeenCalledWith(10);

    URL.createObjectURL = createObjectURLSpy;
    const nextCapture = makeCapture(11, CaptureKind.Element, 1);
    rerender(
      <ComposeFeedbackDialog
        {...makeComposeProps({
          open: props.open,
          onClose: props.onClose,
          compose: props.compose,
          captures: [nextCapture],
        })}
      />,
    );

    const img = screen.getByRole('img', {
      name: captureImageAlt(1, CaptureKind.Element.label, MaskMode.Masked.label),
    });
    expect(img).toHaveAttribute('src', 'blob:test-capture-1');
  });

  it('renders notices, title updates, screen capture, picker reopen, and omits back and URL preview', () => {
    const el1 = makeElement(1);
    const el2 = makeElement(2);
    const captureError = 'SnapDOM timed out for page capture';
    const props = makeComposeProps({
      compose: {
        title: 'Initial title',
        pickedElementCount: [el1, el2].length,
        captureError,
        truncated: true,
      },
    });

    render(<ComposeFeedbackDialog {...props} />);

    expect(screen.getByText(captureError)).toBeInTheDocument();
    expect(screen.getByText(ComposeFeedbackLabels.TruncatedNotice)).toBeInTheDocument();
    expect(screen.queryByText(ABSENT_URL_PREVIEW_LABEL)).toBeNull();
    expect(screen.queryByRole('button', { name: ABSENT_BACK_BUTTON_LABEL })).toBeNull();

    fireEvent.change(screen.getByLabelText(ComposeFeedbackLabels.Title), { target: { value: 'Updated title' } });
    expect(props.compose.onTitleChange).toHaveBeenCalledWith('Updated title');

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.CaptureScreen }));
    expect(props.compose.onCaptureScreen).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.PickAnotherElement }));
    expect(props.compose.onReopenPicker).toHaveBeenCalledTimes(1);
  });

  it('supports adding screen captures or picking elements from the submitted pane', () => {
    const props = makeSubmittedProps({
      submitted: {
        submittedUrl: 'https://github.com/peasant-labs/peasant/issues/new?template=in-app-problem.yml',
      },
    });

    render(<ComposeFeedbackDialog {...props} />);

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.CaptureScreen }));
    expect(props.submitted.onCaptureScreen).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole('button', { name: ComposeFeedbackLabels.PickElement }));
    expect(props.submitted.onReopenPicker).toHaveBeenCalledTimes(1);
  });
});
