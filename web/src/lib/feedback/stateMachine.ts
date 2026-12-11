/** Pure state machine for the in-app feedback flow. */

import {
  CaptureKind,
  ClipboardOutcome,
  FeedbackEventType,
  FeedbackKind,
  FeedbackStep,
  MAX_CAPTURES,
  MAX_PICKED_ELEMENTS,
  MaskMode,
  PendingCaptureKind,
  type ActiveFeedbackDialogStep,
  type CaptureArtifact,
  type FeedbackEvent,
  type FeedbackState,
  type PickedElementInfo,
} from './types';

function assertNever(value: never): never {
  throw new Error(`Unhandled feedback state: ${String(value)}`);
}

function assignMonotonicIds(
  incoming: readonly CaptureArtifact[],
  startingId: number,
  reservedIds: ReadonlySet<number>,
): { artifacts: CaptureArtifact[]; nextCaptureId: number } {
  let nextId = startingId;
  const used = new Set(reservedIds);
  const artifacts = incoming.map((artifact) => {
    let id = artifact.id;
    if (id < nextId || used.has(id)) {
      while (used.has(nextId)) {
        nextId += 1;
      }
      id = nextId;
      nextId += 1;
    } else {
      nextId = Math.max(nextId, id + 1);
    }
    used.add(id);
    return id === artifact.id ? artifact : { ...artifact, id };
  });
  return { artifacts, nextCaptureId: nextId };
}

function applyCaptureBatch(state: FeedbackState, rawIncoming: readonly CaptureArtifact[]): {
  captures: readonly CaptureArtifact[];
  nextCaptureId: number;
} {
  const replaceAll = state.pendingCapture?.kind === PendingCaptureKind.All;
  const reservedIds = new Set(replaceAll ? [] : state.captures.map((c) => c.id));
  const { artifacts, nextCaptureId } = assignMonotonicIds(rawIncoming, state.nextCaptureId, reservedIds);

  if (replaceAll) {
    // Re-capturing all (mask mode switch) preserves chronological positions: each element
    // capture is replaced in place and the latest page capture slot holds the refreshed
    // viewport shot (dropping any earlier stale opposite-mask page shots).
    const freshByElement = new Map<number, CaptureArtifact>();
    let freshPage: CaptureArtifact | null = null;
    for (const artifact of artifacts) {
      if (artifact.kind === CaptureKind.Page) {
        freshPage = artifact;
      } else if (artifact.elementId !== null) {
        freshByElement.set(artifact.elementId, artifact);
      }
    }

    let lastPageIdx = -1;
    for (let i = state.captures.length - 1; i >= 0; i -= 1) {
      if (state.captures[i].kind === CaptureKind.Page) {
        lastPageIdx = i;
        break;
      }
    }

    const placedElementIds = new Set<number>();
    let placedPage = false;
    const rebuilt: CaptureArtifact[] = [];

    state.captures.forEach((existing, idx) => {
      if (existing.kind === CaptureKind.Page) {
        if (idx === lastPageIdx && freshPage) {
          rebuilt.push(freshPage);
          placedPage = true;
        }
        return;
      }
      if (existing.elementId !== null) {
        const fresh = freshByElement.get(existing.elementId);
        if (fresh) {
          rebuilt.push(fresh);
          placedElementIds.add(existing.elementId);
        }
      }
    });

    for (const artifact of artifacts) {
      if (artifact.kind === CaptureKind.Page) {
        if (!placedPage && freshPage) {
          rebuilt.push(freshPage);
          placedPage = true;
        }
      } else if (artifact.elementId !== null && !placedElementIds.has(artifact.elementId)) {
        rebuilt.push(artifact);
      }
    }

    return {
      captures: rebuilt.slice(0, MAX_CAPTURES),
      nextCaptureId,
    };
  }

  const merged = [...state.captures];
  for (const artifact of artifacts) {
    if (artifact.kind === CaptureKind.Page) {
      if (merged.length < MAX_CAPTURES) {
        merged.push(artifact);
      }
      continue;
    }
    const existingIndex = merged.findIndex(
      (item) => item.kind === CaptureKind.Element && item.elementId === artifact.elementId,
    );
    if (existingIndex !== -1) {
      merged[existingIndex] = artifact;
    } else if (merged.length < MAX_CAPTURES) {
      merged.push(artifact);
    }
  }

  return {
    captures: merged,
    nextCaptureId,
  };
}

export function createInitialFeedbackState(): FeedbackState {
  return {
    step: FeedbackStep.Closed,
    kind: FeedbackKind.Problem,
    pickedElements: [],
    nextElementId: 1,
    nextCaptureId: 1,
    pendingCapture: null,
    returnStep: FeedbackStep.Compose,
    maskMode: MaskMode.Masked,
    captures: [],
    captureError: null,
    title: '',
    submittedUrl: null,
    clipboardOutcome: ClipboardOutcome.NotNeeded,
    copiedCaptureId: null,
  };
}

export function canSubmitFeedback(state: Pick<FeedbackState, 'step'>): boolean {
  return state.step === FeedbackStep.Compose;
}

function handleActiveDialogCaptureEvent(
  state: FeedbackState,
  event: FeedbackEvent,
  activeStep: ActiveFeedbackDialogStep,
): FeedbackState | null {
  switch (event.type) {
    case FeedbackEventType.CloseAll:
      return createInitialFeedbackState();
    case FeedbackEventType.CaptureScreen:
      if (state.captures.length >= MAX_CAPTURES) {
        return state;
      }
      return {
        ...state,
        step: FeedbackStep.Capturing,
        returnStep: activeStep,
        pendingCapture: { kind: PendingCaptureKind.Page },
        captureError: null,
      };
    case FeedbackEventType.ReopenPicker:
      if (state.captures.length >= MAX_CAPTURES || state.pickedElements.length >= MAX_PICKED_ELEMENTS) {
        return state;
      }
      return {
        ...state,
        step: FeedbackStep.Picking,
        returnStep: activeStep,
        captureError: null,
      };
    case FeedbackEventType.RemoveCapture: {
      const target = state.captures.find((artifact) => artifact.id === event.id);
      if (!target) {
        return state;
      }
      const remainingCaptures = state.captures.filter((artifact) => artifact.id !== event.id);
      const remainingElements =
        target.kind === CaptureKind.Element && target.elementId !== null
          ? state.pickedElements.filter((el) => el.id !== target.elementId)
          : state.pickedElements;
      const removedCopied = state.copiedCaptureId === event.id;
      const nextClipboardOutcome =
        activeStep === FeedbackStep.Submitted &&
        (remainingCaptures.length === 0 || (removedCopied && state.clipboardOutcome === ClipboardOutcome.Copied))
          ? ClipboardOutcome.NotNeeded
          : state.clipboardOutcome;
      return {
        ...state,
        captures: remainingCaptures,
        pickedElements: remainingElements,
        copiedCaptureId: removedCopied ? null : state.copiedCaptureId,
        clipboardOutcome: nextClipboardOutcome,
      };
    }
    case FeedbackEventType.SetMaskMode: {
      if (state.captures.length === 0) {
        return state.maskMode === event.maskMode ? state : { ...state, maskMode: event.maskMode };
      }
      return {
        ...state,
        step: FeedbackStep.Capturing,
        returnStep: activeStep,
        maskMode: event.maskMode,
        pendingCapture: { kind: PendingCaptureKind.All },
        captureError: null,
      };
    }
    default:
      return null;
  }
}

export function feedbackReducer(state: FeedbackState, event: FeedbackEvent): FeedbackState {
  switch (state.step) {
    case FeedbackStep.Closed: {
      if (event.type === FeedbackEventType.OpenMenu) {
        return { ...state, step: FeedbackStep.MenuOpen };
      }
      return state;
    }

    case FeedbackStep.MenuOpen: {
      switch (event.type) {
        case FeedbackEventType.CloseAll:
          return createInitialFeedbackState();
        case FeedbackEventType.SelectKind:
          return {
            ...state,
            step: FeedbackStep.Compose,
            returnStep: FeedbackStep.Compose,
            kind: event.kind,
          };
        default:
          return state;
      }
    }

    case FeedbackStep.Picking: {
      switch (event.type) {
        case FeedbackEventType.PickCancelled:
          return { ...state, step: state.returnStep };
        case FeedbackEventType.PickConfirmed: {
          if (state.pickedElements.length >= MAX_PICKED_ELEMENTS || state.captures.length >= MAX_CAPTURES) {
            return { ...state, step: state.returnStep };
          }
          const assignedElement: PickedElementInfo = {
            ...event.element,
            id: state.nextElementId,
          };
          return {
            ...state,
            step: FeedbackStep.Capturing,
            pickedElements: [...state.pickedElements, assignedElement],
            nextElementId: state.nextElementId + 1,
            pendingCapture: {
              kind: PendingCaptureKind.Element,
              elementId: assignedElement.id,
            },
            captureError: null,
          };
        }
        default:
          return state;
      }
    }

    case FeedbackStep.Capturing: {
      switch (event.type) {
        case FeedbackEventType.CaptureSucceeded: {
          const { captures, nextCaptureId } = applyCaptureBatch(state, event.captures);
          return {
            ...state,
            step: state.returnStep,
            captures,
            nextCaptureId,
            pendingCapture: null,
            captureError: null,
          };
        }
        case FeedbackEventType.CaptureFailed: {
          const { captures, nextCaptureId } = applyCaptureBatch(state, event.partialCaptures ?? []);
          return {
            ...state,
            step: state.returnStep,
            captures,
            nextCaptureId,
            pendingCapture: null,
            captureError: event.error,
          };
        }
        default:
          return state;
      }
    }

    case FeedbackStep.Compose: {
      const shared = handleActiveDialogCaptureEvent(state, event, FeedbackStep.Compose);
      if (shared) {
        return shared;
      }
      switch (event.type) {
        case FeedbackEventType.ChangeKind:
          return { ...state, kind: event.kind };
        case FeedbackEventType.UpdateDraft:
          return {
            ...state,
            title: event.title,
          };
        case FeedbackEventType.SubmitSucceeded:
          return {
            ...state,
            step: FeedbackStep.Submitted,
            returnStep: FeedbackStep.Submitted,
            submittedUrl: event.url,
            clipboardOutcome: event.clipboardOutcome,
            copiedCaptureId:
              event.clipboardOutcome === ClipboardOutcome.Copied
                ? (event.copiedCaptureId ?? state.captures[0]?.id ?? null)
                : null,
          };
        default:
          return state;
      }
    }

    case FeedbackStep.Submitted: {
      const shared = handleActiveDialogCaptureEvent(state, event, FeedbackStep.Submitted);
      if (shared) {
        return shared;
      }
      switch (event.type) {
        case FeedbackEventType.CopyCaptureSettled:
          return {
            ...state,
            clipboardOutcome: event.clipboardOutcome,
            copiedCaptureId: event.clipboardOutcome === ClipboardOutcome.Copied ? event.captureId : null,
          };
        default:
          return state;
      }
    }

    default:
      return assertNever(state.step);
  }
}
