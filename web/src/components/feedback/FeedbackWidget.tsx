'use client';

import { useCallback, useEffect, useMemo, useReducer, useRef, useState, type ReactElement } from 'react';
import { ComposeFeedbackDialog } from '@/components/feedback/ComposeFeedbackDialog';
import { ElementPickerOverlay } from '@/components/feedback/ElementPickerOverlay';
import { FeedbackLauncher } from '@/components/feedback/FeedbackLauncher';
import { useConnectionState } from '@/contexts/WebSocketContext';
import { useTheme } from '@/hooks/useTheme';
import { parseTheme } from '@/lib/theme';
import { captureFeedbackArtifacts, copyPngToClipboard, downloadPngBlob } from '@/lib/feedback/capture';
import { createBrowserPickerAdapter, feedbackDisabled } from '@/lib/feedback/domTarget';
import { buildGitHubIssueUrl } from '@/lib/feedback/issueUrl';
import { isInsideMaskedElement } from '@/lib/feedback/masking';
import { canSubmitFeedback, createInitialFeedbackState, feedbackReducer } from '@/lib/feedback/stateMachine';
import {
  CaptureKind,
  ClipboardOutcome,
  FeedbackEventType,
  FeedbackStep,
  MaskMode,
  PendingCaptureKind,
  type CaptureArtifact,
  type CaptureElementTarget,
  type FeedbackContextInfo,
  type FeedbackKind,
  type FeedbackTheme,
  type PickedElementDraft,
} from '@/lib/feedback/types';

function readFeedbackContext(theme: FeedbackTheme, serverVersion: string | null): FeedbackContextInfo {
  const domTheme = typeof document !== 'undefined' ? document.documentElement.dataset.theme : undefined;
  const resolvedTheme: FeedbackTheme = parseTheme(domTheme) ?? theme;
  return {
    route: typeof window !== 'undefined' ? window.location.pathname : '/',
    viewport: {
      width: typeof window !== 'undefined' ? window.innerWidth : 0,
      height: typeof window !== 'undefined' ? window.innerHeight : 0,
    },
    theme: resolvedTheme,
    appVersion: serverVersion ?? 'unknown',
    userAgent: typeof navigator !== 'undefined' ? navigator.userAgent : '',
  };
}

function primaryCaptureToCopy(captures: readonly CaptureArtifact[]): CaptureArtifact | null {
  return captures[0] ?? null;
}

function captureFilename(feedbackKind: FeedbackKind, artifact: CaptureArtifact, imageNumber: number): string {
  if (artifact.kind === CaptureKind.Element) {
    return `peasant-feedback-${feedbackKind.wire}-element-${imageNumber}.png`;
  }
  return `peasant-feedback-${feedbackKind.wire}-${artifact.kind.wire}-${imageNumber}.png`;
}

/**
 * Peasant in-app feedback widget host: owns the flow reducer, browser context,
 * lazy screenshot capture, and synchronous clipboard + GitHub issue handoff.
 * Deferred until after mount and omitted under `?fb=off`.
 */
export function FeedbackWidget(): ReactElement | null {
  const [enabled, setEnabled] = useState(false);
  const [state, dispatch] = useReducer(feedbackReducer, undefined, createInitialFeedbackState);
  const { theme } = useTheme();
  const { serverVersion } = useConnectionState();

  const launcherRef = useRef<HTMLButtonElement | null>(null);
  const pickedElementsMapRef = useRef<Map<number, Element>>(new Map());
  const mountedRef = useRef(true);
  const submittingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    const sync = () => setEnabled(!feedbackDisabled(window.location.search));
    sync();
    window.addEventListener('popstate', sync);
    return () => window.removeEventListener('popstate', sync);
  }, []);

  useEffect(() => {
    if (state.step !== FeedbackStep.Compose) {
      submittingRef.current = false;
    }
  }, [state.step]);

  // Keep the live DOM map strictly aligned with reducer-owned pickedElements.
  useEffect(() => {
    const liveIds = new Set(state.pickedElements.map((item) => item.id));
    for (const id of pickedElementsMapRef.current.keys()) {
      if (!liveIds.has(id)) {
        pickedElementsMapRef.current.delete(id);
      }
    }
  }, [state.pickedElements]);

  useEffect(() => {
    if (!enabled || state.step !== FeedbackStep.Capturing || !state.pendingCapture) return;
    let cancelled = false;

    const pending = state.pendingCapture;
    let elements: CaptureElementTarget[];
    let capturePage: boolean;

    switch (pending.kind) {
      case PendingCaptureKind.Element: {
        const el = pickedElementsMapRef.current.get(pending.elementId);
        elements = el ? [{ id: pending.elementId, el }] : [];
        capturePage = false;
        break;
      }
      case PendingCaptureKind.Page: {
        elements = [];
        capturePage = true;
        break;
      }
      case PendingCaptureKind.All: {
        elements = state.pickedElements.flatMap((info) => {
          const el = pickedElementsMapRef.current.get(info.id);
          return el ? [{ id: info.id, el }] : [];
        });
        capturePage = state.captures.some((c) => c.kind === CaptureKind.Page);
        break;
      }
      default: {
        const exhaustive: never = pending;
        return exhaustive;
      }
    }

    void captureFeedbackArtifacts({
      elements,
      capturePage,
      maskMode: state.maskMode,
      nextCaptureId: state.nextCaptureId,
    })
      .then((result) => {
        if (cancelled) return;
        if (result.errors.length > 0) {
          dispatch({
            type: FeedbackEventType.CaptureFailed,
            error: result.errors.join('; '),
            partialCaptures: result.captures,
          });
          return;
        }
        dispatch({
          type: FeedbackEventType.CaptureSucceeded,
          captures: result.captures,
        });
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        dispatch({
          type: FeedbackEventType.CaptureFailed,
          error: err instanceof Error && err.message ? err.message : 'Screenshot capture failed',
        });
      });

    return () => {
      cancelled = true;
    };
  }, [
    enabled,
    state.step,
    state.pendingCapture,
    state.pickedElements,
    state.captures,
    state.maskMode,
    state.nextCaptureId,
  ]);

  const pickerAdapter = useMemo(
    () => createBrowserPickerAdapter((el) => isInsideMaskedElement(el, state.maskMode)),
    [state.maskMode],
  );

  const elementImageNumbers = useMemo(() => {
    const map: Record<number, number> = {};
    state.captures.forEach((artifact, index) => {
      if (artifact.kind === CaptureKind.Element && artifact.elementId !== null) {
        map[artifact.elementId] = index + 1;
      }
    });
    return map;
  }, [state.captures]);

  const handleCloseAll = useCallback(() => {
    dispatch({ type: FeedbackEventType.CloseAll });
  }, []);

  const handleLauncherOpenChange = useCallback((open: boolean) => {
    dispatch({ type: open ? FeedbackEventType.OpenMenu : FeedbackEventType.CloseAll });
  }, []);

  const handleSelectKind = useCallback((kind: FeedbackKind) => {
    dispatch({ type: FeedbackEventType.SelectKind, kind });
  }, []);

  const handlePickConfirm = useCallback(
    (el: Element, info: PickedElementDraft) => {
      if (state.step !== FeedbackStep.Picking) return;
      pickedElementsMapRef.current.set(state.nextElementId, el);
      dispatch({ type: FeedbackEventType.PickConfirmed, element: info });
    },
    [state.nextElementId, state.step],
  );

  const handlePickCancel = useCallback(() => {
    dispatch({ type: FeedbackEventType.PickCancelled });
  }, []);

  const handleCaptureScreen = useCallback(() => {
    dispatch({ type: FeedbackEventType.CaptureScreen });
  }, []);

  const handleReopenPicker = useCallback(() => {
    dispatch({ type: FeedbackEventType.ReopenPicker });
  }, []);

  const handleRequestUnmask = useCallback(() => {
    dispatch({ type: FeedbackEventType.SetMaskMode, maskMode: MaskMode.Unmasked });
  }, []);

  const handleRemask = useCallback(() => {
    dispatch({ type: FeedbackEventType.SetMaskMode, maskMode: MaskMode.Masked });
  }, []);

  const handleRemoveCapture = useCallback((id: number) => {
    dispatch({ type: FeedbackEventType.RemoveCapture, id });
  }, []);

  const handleSubmit = useCallback(() => {
    if (!canSubmitFeedback(state) || submittingRef.current) return;
    submittingRef.current = true;

    const { url } = buildGitHubIssueUrl({
      kind: state.kind,
      title: state.title,
      elements: state.pickedElements,
      elementImageNumbers,
      imageCount: state.captures.length,
      context: readFeedbackContext(theme, serverVersion),
    });

    const capture = primaryCaptureToCopy(state.captures);
    // Start clipboard write synchronously before window.open so Safari keeps user-gesture activation.
    const clipboardPromise = capture ? copyPngToClipboard(capture.blob) : null;

    window.open(url, '_blank', 'noopener,noreferrer');

    if (!clipboardPromise) {
      submittingRef.current = false;
      dispatch({
        type: FeedbackEventType.SubmitSucceeded,
        url,
        clipboardOutcome: ClipboardOutcome.NotNeeded,
      });
      return;
    }

    void clipboardPromise
      .then((clipboardOutcome) => {
        if (!mountedRef.current) return;
        dispatch({
          type: FeedbackEventType.SubmitSucceeded,
          url,
          clipboardOutcome,
          copiedCaptureId: clipboardOutcome === ClipboardOutcome.Copied ? capture?.id ?? null : null,
        });
      })
      .catch(() => {
        if (!mountedRef.current) return;
        dispatch({
          type: FeedbackEventType.SubmitSucceeded,
          url,
          clipboardOutcome: ClipboardOutcome.Failed,
          copiedCaptureId: null,
        });
      })
      .finally(() => {
        submittingRef.current = false;
      });
  }, [state, elementImageNumbers, theme, serverVersion]);

  const handleCopyCapture = useCallback(
    (id: number) => {
      const artifact = state.captures.find((item) => item.id === id);
      if (!artifact) return;
      void copyPngToClipboard(artifact.blob)
        .then((clipboardOutcome) => {
          if (!mountedRef.current) return;
          dispatch({
            type: FeedbackEventType.CopyCaptureSettled,
            captureId: artifact.id,
            clipboardOutcome,
          });
        })
        .catch(() => {
          if (!mountedRef.current) return;
          dispatch({
            type: FeedbackEventType.CopyCaptureSettled,
            captureId: artifact.id,
            clipboardOutcome: ClipboardOutcome.Failed,
          });
        });
    },
    [state.captures],
  );

  const handleDownloadCapture = useCallback(
    (id: number) => {
      const index = state.captures.findIndex((item) => item.id === id);
      if (index === -1) return;
      const artifact = state.captures[index];
      downloadPngBlob(artifact.blob, captureFilename(state.kind, artifact, index + 1));
    },
    [state.captures, state.kind],
  );

  if (!enabled) return null;

  // The compose dialog and its scrim are portaled outside the excluded widget
  // root, so they stay closed while a capture runs or the page shot would show them.
  const composeOpen = state.step === FeedbackStep.Compose || state.step === FeedbackStep.Submitted;
  const capturing = state.step === FeedbackStep.Capturing;

  const context = readFeedbackContext(theme, serverVersion);
  const issuePreview = composeOpen
    ? buildGitHubIssueUrl({
        kind: state.kind,
        title: state.title,
        elements: state.pickedElements,
        elementImageNumbers,
        imageCount: state.captures.length,
        context,
      })
    : null;

  const launcherDisabled = state.step !== FeedbackStep.Closed && state.step !== FeedbackStep.MenuOpen;

  const sharedCaptureControls = {
    pickedElementCount: state.pickedElements.length,
    maskMode: state.maskMode,
    captureError: state.captureError,
    onCaptureScreen: handleCaptureScreen,
    onReopenPicker: handleReopenPicker,
    onRequestUnmask: handleRequestUnmask,
    onRemask: handleRemask,
    onRemoveCapture: handleRemoveCapture,
  };

  return (
    <div data-feedback-widget="">
      <FeedbackLauncher
        open={state.step === FeedbackStep.MenuOpen}
        onOpenChange={handleLauncherOpenChange}
        onSelectKind={handleSelectKind}
        disabled={launcherDisabled}
        launcherRef={launcherRef}
      />

      <p className="sr-only fbw-sr-only" role="status" aria-live="polite">
        {capturing ? 'capturing screenshot' : ''}
      </p>

      <ElementPickerOverlay
        active={state.step === FeedbackStep.Picking}
        adapter={pickerAdapter}
        onConfirm={handlePickConfirm}
        onCancel={handlePickCancel}
      />

      {/* Keep one tree position while open so preview object URLs survive compose -> submitted; they are revoked when it closes. */}
      {state.step === FeedbackStep.Submitted ? (
        <ComposeFeedbackDialog
          open={composeOpen}
          step={FeedbackStep.Submitted}
          captures={state.captures}
          onClose={handleCloseAll}
          returnFocusRef={launcherRef}
          submitted={{
            ...sharedCaptureControls,
            submittedUrl: state.submittedUrl,
            clipboardOutcome: state.clipboardOutcome,
            copiedCaptureId: state.copiedCaptureId,
            onCopyCapture: handleCopyCapture,
            onDownloadCapture: handleDownloadCapture,
          }}
        />
      ) : (
        <ComposeFeedbackDialog
          open={composeOpen}
          step={FeedbackStep.Compose}
          captures={state.captures}
          onClose={handleCloseAll}
          returnFocusRef={launcherRef}
          compose={{
            ...sharedCaptureControls,
            kind: state.kind,
            title: state.title,
            canSubmit: canSubmitFeedback(state),
            issueBodyPreview: issuePreview?.body ?? '',
            truncated: issuePreview?.truncated ?? false,
            onChangeKind: (kind) => dispatch({ type: FeedbackEventType.ChangeKind, kind }),
            onTitleChange: (title) => dispatch({ type: FeedbackEventType.UpdateDraft, title }),
            onSubmit: handleSubmit,
          }}
        />
      )}
    </div>
  );
}
