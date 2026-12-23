import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import YAML from 'yaml';
import { createInitialFeedbackState, feedbackReducer, feedbackTitle } from './stateMachine';
import {
  CaptureKind,
  FeedbackEventType as Type,
  MaskMode,
  PendingCaptureKind,
  type CaptureArtifact,
  type FeedbackAttachment,
  type FeedbackEvent,
  type FeedbackState,
} from './types';

type Step = string | Record<string, unknown>;
interface Case {
  readonly name: string;
  readonly events: Step[];
  readonly expect: Record<string, unknown>;
}
const fixture = YAML.parse(
  readFileSync(resolve(process.cwd(), 'src/lib/feedback/testdata/state_machine_cases.yaml'), 'utf8'),
) as { requiredNames: string[]; cases: Case[] };

const ROUTE = '/projects';

/** The screenshot the pending capture asked for. */
function shot(state: FeedbackState, kind: CaptureKind): CaptureArtifact {
  return {
    id: 1,
    kind,
    elementId: null,
    blob: new Blob(['png']),
    width: 1,
    height: 1,
    maskMode: state.pending?.maskMode ?? MaskMode.Masked,
  };
}

function eventFor(step: Step, state: FeedbackState): FeedbackEvent {
  const [verb, value] = typeof step === 'string' ? [step, undefined] : Object.entries(step)[0];
  switch (verb) {
    case 'open': return { type: Type.Open, route: ROUTE };
    case 'close': return { type: Type.Close };
    case 'discard': return { type: Type.Discard };
    case 'describe': return { type: Type.ChangeDescription, description: value as string };
    case 'title': return { type: Type.ChangeTitle, title: value as string };
    case 'note': {
      const [id, note] = value as [number, string];
      return { type: Type.ChangeNote, id, note };
    }
    case 'retake': return { type: Type.CapturePage, route: ROUTE };
    case 'pick': return { type: Type.StartPicking, replacingId: null };
    case 'again': return { type: Type.StartPicking, replacingId: value as number };
    case 'cancel': return { type: Type.PickCancelled };
    case 'confirm':
      return {
        type: Type.PickConfirmed,
        route: ROUTE,
        element: { selector: '#x', label: 'x', name: value as string, section: '', textSnippet: '', box: { top: 0, left: 0, width: 1, height: 1 } },
      };
    case 'page': return { type: Type.CaptureSucceeded, image: shot(state, CaptureKind.Page) };
    case 'element': return { type: Type.CaptureSucceeded, image: shot(state, CaptureKind.Element) };
    case 'fail': return { type: Type.CaptureFailed, error: 'no canvas' };
    case 'remove': return { type: Type.RemoveAttachment, id: value as number };
    case 'show': return { type: Type.SetMaskMode, id: value as number, maskMode: MaskMode.Unmasked, route: ROUTE };
    case 'review': return { type: Type.Review };
    case 'finish': return { type: Type.Finished, finish: { url: 'https://example.test/', truncated: false, unsavedIds: [] } };
    case 'back': return { type: Type.BackToReview };
    default: throw new Error(`unknown event ${String(verb)}`);
  }
}

function told(item: FeedbackAttachment): string {
  return [item.id, item.element?.name ?? 'page', item.image.maskMode.wire, item.note].join(' ').trim();
}

/** What a case may ask about a state. An unknown key fails. */
const READ: Record<string, (state: FeedbackState) => unknown> = {
  step: (state) => state.step,
  description: (state) => state.description,
  descriptionMissing: (state) => state.descriptionMissing,
  captureError: (state) => state.captureError,
  title: feedbackTitle,
  titleLength: (state) => Array.from(feedbackTitle(state)).length,
  shots: (state) => state.attachments.map(told),
  onOpen: (state) => state.attachments[0].onOpen,
  pending: ({ pending }) =>
    pending === null
      ? null
      : `${pending.kind === PendingCaptureKind.Page ? 'page' : 'element'} ${pending.maskMode.wire}`,
};

describe('feedback state machine', () => {
  it('retains the named cases', () => {
    expect(fixture.cases.map((row) => row.name)).toEqual(fixture.requiredNames);
  });
  it.each(fixture.cases)('$name', (row) => {
    const state = row.events.reduce<FeedbackState>(
      (current, step) => feedbackReducer(current, eventFor(step, current)),
      createInitialFeedbackState(),
    );
    const actual = Object.fromEntries(
      Object.keys(row.expect).map((key) => {
        if (!(key in READ)) throw new Error(`unknown expectation ${key}`);
        return [key, READ[key](state)];
      }),
    );
    expect(actual).toEqual(row.expect);
  });
});
