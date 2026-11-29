'use client';

import { useEffect, useId, useState, type ReactElement, type RefObject } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Copy,
  Crosshair,
  Download,
  ExternalLink,
  Eye,
  EyeOff,
  Info,
  Trash2,
} from 'lucide-react';
import { Button, Chip, Dialog, Input, Segmented } from '@/lib/ft-ui';
import {
  ALL_FEEDBACK_KINDS,
  ClipboardOutcome,
  FeedbackKind,
  FeedbackStep,
  MAX_PICKED_ELEMENTS,
  MaskMode,
  type CaptureArtifact,
} from '@/lib/feedback/types';
import './feedback-dialogs.css';

export const ComposeFeedbackLabels = Object.freeze({
  SubmittedTitle: 'github issue opened',
  Done: 'done',
  Back: 'back',
  Cancel: 'cancel',
  OpenIssue: 'open github issue',
  KindSection: 'kind',
  FeedbackKindGroup: 'feedback kind',
  Title: 'title',
  TemplateIntro: 'You will write the description on GitHub. The issue opens with this template filled in:',
  TemplatePreview: 'issue template preview',
  UrlDetailsSummary: 'preview github issue url',
  ScreenshotsAndElement: 'screenshots and element',
  Screenshots: 'screenshots',
  PickElement: 'pick an element',
  PickAnotherElement: 'pick another element',
  UnmaskTranscript: 'unmask transcript',
  MaskTranscript: 'mask transcript',
  KeepMasked: 'keep masked',
  ConfirmUnmask: 'confirm unmask',
  UnmaskWarning:
    'This repository is public. Unmasking may reveal prompts, code, file paths, or secrets in your screenshot.',
  TruncatedNotice:
    'The prefilled GitHub issue URL reached the length limit and was truncated. Paste any missing details after GitHub opens.',
  PasteHint:
    'Paste your screenshot into the screenshot field on GitHub with Ctrl/Cmd+V, or drag and drop a downloaded PNG.',
  FallbackPrompt: 'If the tab did not open:',
  OnClipboard: 'on clipboard',
  CopyImage: 'copy image',
  Download: 'download',
  Remove: 'remove',
} as const);

export function captureIndexLabel(imageNumber: number): string {
  return `image ${imageNumber}`;
}

export function captureImageAlt(imageNumber: number, kindLabel: string, maskLabel: string): string {
  return `image ${imageNumber}: ${kindLabel} capture (${maskLabel})`;
}

export function copyCaptureAriaLabel(imageNumber: number, kindLabel: string): string {
  return `copy image ${imageNumber} (${kindLabel})`;
}

export function downloadCaptureAriaLabel(imageNumber: number, kindLabel: string): string {
  return `download image ${imageNumber} (${kindLabel})`;
}

export function removeCaptureAriaLabel(imageNumber: number, kindLabel: string): string {
  return `remove ${kindLabel} capture (image ${imageNumber})`;
}

export function clipboardMarkerTextFor(copiedIndex: number, totalCaptures: number): string {
  const imageNumber = copiedIndex + 1;
  return totalCaptures > 1
    ? `image ${imageNumber} copied. paste it, then copy the next.`
    : `image ${imageNumber} copied. paste it into the issue.`;
}

export interface ComposeFeedbackViewProps {
  readonly kind: FeedbackKind;
  readonly title: string;
  readonly pickedElementCount: number;
  readonly maskMode: MaskMode;
  readonly captureError: string | null;
  readonly canSubmit: boolean;
  readonly issueBodyPreview: string;
  readonly issuePreviewUrl: string;
  readonly truncated: boolean;
  onChangeKind(kind: FeedbackKind): void;
  onTitleChange(title: string): void;
  onRemoveCapture(id: number): void;
  onRequestUnmask(): void;
  onRemask(): void;
  onReopenPicker(): void;
  onBack(): void;
  onSubmit(): void;
}

export interface SubmittedFeedbackViewProps {
  readonly submittedUrl: string | null;
  readonly clipboardOutcome: ClipboardOutcome;
  readonly copiedCaptureId: number | null;
  onCopyCapture(id: number): void;
  onDownloadCapture(id: number): void;
}

export type ComposeFeedbackDialogProps = {
  readonly open: boolean;
  readonly captures: readonly CaptureArtifact[];
  onClose(): void;
  returnFocusRef?: RefObject<HTMLElement | null>;
} & (
  | {
      readonly step: typeof FeedbackStep.Compose;
      readonly compose: ComposeFeedbackViewProps;
    }
  | {
      readonly step: typeof FeedbackStep.Submitted;
      readonly submitted: SubmittedFeedbackViewProps;
    }
);

interface CapturePreviewEntry {
  readonly artifact: CaptureArtifact;
  readonly url: string;
}

const TITLE_PLACEHOLDERS: Readonly<Record<FeedbackKind['wire'], string>> = Object.freeze({
  [FeedbackKind.Problem.wire]: 'Short summary of what went wrong',
  [FeedbackKind.Feature.wire]: 'Short summary of the improvement',
});

const OUTCOME_TONES: Readonly<Record<ClipboardOutcome['wire'], { readonly cls: string; readonly icon: typeof Info }>> =
  Object.freeze({
    [ClipboardOutcome.Copied.wire]: { cls: 'is-ok', icon: CheckCircle2 },
    [ClipboardOutcome.Downloaded.wire]: { cls: 'is-ok', icon: CheckCircle2 },
    [ClipboardOutcome.NotNeeded.wire]: { cls: '', icon: Info },
    [ClipboardOutcome.Failed.wire]: { cls: 'is-err', icon: AlertTriangle },
  });

function ComposeFeedbackFooter({
  canSubmit,
  onBack,
  onClose,
  onSubmit,
}: {
  readonly canSubmit: boolean;
  onBack(): void;
  onClose(): void;
  onSubmit(): void;
}): ReactElement {
  return (
    <div className="fbw-footer-split">
      <Button type="button" variant="ghost" onClick={onBack}>
        {ComposeFeedbackLabels.Back}
      </Button>
      <div className="fbw-footer-actions">
        <Button type="button" variant="ghost" onClick={onClose}>
          {ComposeFeedbackLabels.Cancel}
        </Button>
        <Button
          type="button"
          variant="primary"
          disabled={!canSubmit}
          icon={ExternalLink}
          onClick={onSubmit}
        >
          {ComposeFeedbackLabels.OpenIssue}
        </Button>
      </div>
    </div>
  );
}

function ComposeFeedbackView({
  compose,
  captures,
  previews,
  confirmingUnmask,
  onSetConfirmingUnmask,
}: {
  readonly compose: ComposeFeedbackViewProps;
  readonly captures: readonly CaptureArtifact[];
  readonly previews: readonly CapturePreviewEntry[];
  readonly confirmingUnmask: boolean;
  onSetConfirmingUnmask(value: boolean): void;
}): ReactElement {
  const pickLimitReasonId = useId();
  const atPickLimit = compose.pickedElementCount >= MAX_PICKED_ELEMENTS;
  const pickButtonLabel =
    compose.pickedElementCount > 0 ? ComposeFeedbackLabels.PickAnotherElement : ComposeFeedbackLabels.PickElement;
  const pickLimitReason = `maximum ${MAX_PICKED_ELEMENTS} elements reached`;

  return (
    <>
      <div className="fbw-field-group">
        <span className="label">{ComposeFeedbackLabels.KindSection}</span>
        <Segmented
          label={ComposeFeedbackLabels.FeedbackKindGroup}
          options={ALL_FEEDBACK_KINDS.map((kind) => ({
            value: kind.wire,
            label: kind.label,
          }))}
          value={compose.kind.wire}
          onChange={(wire) => {
            const next = ALL_FEEDBACK_KINDS.find((kind) => kind.wire === wire);
            if (next && next !== compose.kind) {
              compose.onChangeKind(next);
            }
          }}
        />
      </div>

      <Input
        label={ComposeFeedbackLabels.Title}
        value={compose.title}
        onChange={(event) => compose.onTitleChange(event.target.value)}
        placeholder={TITLE_PLACEHOLDERS[compose.kind.wire]}
      />

      <div className="fbw-section">
        <p className="fbw-dlg-prose">{ComposeFeedbackLabels.TemplateIntro}</p>
        <pre className="fbw-template-preview" tabIndex={0} aria-label={ComposeFeedbackLabels.TemplatePreview}>
          {compose.issueBodyPreview}
        </pre>
        {compose.issuePreviewUrl && (
          <details className="fbw-url-details">
            <summary>{ComposeFeedbackLabels.UrlDetailsSummary}</summary>
            <code>{compose.issuePreviewUrl}</code>
          </details>
        )}
      </div>

      {compose.captureError && (
        <div className="fbw-error-notice" role="alert">
          <AlertTriangle aria-hidden="true" />
          <span>{compose.captureError}</span>
        </div>
      )}

      <div className="fbw-section">
        <div className="fbw-section-head">
          <span className="label">{ComposeFeedbackLabels.ScreenshotsAndElement}</span>
          <div className="fbw-section-actions">
            <Button
              type="button"
              variant="secondary"
              size="sm"
              icon={Crosshair}
              disabled={atPickLimit}
              aria-describedby={atPickLimit ? pickLimitReasonId : undefined}
              title={atPickLimit ? pickLimitReason : undefined}
              onClick={compose.onReopenPicker}
            >
              {pickButtonLabel}
            </Button>
            {atPickLimit && (
              <span id={pickLimitReasonId} className="fbw-capture-dims">
                {pickLimitReason}
              </span>
            )}
          </div>
        </div>

        {captures.length > 0 && (
          <>
            <div className="fbw-unmask-bar">
              <Chip
                chrome
                tone={compose.maskMode === MaskMode.Unmasked ? 'warn' : undefined}
                icon={compose.maskMode === MaskMode.Masked ? EyeOff : Eye}
              >
                {compose.maskMode.label}
              </Chip>
              {compose.maskMode === MaskMode.Masked ? (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  icon={Eye}
                  onClick={() => onSetConfirmingUnmask(true)}
                >
                  {ComposeFeedbackLabels.UnmaskTranscript}
                </Button>
              ) : (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  icon={EyeOff}
                  onClick={compose.onRemask}
                >
                  {ComposeFeedbackLabels.MaskTranscript}
                </Button>
              )}
            </div>

            {confirmingUnmask && compose.maskMode === MaskMode.Masked && (
              <div className="fbw-unmask-warning" role="alert">
                <div className="fbw-unmask-warning-head">
                  <AlertTriangle aria-hidden="true" />
                  <span>{ComposeFeedbackLabels.UnmaskWarning}</span>
                </div>
                <div className="fbw-unmask-actions">
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => onSetConfirmingUnmask(false)}
                  >
                    {ComposeFeedbackLabels.KeepMasked}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    onClick={() => {
                      onSetConfirmingUnmask(false);
                      compose.onRequestUnmask();
                    }}
                  >
                    {ComposeFeedbackLabels.ConfirmUnmask}
                  </Button>
                </div>
              </div>
            )}

            <div className="fbw-captures-grid">
              {captures.map((capture, index) => {
                const imageNumber = index + 1;
                const previewUrl = previews.find((entry) => entry.artifact.id === capture.id)?.url;
                return (
                  <div key={capture.id} className="fbw-capture-card">
                    {previewUrl && (
                      <img
                        src={previewUrl}
                        alt={captureImageAlt(imageNumber, capture.kind.label, capture.maskMode.label)}
                        className="fbw-capture-img"
                      />
                    )}
                    <div className="fbw-capture-meta">
                      <span className="fbw-capture-index">{captureIndexLabel(imageNumber)}</span>
                      <span className="fbw-capture-label">{capture.kind.label}</span>
                      <span className="fbw-capture-dims tnum">
                        {capture.width}×{capture.height}
                      </span>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        icon={Trash2}
                        aria-label={removeCaptureAriaLabel(imageNumber, capture.kind.label)}
                        onClick={() => compose.onRemoveCapture(capture.id)}
                      >
                        {ComposeFeedbackLabels.Remove}
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
          </>
        )}
      </div>

      {compose.truncated && (
        <div className="fbw-trunc-notice" role="status">
          <AlertTriangle aria-hidden="true" />
          <span>{ComposeFeedbackLabels.TruncatedNotice}</span>
        </div>
      )}
    </>
  );
}

function SubmittedFeedbackView({
  submitted,
  captures,
  previews,
}: {
  readonly submitted: SubmittedFeedbackViewProps;
  readonly captures: readonly CaptureArtifact[];
  readonly previews: readonly CapturePreviewEntry[];
}): ReactElement {
  const outcomeDisplay = OUTCOME_TONES[submitted.clipboardOutcome.wire];
  const OutcomeIcon = outcomeDisplay.icon;
  const copiedIndex =
    submitted.copiedCaptureId !== null ? captures.findIndex((c) => c.id === submitted.copiedCaptureId) : -1;
  const clipboardMarkerText =
    copiedIndex !== -1 ? clipboardMarkerTextFor(copiedIndex, captures.length) : null;

  return (
    <>
      <div className={`fbw-submitted-outcome ${outcomeDisplay.cls}`.trim()} role="status">
        <OutcomeIcon aria-hidden="true" />
        <span>{submitted.clipboardOutcome.label}</span>
      </div>

      <p className="fbw-dlg-prose">{ComposeFeedbackLabels.PasteHint}</p>

      {clipboardMarkerText && (
        <div className="fbw-clipboard-marker" role="status">
          <CheckCircle2 aria-hidden="true" />
          <span>{clipboardMarkerText}</span>
        </div>
      )}

      {captures.length > 0 && (
        <div className="fbw-section">
          <span className="label">{ComposeFeedbackLabels.Screenshots}</span>
          <div className="fbw-captures-grid">
            {captures.map((capture, index) => {
              const imageNumber = index + 1;
              const previewUrl = previews.find((entry) => entry.artifact.id === capture.id)?.url;
              const isOnClipboard = submitted.copiedCaptureId === capture.id;
              return (
                <div key={capture.id} className="fbw-capture-card">
                  {previewUrl && (
                    <img
                      src={previewUrl}
                      alt={captureImageAlt(imageNumber, capture.kind.label, capture.maskMode.label)}
                      className="fbw-capture-img"
                    />
                  )}
                  <div className="fbw-capture-meta">
                    <span className="fbw-capture-index">{captureIndexLabel(imageNumber)}</span>
                    <span className="fbw-capture-label">{capture.kind.label}</span>
                    <span className="fbw-capture-dims tnum">
                      {capture.width}×{capture.height}
                    </span>
                    {isOnClipboard && (
                      <Chip chrome tone="ok" icon={CheckCircle2}>
                        {ComposeFeedbackLabels.OnClipboard}
                      </Chip>
                    )}
                  </div>
                  <div className="fbw-submitted-capture-actions">
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      icon={Copy}
                      aria-label={copyCaptureAriaLabel(imageNumber, capture.kind.label)}
                      onClick={() => submitted.onCopyCapture(capture.id)}
                    >
                      {ComposeFeedbackLabels.CopyImage}
                    </Button>
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      icon={Download}
                      aria-label={downloadCaptureAriaLabel(imageNumber, capture.kind.label)}
                      onClick={() => submitted.onDownloadCapture(capture.id)}
                    >
                      {ComposeFeedbackLabels.Download}
                    </Button>
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      )}

      {submitted.submittedUrl && (
        <div className="fbw-fallback-row">
          <span className="fbw-dlg-prose">{ComposeFeedbackLabels.FallbackPrompt}</span>
          <a
            href={submitted.submittedUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="link"
          >
            {ComposeFeedbackLabels.OpenIssue}
          </a>
        </div>
      )}
    </>
  );
}

/**
 * Wide feedback dialog hosting the compose review view and the post-submit
 * confirmation/recovery view while keeping capture object URLs alive across
 * the transition.
 */
export function ComposeFeedbackDialog(props: ComposeFeedbackDialogProps): ReactElement {
  const { open, captures, onClose, returnFocusRef } = props;
  const labelId = useId();
  const [confirmingUnmask, setConfirmingUnmask] = useState(false);
  const [previews, setPreviews] = useState<readonly CapturePreviewEntry[]>([]);

  useEffect(() => {
    if (!open || captures.length === 0 || typeof URL.createObjectURL !== 'function') {
      setPreviews([]);
      return;
    }
    const created = captures.map((artifact) => ({
      artifact,
      url: URL.createObjectURL(artifact.blob),
    }));
    setPreviews(created);
    return () => {
      if (typeof URL.revokeObjectURL !== 'function') return;
      for (const entry of created) {
        URL.revokeObjectURL(entry.url);
      }
    };
  }, [open, captures]);

  const maskMode = props.step === FeedbackStep.Compose ? props.compose.maskMode : null;
  useEffect(() => {
    if (!open || maskMode !== MaskMode.Masked || captures.length === 0) {
      setConfirmingUnmask(false);
    }
  }, [open, maskMode, captures.length]);

  const dialogTitle =
    props.step === FeedbackStep.Submitted ? ComposeFeedbackLabels.SubmittedTitle : props.compose.kind.label;

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={dialogTitle}
      labelId={labelId}
      returnFocusRef={returnFocusRef}
      size="wide"
      className="fbw-compose-dialog"
      footer={
        props.step === FeedbackStep.Submitted ? (
          <Button type="button" variant="primary" onClick={onClose}>
            {ComposeFeedbackLabels.Done}
          </Button>
        ) : (
          <ComposeFeedbackFooter
            canSubmit={props.compose.canSubmit}
            onBack={props.compose.onBack}
            onClose={onClose}
            onSubmit={props.compose.onSubmit}
          />
        )
      }
    >
      {props.step === FeedbackStep.Submitted ? (
        <SubmittedFeedbackView
          submitted={props.submitted}
          captures={captures}
          previews={previews}
        />
      ) : (
        <ComposeFeedbackView
          compose={props.compose}
          captures={captures}
          previews={previews}
          confirmingUnmask={confirmingUnmask}
          onSetConfirmingUnmask={setConfirmingUnmask}
        />
      )}
    </Dialog>
  );
}
