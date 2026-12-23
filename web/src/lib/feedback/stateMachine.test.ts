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
const CASES_PATH = 'src/lib/feedback/testdata/state_machine_cases.yaml';
const fixture = YAML.parse(readFileSync(resolve(process.cwd(), CASES_PATH), 'utf8')) as { requiredNames: string[]; cases: Case[] };

const ROUTE = '/projects';
const STAMP = '20261223-143205';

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

/** The verbs a case may play. An unknown one fails. */
const PLAY: Record<string, (value: never, state: FeedbackState) => FeedbackEvent> = {
  open: () => ({ type: Type.Open, route: ROUTE }),
  close: () => ({ type: Type.Close }),
  discard: () => ({ type: Type.Discard }),
  describe: (description: string) => ({ type: Type.ChangeDescription, description }),
  title: (title: string) => ({ type: Type.ChangeTitle, title }),
  note: ([id, note]: [number, string]) => ({ type: Type.ChangeNote, id, note }),
  retake: () => ({ type: Type.CapturePage, route: ROUTE }),
  pick: () => ({ type: Type.StartPicking, replacingId: null }),
  again: (replacingId: number) => ({ type: Type.StartPicking, replacingId }),
  cancel: () => ({ type: Type.PickCancelled }),
  confirm: (name: string) => ({
    type: Type.PickConfirmed,
    route: ROUTE,
    element: { selector: '#x', label: 'x', name, section: '', textSnippet: '', box: { top: 0, left: 0, width: 1, height: 1 } },
  }),
  page: (_value, state) => ({ type: Type.CaptureSucceeded, image: shot(state, CaptureKind.Page) }),
  element: (_value, state) => ({ type: Type.CaptureSucceeded, image: shot(state, CaptureKind.Element) }),
  fail: () => ({ type: Type.CaptureFailed, error: 'no canvas' }),
  remove: (id: number) => ({ type: Type.RemoveAttachment, id }),
  show: (id: number) => ({ type: Type.SetMaskMode, id, maskMode: MaskMode.Unmasked, route: ROUTE }),
  showElsewhere: (id: number) => ({ type: Type.SetMaskMode, id, maskMode: MaskMode.Unmasked, route: '/elsewhere' }),
  review: () => ({ type: Type.Review, stamp: STAMP }),
  finish: () => ({ type: Type.Finished, finish: { url: 'https://example.test/', truncated: false, unsavedIds: [] } }),
  back: () => ({ type: Type.BackToReview, stamp: STAMP }),
};

function eventFor(step: Step, state: FeedbackState): FeedbackEvent {
  const [verb, value] = typeof step === 'string' ? [step, undefined] : Object.entries(step)[0];
  if (!(verb in PLAY)) throw new Error(`unknown event ${verb}`);
  return PLAY[verb](value as never, state);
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
