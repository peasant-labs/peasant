/** Pure state machine for the in-app feedback panel. */

import { FEEDBACK_COPY } from './copy';
import {
  FeedbackEventType,
  FeedbackKind,
  FeedbackStep,
  MAX_PICKED_ELEMENTS,
  MAX_TITLE_LENGTH,
  MaskMode,
  PendingCaptureKind,
  type CaptureArtifact,
  type FeedbackAttachment,
  type FeedbackEvent,
  type FeedbackState,
} from './types';

export function createInitialFeedbackState(): FeedbackState {
  return {
    step: FeedbackStep.Closed,
    kind: FeedbackKind.Problem,
    description: '',
    descriptionMissing: false,
    stamp: '',
    title: null,
    attachments: [],
    nextId: 1,
    pending: null,
    replacingId: null,
    captureError: null,
    finish: null,
  };
}

/** The attachment of the page itself, if it has one. */
export function pageAttachment(state: Pick<FeedbackState, 'attachments'>): FeedbackAttachment | undefined {
  return state.attachments.find((item) => item.element === null);
}

export function canPickElement(state: Pick<FeedbackState, 'attachments' | 'pending'>): boolean {
  return state.pending === null && state.attachments.filter((item) => item.element !== null).length < MAX_PICKED_ELEMENTS;
}

/** The title of the issue: what the person typed, or the first line of the description. */
export function feedbackTitle(state: Pick<FeedbackState, 'title' | 'description'>): string {
  if (state.title !== null) return state.title;
  const first = state.description.trim().split('\n', 1)[0].trim();
  const letters = Array.from(first);
  return letters.length <= MAX_TITLE_LENGTH ? first : `${letters.slice(0, MAX_TITLE_LENGTH - 1).join('')}…`;
}

/** Puts a finished screenshot where it belongs. A retaken one keeps its place and its note. */
function attach(state: FeedbackState, image: CaptureArtifact): FeedbackState {
  const { pending } = state;
  if (pending === null) return state;
  const done = { ...state, pending: null, replacingId: null, captureError: null };
  if (pending.kind === PendingCaptureKind.Page) {
    const before = pageAttachment(state);
    const page: FeedbackAttachment = {
      id: before?.id ?? state.nextId,
      element: null,
      image,
      route: pending.route,
      onOpen: pending.onOpen,
      note: before?.note ?? '',
    };
    return {
      ...done,
      attachments: [page, ...state.attachments.filter((item) => item.element !== null)],
      nextId: before === undefined ? state.nextId + 1 : state.nextId,
    };
  }
  const { element, route } = pending;
  const taken: FeedbackAttachment = { id: element.id, element, image, route, onOpen: false, note: '' };
  if (state.attachments.some((item) => item.id === element.id)) {
    return {
      ...done,
      attachments: state.attachments.map((item) => (item.id === element.id ? { ...taken, note: item.note } : item)),
    };
  }
  return { ...done, attachments: [...state.attachments, taken], nextId: state.nextId + 1 };
}

/** What a screenshot being taken allows: its own end, and writing. Nothing that starts another. */
function whileComposing(state: FeedbackState, event: FeedbackEvent): FeedbackState {
  const idle = state.pending === null;
  switch (event.type) {
    case FeedbackEventType.ChangeKind:
      return { ...state, kind: event.kind };
    case FeedbackEventType.ChangeDescription:
      return { ...state, description: event.description, descriptionMissing: false };
    case FeedbackEventType.ChangeNote:
      return {
        ...state,
        attachments: state.attachments.map((item) => (item.id === event.id ? { ...item, note: event.note } : item)),
      };
    case FeedbackEventType.CapturePage:
      if (!idle) return state;
      return {
        ...state,
        captureError: null,
        pending: { kind: PendingCaptureKind.Page, route: event.route, onOpen: false, maskMode: MaskMode.Masked },
      };
    case FeedbackEventType.StartPicking:
      if (!idle || (event.replacingId === null && !canPickElement(state))) return state;
      return { ...state, step: FeedbackStep.Picking, replacingId: event.replacingId, captureError: null };
    case FeedbackEventType.CaptureSucceeded:
      return attach(state, event.image);
    case FeedbackEventType.CaptureFailed:
      return idle ? state : { ...state, pending: null, replacingId: null, captureError: event.error };
    case FeedbackEventType.RemoveAttachment:
      if (!idle) return state;
      return { ...state, attachments: state.attachments.filter((item) => item.id !== event.id), captureError: null };
    case FeedbackEventType.SetMaskMode: {
      const target = state.attachments.find((item) => item.id === event.id);
      if (!idle || target === undefined || target.image.maskMode === event.maskMode) return state;
      // It takes the page again, and another page is not the one the person is talking about.
      if (target.element === null && target.route !== event.route) return { ...state, captureError: FEEDBACK_COPY.otherPage };
      const shared = { route: event.route, maskMode: event.maskMode };
      return {
        ...state,
        captureError: null,
        pending:
          target.element === null
            ? { kind: PendingCaptureKind.Page, onOpen: false, ...shared }
            : { kind: PendingCaptureKind.Element, element: target.element, ...shared },
      };
    }
    case FeedbackEventType.Review:
      if (!idle) return state;
      if (state.description.trim() === '') return { ...state, descriptionMissing: true };
      return { ...state, step: FeedbackStep.Review, stamp: event.stamp };
    default:
      return state;
  }
}

export function feedbackReducer(state: FeedbackState, event: FeedbackEvent): FeedbackState {
  if (event.type === FeedbackEventType.Discard) return createInitialFeedbackState();
  if (event.type === FeedbackEventType.Close) {
    // What was written stays for the next time, until the person says they are done with it:
    // peasant cannot see whether the issue was posted.
    return { ...state, step: FeedbackStep.Closed, pending: null, replacingId: null };
  }
  switch (state.step) {
    case FeedbackStep.Closed: {
      if (event.type !== FeedbackEventType.Open) return state;
      if (state.finish !== null) return { ...state, step: FeedbackStep.Finish };
      const kept = state.attachments.length > 0 || state.description !== '';
      return {
        ...state,
        step: FeedbackStep.Compose,
        captureError: null,
        pending: kept
          ? null
          : { kind: PendingCaptureKind.Page, route: event.route, onOpen: true, maskMode: MaskMode.Masked },
      };
    }
    case FeedbackStep.Compose:
      return whileComposing(state, event);
    case FeedbackStep.Picking:
      switch (event.type) {
        case FeedbackEventType.PickCancelled:
          return { ...state, step: FeedbackStep.Compose, replacingId: null };
        case FeedbackEventType.PickConfirmed:
          return {
            ...state,
            step: FeedbackStep.Compose,
            pending: {
              kind: PendingCaptureKind.Element,
              element: { ...event.element, id: state.replacingId ?? state.nextId },
              route: event.route,
              maskMode: MaskMode.Masked,
            },
          };
        default:
          return state;
      }
    case FeedbackStep.Review:
      switch (event.type) {
        case FeedbackEventType.ChangeTitle:
          return { ...state, title: event.title };
        case FeedbackEventType.ChangeDescription:
          return { ...state, description: event.description, descriptionMissing: false };
        case FeedbackEventType.BackToCompose:
          return { ...state, step: FeedbackStep.Compose };
        case FeedbackEventType.Finished:
          if (state.description.trim() === '') return { ...state, descriptionMissing: true };
          return { ...state, step: FeedbackStep.Finish, finish: event.finish };
        default:
          return state;
      }
    case FeedbackStep.Finish:
      return event.type === FeedbackEventType.BackToReview
        ? { ...state, step: FeedbackStep.Review, stamp: event.stamp, finish: null }
        : state;
    default: {
      const unhandled: never = state.step;
      throw new Error(`Unhandled feedback step: ${String(unhandled)}`);
    }
  }
}
