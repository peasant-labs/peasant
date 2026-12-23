/**
 * Closed sets and shared contracts for the in-app feedback widget.
 *
 * The widget is client-only: nothing here is a schema surface. Members that a
 * surface shows or that leave the app (a template name, a query-parameter id)
 * are `ClosedValue`s from `@peasant-labs/fairtrade/closed-value`, so a caller
 * compares the member itself and never writes the literal twice. `ALL_*` is the
 * single list tests and pickers walk; the `Missing*` checks fail to compile when
 * a member is added without it.
 *
 * `FeedbackStep`, `FeedbackEventType`, and `PendingCaptureKind` are plain literal
 * discriminants: they drive narrowing and are never shown or sent.
 *
 * `Theme` is imported type-only from the host app (`@/lib/theme`); when the
 * widget moves to fairtrade, replace that import with fairtrade's theme set.
 */

import { closed } from '@peasant-labs/fairtrade/closed-value';
import type { Theme } from '@/lib/theme';

export const MAX_PICKED_ELEMENTS = 5;

/** Limits on what a person writes, so an issue link stays short enough for GitHub to open. */
export const MAX_TITLE_LENGTH = 120;
export const MAX_NOTE_LENGTH = 500;

// -- Closed sets -------------------------------------------------------------

/**
 * What the user is filing. `template` is the issue-form file in
 * `.github/ISSUE_TEMPLATE/`, `question` asks for the description, and `report`
 * names the issue on the review screen.
 */
export const FeedbackKind = Object.freeze({
  Problem: closed('problem', 'problem', {
    template: 'in-app-problem.yml',
    question: 'what happened?',
    report: 'new problem report',
  }),
  Feature: closed('feature', 'idea', {
    template: 'in-app-feature.yml',
    question: 'what is your idea?',
    report: 'new idea',
  }),
} as const);
export type FeedbackKind = (typeof FeedbackKind)[keyof typeof FeedbackKind];
export const ALL_FEEDBACK_KINDS = Object.freeze([FeedbackKind.Problem, FeedbackKind.Feature] as const);
type MissingFeedbackKind = Exclude<FeedbackKind, (typeof ALL_FEEDBACK_KINDS)[number]>;
const _allFeedbackKinds: MissingFeedbackKind extends never ? true : never = true;

export const CaptureKind = Object.freeze({
  Element: closed('element', 'picked element'),
  Page: closed('page', 'whole page'),
} as const);
export type CaptureKind = (typeof CaptureKind)[keyof typeof CaptureKind];
export const ALL_CAPTURE_KINDS = Object.freeze([CaptureKind.Element, CaptureKind.Page] as const);
type MissingCaptureKind = Exclude<CaptureKind, (typeof ALL_CAPTURE_KINDS)[number]>;
const _allCaptureKinds: MissingCaptureKind extends never ? true : never = true;

/** Whether transcript content is painted over in a capture. Sensitive inputs are masked in both modes. */
export const MaskMode = Object.freeze({
  Masked: closed('masked', 'transcript masked'),
  Unmasked: closed('unmasked', 'transcript visible'),
} as const);
export type MaskMode = (typeof MaskMode)[keyof typeof MaskMode];
export const ALL_MASK_MODES = Object.freeze([MaskMode.Masked, MaskMode.Unmasked] as const);
type MissingMaskMode = Exclude<MaskMode, (typeof ALL_MASK_MODES)[number]>;
const _allMaskModes: MissingMaskMode extends never ? true : never = true;

export const MaskCategory = Object.freeze({
  TranscriptContent: closed('transcript-content', 'transcript content'),
  SensitiveInputs: closed('sensitive-inputs', 'sensitive inputs'),
} as const);
export type MaskCategory = (typeof MaskCategory)[keyof typeof MaskCategory];
export const ALL_MASK_CATEGORIES = Object.freeze([MaskCategory.TranscriptContent, MaskCategory.SensitiveInputs] as const);
type MissingMaskCategory = Exclude<MaskCategory, (typeof ALL_MASK_CATEGORIES)[number]>;
const _allMaskCategories: MissingMaskCategory extends never ? true : never = true;

/** What happened when the user copied a screenshot. */
export const ClipboardOutcome = Object.freeze({
  Copied: closed('copied', 'image copied; paste it into the issue'),
  Downloaded: closed('downloaded', 'image downloaded; drop it into the issue'),
  Failed: closed('failed', 'the image could not be copied or downloaded'),
} as const);
export type ClipboardOutcome = (typeof ClipboardOutcome)[keyof typeof ClipboardOutcome];
export const ALL_CLIPBOARD_OUTCOMES = Object.freeze([
  ClipboardOutcome.Copied,
  ClipboardOutcome.Downloaded,
  ClipboardOutcome.Failed,
] as const);
type MissingClipboardOutcome = Exclude<ClipboardOutcome, (typeof ALL_CLIPBOARD_OUTCOMES)[number]>;
const _allClipboardOutcomes: MissingClipboardOutcome extends never ? true : never = true;

/** Keyboard moves in the element picker. */
export const PickerDirection = Object.freeze({
  Parent: closed('parent', 'parent'),
  Child: closed('child', 'first child'),
  PrevSibling: closed('prev-sibling', 'previous sibling'),
  NextSibling: closed('next-sibling', 'next sibling'),
  NextLandmark: closed('next-landmark', 'next landmark'),
  PrevLandmark: closed('prev-landmark', 'previous landmark'),
} as const);
export type PickerDirection = (typeof PickerDirection)[keyof typeof PickerDirection];
export const ALL_PICKER_DIRECTIONS = Object.freeze([
  PickerDirection.Parent,
  PickerDirection.Child,
  PickerDirection.PrevSibling,
  PickerDirection.NextSibling,
  PickerDirection.NextLandmark,
  PickerDirection.PrevLandmark,
] as const);
type MissingPickerDirection = Exclude<PickerDirection, (typeof ALL_PICKER_DIRECTIONS)[number]>;
const _allPickerDirections: MissingPickerDirection extends never ? true : never = true;

/** Issue-form field ids. `wire` is both the YAML `id` and the prefill query-parameter name. */
export const IssueFormFieldId = Object.freeze({
  Details: closed('details', 'Details'),
  Screenshots: closed('screenshots', 'Screenshots'),
  Environment: closed('environment', 'System Information'),
} as const);
export type IssueFormFieldId = (typeof IssueFormFieldId)[keyof typeof IssueFormFieldId];
export const ALL_ISSUE_FORM_FIELD_IDS = Object.freeze([
  IssueFormFieldId.Details,
  IssueFormFieldId.Screenshots,
  IssueFormFieldId.Environment,
] as const);
type MissingIssueFormFieldId = Exclude<IssueFormFieldId, (typeof ALL_ISSUE_FORM_FIELD_IDS)[number]>;
const _allIssueFormFieldIds: MissingIssueFormFieldId extends never ? true : never = true;

// -- Reducer discriminants (internal; never shown or sent) -------------------

export const FeedbackStep = {
  Closed: 'closed',
  Compose: 'compose',
  Picking: 'picking',
  Review: 'review',
  Finish: 'finish',
} as const;
export type FeedbackStep = (typeof FeedbackStep)[keyof typeof FeedbackStep];

export const PendingCaptureKind = {
  Element: 'element',
  Page: 'page',
} as const;
export type PendingCaptureKind = (typeof PendingCaptureKind)[keyof typeof PendingCaptureKind];

/** The one screenshot being taken. The panel stays open, over the page, until it is done. */
export type PendingCapture =
  | { readonly kind: typeof PendingCaptureKind.Page; readonly route: string; readonly onOpen: boolean; readonly maskMode: MaskMode }
  | { readonly kind: typeof PendingCaptureKind.Element; readonly element: PickedElementInfo; readonly route: string; readonly maskMode: MaskMode };

export const FeedbackEventType = {
  Open: 'open',
  Close: 'close',
  Discard: 'discard',
  ChangeKind: 'change_kind',
  ChangeDescription: 'change_description',
  ChangeTitle: 'change_title',
  ChangeNote: 'change_note',
  CapturePage: 'capture_page',
  StartPicking: 'start_picking',
  PickConfirmed: 'pick_confirmed',
  PickCancelled: 'pick_cancelled',
  CaptureSucceeded: 'capture_succeeded',
  CaptureFailed: 'capture_failed',
  RemoveAttachment: 'remove_attachment',
  SetMaskMode: 'set_mask_mode',
  Review: 'review',
  BackToCompose: 'back_to_compose',
  Finished: 'finished',
  BackToReview: 'back_to_review',
} as const;
export type FeedbackEventType = (typeof FeedbackEventType)[keyof typeof FeedbackEventType];

// -- Records -----------------------------------------------------------------

export interface ViewportSize {
  readonly width: number;
  readonly height: number;
}

export interface ElementBox {
  readonly top: number;
  readonly left: number;
  readonly width: number;
  readonly height: number;
}

/** The dev annotate overlay's target shape; kept so that overlay keeps working unchanged. */
export interface LegacyDomTarget {
  readonly selector: string;
  readonly label: string;
  readonly section: string;
  readonly snippet: string;
}

export interface PickedElementInfo {
  readonly id: number;
  readonly selector: string;
  readonly label: string;
  /** What a person would call it: "button: save", "error message". */
  readonly name: string;
  readonly section: string;
  /** Plain text, at most 120 chars; `[masked transcript content]` inside masked regions. */
  readonly textSnippet: string;
  readonly box: ElementBox;
}

export type PickedElementDraft = Omit<PickedElementInfo, 'id'>;

/** Supported display themes for feedback context and capture fallbacks. */
export type FeedbackTheme = Theme;

/** Auto-attached context. The user sees every field before anything leaves the app. */
export interface FeedbackContextInfo {
  /** `location.pathname` only; never the query string. */
  readonly route: string;
  readonly viewport: ViewportSize;
  /** The rendered theme, as `data-theme` reports it. Display only. */
  readonly theme: FeedbackTheme;
  /** The peasant binary version, or `unknown` before the server reports one. */
  readonly appVersion: string;
  readonly userAgent: string;
}

export interface CaptureArtifact {
  readonly id: number;
  readonly kind: CaptureKind;
  /** Linked `PickedElementInfo.id` for element captures; `null` for page captures. */
  readonly elementId: number | null;
  readonly blob: Blob;
  readonly width: number;
  readonly height: number;
  readonly maskMode: MaskMode;
}

/**
 * One screenshot the person attached: the page, or one element of it. There is
 * at most one of the page, always first. Each hides transcripts until the person
 * shows them in that one.
 */
export interface FeedbackAttachment {
  readonly id: number;
  /** The element in the screenshot, or null when it is the whole page. */
  readonly element: PickedElementInfo | null;
  readonly image: CaptureArtifact;
  /** The page it was taken on: `location.pathname` only. */
  readonly route: string;
  /** Whether opening the panel took it, rather than the person. */
  readonly onOpen: boolean;
  readonly note: string;
}

export interface IssueDraftInput {
  readonly kind: FeedbackKind;
  /** Names this report's screenshots (`reportStamp`). */
  readonly stamp: string;
  readonly title: string;
  readonly description: string;
  readonly attachments: readonly Pick<FeedbackAttachment, 'element' | 'route' | 'note'>[];
  readonly context: FeedbackContextInfo;
}

/** What finishing did on this computer. It says nothing about GitHub, which peasant cannot see. */
export interface FeedbackFinish {
  readonly url: string;
  /** Whether the text was too long for a link and its end was left out. */
  readonly truncated: boolean;
  /** Attachments whose screenshot could not be handed to the browser to save. */
  readonly unsavedIds: readonly number[];
}

export interface FeedbackState {
  readonly step: FeedbackStep;
  readonly kind: FeedbackKind;
  readonly description: string;
  /** Set once the person tried to review with nothing written, until they write. */
  readonly descriptionMissing: boolean;
  /** Names the screenshots of the report under review. A new one each time it is put together. */
  readonly stamp: string;
  /** The title the person typed, or null while it follows the description. */
  readonly title: string | null;
  readonly attachments: readonly FeedbackAttachment[];
  readonly nextId: number;
  readonly pending: PendingCapture | null;
  /** The attachment whose element is being picked again, or null for a new one. */
  readonly replacingId: number | null;
  readonly captureError: string | null;
  readonly finish: FeedbackFinish | null;
}

export type FeedbackEvent =
  | { readonly type: typeof FeedbackEventType.Open; readonly route: string }
  | { readonly type: typeof FeedbackEventType.Close }
  | { readonly type: typeof FeedbackEventType.Discard }
  | { readonly type: typeof FeedbackEventType.ChangeKind; readonly kind: FeedbackKind }
  | { readonly type: typeof FeedbackEventType.ChangeDescription; readonly description: string }
  | { readonly type: typeof FeedbackEventType.ChangeTitle; readonly title: string }
  | { readonly type: typeof FeedbackEventType.ChangeNote; readonly id: number; readonly note: string }
  | { readonly type: typeof FeedbackEventType.CapturePage; readonly route: string }
  | { readonly type: typeof FeedbackEventType.StartPicking; readonly replacingId: number | null }
  | { readonly type: typeof FeedbackEventType.PickConfirmed; readonly element: PickedElementDraft; readonly route: string }
  | { readonly type: typeof FeedbackEventType.PickCancelled }
  | { readonly type: typeof FeedbackEventType.CaptureSucceeded; readonly image: CaptureArtifact }
  | { readonly type: typeof FeedbackEventType.CaptureFailed; readonly error: string }
  | { readonly type: typeof FeedbackEventType.RemoveAttachment; readonly id: number }
  | { readonly type: typeof FeedbackEventType.SetMaskMode; readonly id: number; readonly maskMode: MaskMode; readonly route: string }
  | { readonly type: typeof FeedbackEventType.Review; readonly stamp: string }
  | { readonly type: typeof FeedbackEventType.BackToCompose }
  | { readonly type: typeof FeedbackEventType.Finished; readonly finish: FeedbackFinish }
  | { readonly type: typeof FeedbackEventType.BackToReview; readonly stamp: string };

// -- Ports -------------------------------------------------------------------

/** DOM knowledge the picker overlay needs, injected so the overlay stays host-neutral. */
export interface ElementPickerAdapter {
  isIgnoredElement(el: Element): boolean;
  isTooLargeRect(rect: ViewportSize, viewport: ViewportSize): boolean;
  /** What a person would call the element, shown beside it while picking. */
  nameFor(el: Element): string;
  sectionOf(el: Element): string;
  describe(el: Element): PickedElementDraft;
  step(current: Element | null, direction: PickerDirection, doc?: Document): Element | null;
}

export interface CaptureElementTarget {
  readonly id: number;
  readonly el: Element;
}

export interface CaptureRequest {
  readonly elements: readonly CaptureElementTarget[];
  readonly capturePage: boolean;
  readonly maskMode: MaskMode;
  readonly nextCaptureId?: number;
}

export interface CaptureBatchResult {
  readonly captures: readonly CaptureArtifact[];
  readonly errors: readonly string[];
}

// Keep the const bindings referenced so a reviewer can see the type tests are
// deliberate compile-time assertions rather than dead declarations.
void _allFeedbackKinds;
void _allCaptureKinds;
void _allMaskModes;
void _allMaskCategories;
void _allClipboardOutcomes;
void _allPickerDirections;
void _allIssueFormFieldIds;
