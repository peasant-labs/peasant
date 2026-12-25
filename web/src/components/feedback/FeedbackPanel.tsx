'use client';

import { useEffect, useLayoutEffect, useRef, useState, type Dispatch, type KeyboardEvent, type ReactElement, type ReactNode } from 'react';
import { AlertTriangle, ArrowLeft, ArrowRight, Copy, Crosshair, Download, ExternalLink, Eye, EyeOff, RotateCcw, Trash2, X } from 'lucide-react';
import { Button, Input, Segmented, Spinner, Textarea } from '@/lib/ft-ui';
import { copyPngToClipboard, downloadPngBlob } from '@/lib/feedback/capture';
import { FEEDBACK_COPY as COPY, screenshotLabel } from '@/lib/feedback/copy';
import { FEEDBACK_REPOSITORY, reportStamp, screenshotFilename, type IssueUrlResult } from '@/lib/feedback/issueUrl';
import { canPickElement, feedbackTitle, pageAttachment } from '@/lib/feedback/stateMachine';
import {
  ALL_FEEDBACK_KINDS,
  FeedbackEventType,
  FeedbackStep,
  MAX_NOTE_LENGTH,
  MAX_PICKED_ELEMENTS,
  MAX_TITLE_LENGTH,
  MaskMode,
  type ClipboardOutcome,
  type FeedbackAttachment,
  type FeedbackEvent,
  type FeedbackState,
} from '@/lib/feedback/types';
import './feedback-panel.css';

export interface FeedbackPanelProps {
  readonly state: FeedbackState;
  /** The issue as it would be opened now. Null while the report is still being written. */
  readonly issue: IssueUrlResult | null;
  readonly dispatch: Dispatch<FeedbackEvent>;
  /** The page the person is on now. */
  readonly route: () => string;
  readonly onClose: () => void;
  readonly onDiscard: () => void;
  readonly onFinish: () => void;
}

type ViewProps = Omit<FeedbackPanelProps, 'onClose'>;

function Screenshot({ item, imageNumber }: { item: FeedbackAttachment; imageNumber: number }) {
  const { blob } = item.image;
  const [drawn, setDrawn] = useState<{ readonly blob: Blob; readonly url: string } | null>(null);
  // Before the browser paints, so changing the picture shows no gap.
  useLayoutEffect(() => {
    const url = URL.createObjectURL(blob);
    setDrawn({ blob, url });
    return () => URL.revokeObjectURL(url);
  }, [blob]);
  // The address of another blob is already released, and its picture is not what the label says.
  if (drawn?.blob !== blob) return <span className="fbp-shot" />;
  return (
    <img className="fbp-shot" src={drawn.url} alt={`${screenshotLabel(imageNumber)}: ${nameOf(item)}, ${item.image.maskMode === MaskMode.Masked ? COPY.hidden : COPY.shown}`} />
  );
}

function nameOf(item: FeedbackAttachment): string {
  return item.element === null ? COPY.wholePage : item.element.name;
}

/** A page's address, short enough to read: its long ids keep only their start. */
function shortRoute(route: string): string {
  if (route === '/') return COPY.home;
  return route.replace(/[0-9a-f][0-9a-f-]{15,}/gi, (id) => `${id.slice(0, 8)}…`);
}

/** One screenshot: what it shows, whether transcripts are in it, and a note. */
function Attachment({ item, imageNumber, busy, focusNote, dispatch, route, onRemoved }: {
  item: FeedbackAttachment;
  imageNumber: number;
  busy: boolean;
  focusNote: boolean;
  dispatch: Dispatch<FeedbackEvent>;
  route: () => string;
  onRemoved: () => void;
}) {
  const [asking, setAsking] = useState(false);
  const note = useRef<HTMLTextAreaElement | null>(null);
  useEffect(() => {
    if (focusNote) note.current?.focus();
  }, [focusNote]);
  // A control that goes away or is switched off takes the focus with it, so each hands it on.
  const name = useRef<HTMLElement>(null);
  const showButton = useRef<HTMLButtonElement>(null);
  const question = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    if (asking) question.current?.querySelector('button')?.focus();
  }, [asking]);
  const keepHidden = () => {
    setAsking(false);
    showButton.current?.focus();
  };
  const { id, element, image } = item;
  const hidden = image.maskMode === MaskMode.Masked;
  const setMask = (maskMode: MaskMode) => {
    setAsking(false);
    name.current?.focus();
    dispatch({ type: FeedbackEventType.SetMaskMode, id, maskMode, route: route() });
  };
  const again = element === null
    ? { label: COPY.retake, icon: RotateCcw, run: () => {
      name.current?.focus();
      dispatch({ type: FeedbackEventType.CapturePage, route: route() });
    } }
    : { label: COPY.pickAgain, icon: Crosshair, run: () => dispatch({ type: FeedbackEventType.StartPicking, replacingId: id }) };
  const about = `${screenshotLabel(imageNumber)}, ${nameOf(item)}`;
  return (
    <li className="fbp-item">
      <div className="fbp-item-body">
        <Screenshot item={item} imageNumber={imageNumber} />
        <div className="fbp-item-text">
          <strong ref={name} tabIndex={-1} className="fbp-item-name">{nameOf(item)}</strong>
          <span className="fbp-quiet">
            {element !== null ? COPY.closeUp : shortRoute(item.route)}
          </span>
          {item.onOpen && <span className="fbp-quiet">{COPY.takenOnOpen}</span>}
          <span className="fbp-mask">
            {hidden ? <EyeOff aria-hidden="true" /> : <Eye aria-hidden="true" />}
            <span>{hidden ? COPY.hidden : COPY.shown}</span>
            <button
              ref={showButton}
              type="button"
              className="fbp-link"
              disabled={busy}
              aria-label={`${hidden ? COPY.confirmShow : COPY.hide}: ${about}`}
              onClick={() => (hidden ? setAsking(true) : setMask(MaskMode.Masked))}
            >
              {hidden ? COPY.show : COPY.hide}
            </button>
          </span>
          <span className="fbp-actions">
            <Button variant="ghost" size="sm" icon={again.icon} disabled={busy} onClick={again.run} aria-label={`${again.label}: ${about}`}>
              {again.label}
            </Button>
            <Button variant="ghost" size="sm" icon={Trash2} disabled={busy} onClick={() => { dispatch({ type: FeedbackEventType.RemoveAttachment, id }); onRemoved(); }} aria-label={`${COPY.remove}: ${about}`}>
              {COPY.remove}
            </Button>
          </span>
        </div>
      </div>
      {asking && hidden && (
        <div
          className="fbp-notice"
          role="alert"
          onKeyDown={(event) => {
            if (event.key !== 'Escape') return;
            // Answers this question only: the panel stays.
            event.stopPropagation();
            keepHidden();
          }}
        >
          <AlertTriangle aria-hidden="true" />
          <div>
            <p>{COPY.showWarning}</p>
            <span ref={question} className="fbp-actions">
              <Button variant="secondary" size="sm" onClick={keepHidden}>{COPY.keepHidden}</Button>
              <Button variant="ghost" size="sm" onClick={() => setMask(MaskMode.Unmasked)}>{COPY.confirmShow}</Button>
            </span>
          </div>
        </div>
      )}
      <textarea
        ref={note}
        className="fbp-note"
        rows={1}
        maxLength={MAX_NOTE_LENGTH}
        value={item.note}
        placeholder={COPY.notePlaceholder}
        aria-label={`${COPY.noteLabel} ${about}`}
        onChange={(event) => dispatch({ type: FeedbackEventType.ChangeNote, id, note: event.target.value })}
      />
    </li>
  );
}

function Description({ state, dispatch, autoFocus = false }: { state: FeedbackState; dispatch: Dispatch<FeedbackEvent>; autoFocus?: boolean }) {
  const field = useRef<HTMLDivElement>(null);
  const { descriptionMissing } = state;
  useEffect(() => {
    if (autoFocus || descriptionMissing) field.current?.querySelector('textarea')?.focus();
  }, [autoFocus, descriptionMissing]);
  return (
    <div ref={field}>
      <Textarea
        label={state.kind.question}
        rows={4}
        value={state.description}
        error={descriptionMissing ? COPY.descriptionMissing : undefined}
        onChange={(event) => dispatch({ type: FeedbackEventType.ChangeDescription, description: event.target.value })}
      />
    </div>
  );
}

function Compose({ state, dispatch, route, onDiscard }: ViewProps) {
  const busy = state.pending !== null;
  const { attachments } = state;
  // Only as the panel opens: removing the last screenshot must not move someone to the text.
  const [startsEmpty] = useState(attachments.length === 0);
  // A screenshot of an element just picked: its note is what comes next.
  const known = useRef(attachments);
  const added = attachments.length > known.current.length ? attachments[attachments.length - 1] : undefined;
  useEffect(() => {
    known.current = attachments;
  }, [attachments]);
  const pickable = canPickElement(state);
  const list = useRef<HTMLSpanElement>(null);
  const toList = () => list.current?.focus();
  const picked = attachments.filter((item) => item.element !== null).length;
  return (
    <Frame
      start={<Button variant="ghost" onClick={onDiscard}>{COPY.cancel}</Button>}
      end={
        <Button variant="primary" iconRight={ArrowRight} disabled={busy} onClick={() => dispatch({ type: FeedbackEventType.Review, stamp: reportStamp() })}>
          {COPY.review}
        </Button>
      }
    >
      <div className="fbp-field">
        <span className="label">{COPY.kind}</span>
        <Segmented
          label={COPY.kind}
          options={ALL_FEEDBACK_KINDS.map((kind) => ({ value: kind.wire, label: kind.label }))}
          value={state.kind.wire}
          onChange={(wire) => {
            const kind = ALL_FEEDBACK_KINDS.find((candidate) => candidate.wire === wire);
            if (kind !== undefined) dispatch({ type: FeedbackEventType.ChangeKind, kind });
          }}
        />
      </div>
      <Description state={state} dispatch={dispatch} autoFocus={startsEmpty} />
      <div className="fbp-field">
        <span ref={list} tabIndex={-1} className="label">{COPY.attached} <span className="tnum">{attachments.length}</span></span>
        {state.captureError !== null && (
          <div className="fbp-notice is-err" role="alert"><AlertTriangle aria-hidden="true" /><p>{state.captureError}</p></div>
        )}
        <ul className="fbp-items">
          {attachments.map((item, index) => (
            <Attachment
              key={item.id}
              item={item}
              imageNumber={index + 1}
              busy={busy}
              focusNote={item === added && item.element !== null}
              dispatch={dispatch}
              route={route}
              onRemoved={toList}
            />
          ))}
        </ul>
        {busy && <p className="fbp-taking"><Spinner /> {COPY.taking}</p>}
        {!busy && pageAttachment(state) === undefined && (
          <Button variant="secondary" className="fbp-wide" onClick={() => { toList(); dispatch({ type: FeedbackEventType.CapturePage, route: route() }); }}>
            {COPY.attachPage}
          </Button>
        )}
        <Button
          variant="secondary"
          className="fbp-wide"
          icon={Crosshair}
          disabled={!pickable}
          onClick={() => dispatch({ type: FeedbackEventType.StartPicking, replacingId: null })}
        >
          {picked === 0 ? COPY.pick : COPY.pickAnother}
        </Button>
        {(picked === 0 || picked >= MAX_PICKED_ELEMENTS) && <p className="fbp-hint">{picked === 0 ? COPY.pickHint : COPY.pickLimit}</p>}
      </div>
    </Frame>
  );
}

function CopyText({ text }: { text: string }) {
  // What was last tried, and with which text: an edit after a copy is not copied.
  const [last, setLast] = useState<{ readonly text: string; readonly copied: boolean } | null>(null);
  const done = last?.text === text ? last : null;
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setLast({ text, copied: true });
    } catch {
      setLast({ text, copied: false });
    }
  };
  return (
    <>
      <Button variant="secondary" size="sm" icon={Copy} onClick={() => void copy()}>
        {done?.copied ? COPY.copiedText : COPY.copyText}
      </Button>
      <p className="fbp-quiet" role="status">{done !== null && !done.copied ? COPY.copyFailed : ''}</p>
    </>
  );
}

function TooLong({ text }: { text: string }) {
  return (
    <div className="fbp-notice" role="status">
      <AlertTriangle aria-hidden="true" />
      <div><p>{COPY.tooLong}</p><CopyText text={text} /></div>
    </div>
  );
}

function Review({ state, issue, dispatch, onFinish }: ViewProps) {
  const anyShown = state.attachments.some((item) => item.image.maskMode !== MaskMode.Masked);
  return (
    <Frame
      start={<Button variant="ghost" icon={ArrowLeft} onClick={() => dispatch({ type: FeedbackEventType.BackToCompose })}>{COPY.back}</Button>}
      end={<Button variant="primary" iconRight={ExternalLink} onClick={onFinish}>{COPY.finish}</Button>}
      note={state.attachments.length === 0 ? COPY.finishHintNoScreenshots : COPY.finishHint}
    >
      <div className="fbp-target">
        <strong>{state.kind.report} · {FEEDBACK_REPOSITORY}</strong>
        <p className={anyShown ? 'is-warn' : undefined}>{COPY.public} {anyShown ? COPY.isShown : COPY.staysHidden}</p>
      </div>
      <Input
        label={COPY.title}
        maxLength={MAX_TITLE_LENGTH}
        value={feedbackTitle(state)}
        onChange={(event) => dispatch({ type: FeedbackEventType.ChangeTitle, title: event.target.value })}
      />
      <Description state={state} dispatch={dispatch} />
      <div className="fbp-field">
        <span className="label">{COPY.attached} <span className="tnum">{state.attachments.length}</span></span>
        {state.attachments.length === 0 && <p className="fbp-hint">{COPY.noScreenshots}</p>}
        <ul className="fbp-review-items">
          {state.attachments.map((item, index) => (
            <li key={item.id}>
              <Screenshot item={item} imageNumber={index + 1} />
              <p className={item.note.trim() === '' ? 'fbp-quiet' : 'fbp-review-note'}>{item.note.trim() === '' ? COPY.noNote : item.note}</p>
            </li>
          ))}
        </ul>
      </div>
      {issue !== null && (
        <details className="fbp-field fbp-added">
          <summary><span className="label">{COPY.addedByPeasant}</span> <span className="fbp-link">{COPY.addedMore}</span></summary>
          <pre className="fbp-environment" tabIndex={0}>{issue.added}</pre>
        </details>
      )}
      {issue?.truncated && <TooLong text={issue.details} />}
    </Frame>
  );
}

function Finish({ state, issue, dispatch, onDiscard }: ViewProps) {
  const [copied, setCopied] = useState<{ readonly id: number; readonly outcome: ClipboardOutcome } | null>(null);
  const { finish } = state;
  if (finish === null) return null;
  return (
    <Frame
      start={<Button variant="ghost" icon={ArrowLeft} onClick={() => dispatch({ type: FeedbackEventType.BackToReview, stamp: reportStamp() })}>{COPY.backToReview}</Button>}
      end={<Button variant="primary" onClick={onDiscard}>{COPY.done}</Button>}
    >
      <p className="fbp-prose">{COPY.finishBody}</p>
      <Button as="a" variant="secondary" className="fbp-wide" icon={ExternalLink} href={finish.url} target="_blank" rel="noopener noreferrer">
        {COPY.finishMissing}
      </Button>
      {finish.truncated && issue !== null && <TooLong text={issue.details} />}
      {state.attachments.length > 0 && (
        <div className="fbp-field">
          <p className="fbp-prose">{COPY.finishDrop}</p>
          <ul className="fbp-review-items">
            {state.attachments.map((item, index) => {
              const file = screenshotFilename(state.stamp, index + 1);
              return (
                <li key={item.id}>
                  <Screenshot item={item} imageNumber={index + 1} />
                  <span className="fbp-file">{file}</span>
                  {finish.unsavedIds.includes(item.id) && <p className="fbp-quiet">{COPY.finishUnsaved}</p>}
                  <span className="fbp-actions">
                    <Button
                      variant="ghost"
                      size="sm"
                      icon={Copy}
                      aria-label={`${COPY.copyImage}: ${file}`}
                      onClick={() => {
                        void copyPngToClipboard(item.image.blob).then((outcome) => setCopied({ id: item.id, outcome }));
                      }}
                    >
                      {COPY.copyImage}
                    </Button>
                    <Button
                      variant="ghost"
                      size="sm"
                      icon={Download}
                      aria-label={`${COPY.saveImage}: ${file}`}
                      onClick={() => downloadPngBlob(item.image.blob, file)}
                    >
                      {COPY.saveImage}
                    </Button>
                  </span>
                  <p className="fbp-quiet" role="status">{copied?.id === item.id ? copied.outcome.label : ''}</p>
                </li>
              );
            })}
          </ul>
        </div>
      )}
    </Frame>
  );
}

function Frame({ start, end, note, children }: { start: ReactNode; end: ReactNode; note?: string; children: ReactNode }) {
  return (
    <>
      <div className="fbp-body">{children}</div>
      <footer className="fbp-foot">
        {note !== undefined && <p className="fbp-hint">{note}</p>}
        <div className="fbp-foot-row">{start}{end}</div>
      </footer>
    </>
  );
}

function titleOf(step: FeedbackStep): string {
  if (step === FeedbackStep.Review) return COPY.review;
  if (step === FeedbackStep.Finish) return COPY.finish;
  return COPY.panel;
}

/**
 * The feedback panel at the right of the page. It is a region, not a dialog: the
 * page beside it stays usable. Escape closes it and keeps what was written.
 */
export function FeedbackPanel({ onClose, ...view }: FeedbackPanelProps): ReactElement {
  const { step, pending } = view.state;
  const heading = useRef<HTMLHeadingElement>(null);
  const shown = useRef(step);
  const panel = useRef<HTMLElement>(null);
  // Back from picking, or opened again: focus comes to the panel unless a field in it asked first.
  useEffect(() => {
    if (!panel.current?.contains(document.activeElement)) heading.current?.focus();
  }, []);
  useEffect(() => {
    if (shown.current === step) return;
    shown.current = step;
    heading.current?.focus();
  }, [step]);
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key !== 'Escape' || event.defaultPrevented) return;
    event.stopPropagation();
    onClose();
  };
  return (
    <aside ref={panel} className="fbp" data-feedback-widget="" aria-label={COPY.panel} onKeyDown={onKeyDown}>
      <header className="fbp-head">
        <h2 ref={heading} tabIndex={-1}>{titleOf(step)}</h2>
        <Button variant="ghost" className="btn-icon" icon={X} aria-label={COPY.close} onClick={onClose} />
      </header>
      {/* Mounted with the panel, so a screen reader hears it change. */}
      <p className="fbw-sr-only" role="status">{pending === null ? '' : COPY.taking}</p>
      {step === FeedbackStep.Review ? <Review {...view} /> : step === FeedbackStep.Finish ? <Finish {...view} /> : <Compose {...view} />}
    </aside>
  );
}
