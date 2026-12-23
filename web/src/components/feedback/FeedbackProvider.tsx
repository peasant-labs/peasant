'use client';

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  type ReactElement,
  type ReactNode,
} from 'react';
import { ElementPickerOverlay } from '@/components/feedback/ElementPickerOverlay';
import { FeedbackPanel } from '@/components/feedback/FeedbackPanel';
import { useConnectionState } from '@/contexts/WebSocketContext';
import { useTheme } from '@/hooks/useTheme';
import { captureFeedbackArtifacts, downloadPngBlob } from '@/lib/feedback/capture';
import { FEEDBACK_COPY } from '@/lib/feedback/copy';
import { createBrowserPickerAdapter, feedbackDisabled } from '@/lib/feedback/domTarget';
import { buildGitHubIssueUrl, screenshotFilename } from '@/lib/feedback/issueUrl';
import { isInsideMaskedElement } from '@/lib/feedback/masking';
import { createInitialFeedbackState, feedbackReducer, feedbackTitle, pageAttachment } from '@/lib/feedback/stateMachine';
import {
  FeedbackEventType,
  FeedbackStep,
  MaskMode,
  PendingCaptureKind,
  type CaptureElementTarget,
  type FeedbackContextInfo,
  type FeedbackTheme,
  type PickedElementDraft,
} from '@/lib/feedback/types';

/** The way into the feedback panel, for the chrome that opens it. */
export interface FeedbackControl {
  readonly open: boolean;
  readonly toggle: () => void;
}

const FeedbackControlContext = createContext<FeedbackControl | null>(null);

/** The panel's switch, or null where there is no panel (`?fb=off`, or outside the shell). */
export function useFeedbackControl(): FeedbackControl | null {
  return useContext(FeedbackControlContext);
}

/** Says on the document that the panel has a column of its own, so the page makes room (feedback-panel.css). */
const DOCKED_ATTRIBUTE = 'data-feedback-docked';
/** Says that the panel is on screen, docked or not, so what floats at the right edge can move (`--feedback-dock-width`). */
const OPEN_ATTRIBUTE = 'data-feedback-open';

/** Where the panel covers the whole page (feedback-panel.css), so nothing behind it can be reached. */
const COVERS_PAGE = '(width < 768px)';
const PAGE_SELECTOR = '.asb-layout';
/** Opens fairtrade's sidebar on a phone. The feedback item inside it is hidden again once it was used. */
const PHONE_MENU_SELECTOR = '.asb-menu';

/** The path only: a query can hold a search, which is the person's own words. */
function currentRoute(): string {
  return window.location.pathname;
}

function contextFor(route: string, theme: FeedbackTheme, serverVersion: string | null): FeedbackContextInfo {
  return {
    route,
    viewport: { width: window.innerWidth, height: window.innerHeight },
    theme,
    appVersion: serverVersion ?? 'unknown',
    userAgent: navigator.userAgent,
  };
}

const pickerAdapter = createBrowserPickerAdapter((el) => isInsideMaskedElement(el, MaskMode.Masked));

/**
 * Feedback, from the page it is about: owns the draft, takes the screenshots, and
 * hands the finished text to GitHub's own issue form. Peasant sends nothing itself.
 *
 * The page keeps working beside the panel. A screenshot is taken of the page at
 * its full width, so the panel floats over the page while one is taken and gets
 * its own column when it is done.
 */
export function FeedbackProvider({ children }: { children: ReactNode }): ReactElement {
  const [enabled, setEnabled] = useState(false);
  const [state, dispatch] = useReducer(feedbackReducer, undefined, createInitialFeedbackState);
  const { theme } = useTheme();
  const { serverVersion } = useConnectionState();
  /** The live elements behind the picked ones, for taking their screenshots again. */
  const elements = useRef(new Map<number, Element>());
  /** The element just picked. It counts only once its screenshot is taken: until then an earlier one stays. */
  const candidate = useRef<Element | null>(null);
  const opener = useRef<HTMLElement | null>(null);

  useEffect(() => {
    const sync = () => setEnabled(!feedbackDisabled(window.location.search));
    sync();
    window.addEventListener('popstate', sync);
    return () => window.removeEventListener('popstate', sync);
  }, []);

  const { step, pending } = state;
  const visible = enabled && step !== FeedbackStep.Closed && step !== FeedbackStep.Picking;
  const docked = visible && pending === null;
  useEffect(() => {
    if (!visible) return;
    document.documentElement.setAttribute(OPEN_ATTRIBUTE, '');
    return () => document.documentElement.removeAttribute(OPEN_ATTRIBUTE);
  }, [visible]);
  useEffect(() => {
    if (!docked) return;
    document.documentElement.setAttribute(DOCKED_ATTRIBUTE, '');
    return () => document.documentElement.removeAttribute(DOCKED_ATTRIBUTE);
  }, [docked]);

  useEffect(() => {
    const page = document.querySelector(PAGE_SELECTOR);
    if (!visible || page === null) return;
    const query = window.matchMedia?.(COVERS_PAGE);
    const sync = () => page.toggleAttribute('inert', query?.matches ?? false);
    sync();
    query?.addEventListener('change', sync);
    return () => {
      query?.removeEventListener('change', sync);
      page.removeAttribute('inert');
    };
  }, [visible]);

  useEffect(() => {
    if (pending === null) return;
    let cancelled = false;
    const targets: CaptureElementTarget[] = [];
    if (pending.kind === PendingCaptureKind.Element) {
      const el = candidate.current ?? elements.current.get(pending.element.id);
      if (el === undefined || !el.isConnected) {
        dispatch({ type: FeedbackEventType.CaptureFailed, error: FEEDBACK_COPY.gone });
        return;
      }
      targets.push({ id: pending.element.id, el });
    }
    void captureFeedbackArtifacts({
      elements: targets,
      capturePage: pending.kind === PendingCaptureKind.Page,
      maskMode: pending.maskMode,
    })
      .then(({ captures, errors }) => {
        if (cancelled) return;
        const image = captures[0];
        if (image === undefined) throw new Error(errors.join('; '));
        for (const { id, el } of targets) elements.current.set(id, el);
        dispatch({ type: FeedbackEventType.CaptureSucceeded, image });
      })
      .catch((failure: unknown) => {
        if (cancelled) return;
        const why = failure instanceof Error ? failure.message : '';
        dispatch({
          type: FeedbackEventType.CaptureFailed,
          error: why === '' ? FEEDBACK_COPY.captureFailed : `${FEEDBACK_COPY.captureFailed} ${why}`,
        });
      });
    return () => {
      cancelled = true;
      candidate.current = null;
    };
  }, [pending]);

  const close = useCallback(() => dispatch({ type: FeedbackEventType.Close }), []);
  const discard = useCallback(() => {
    elements.current.clear();
    dispatch({ type: FeedbackEventType.Discard });
  }, []);
  const isOpen = step !== FeedbackStep.Closed;
  // Closed: focus goes back to what opened the panel, once the page can take it.
  useEffect(() => {
    if (!isOpen) return;
    return () => {
      opener.current?.focus();
      if (document.activeElement !== opener.current) document.querySelector<HTMLElement>(PHONE_MENU_SELECTOR)?.focus();
    };
  }, [isOpen]);
  const toggle = useCallback(() => {
    if (isOpen) {
      close();
      return;
    }
    opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    dispatch({ type: FeedbackEventType.Open, route: currentRoute() });
  }, [close, isOpen]);

  const confirmPick = useCallback((el: Element, element: PickedElementDraft) => {
    candidate.current = el;
    dispatch({ type: FeedbackEventType.PickConfirmed, element, route: currentRoute() });
  }, []);
  const cancelPick = useCallback(() => dispatch({ type: FeedbackEventType.PickCancelled }), []);

  // The issue, built only where it is read: the review and the finish.
  const issue = useMemo(() => {
    if (step !== FeedbackStep.Review && step !== FeedbackStep.Finish) return null;
    const route = pageAttachment(state)?.route ?? state.attachments[0]?.route ?? currentRoute();
    return buildGitHubIssueUrl({
      kind: state.kind,
      stamp: state.stamp,
      title: feedbackTitle(state),
      description: state.description,
      attachments: state.attachments,
      context: contextFor(route, theme, serverVersion),
    });
  }, [serverVersion, state, step, theme]);

  const finish = useCallback(() => {
    if (issue === null) return;
    const unsavedIds: number[] = [];
    if (state.description.trim() !== '') {
      state.attachments.forEach((item, index) => {
        try {
          downloadPngBlob(item.image.blob, screenshotFilename(state.stamp, index + 1));
        } catch {
          unsavedIds.push(item.id);
        }
      });
      // Still inside the click, so the browser lets the tab open.
      window.open(issue.url, '_blank', 'noopener,noreferrer');
    }
    dispatch({
      type: FeedbackEventType.Finished,
      finish: { url: issue.url, truncated: issue.truncated, unsavedIds },
    });
  }, [issue, state.attachments, state.description, state.stamp]);

  const control = useMemo<FeedbackControl | null>(
    () => (enabled ? { open: isOpen, toggle } : null),
    [enabled, isOpen, toggle],
  );

  return (
    <FeedbackControlContext.Provider value={control}>
      {children}
      {visible && (
        <FeedbackPanel
          state={state}
          issue={issue}
          dispatch={dispatch}
          route={currentRoute}
          onClose={close}
          onDiscard={discard}
          onFinish={finish}
        />
      )}
      <ElementPickerOverlay
        active={enabled && step === FeedbackStep.Picking}
        adapter={pickerAdapter}
        onConfirm={confirmPick}
        onCancel={cancelPick}
      />
    </FeedbackControlContext.Provider>
  );
}
