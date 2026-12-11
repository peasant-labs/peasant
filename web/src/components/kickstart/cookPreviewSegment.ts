import { adaptTranscript, type AdaptTranscriptOptions } from '@peasant-labs/fairtrade/ui';
import type { SessionDetailPayload, TurnDetail } from '@/types/messages';

export type PreviewTurnWire = TurnDetail & {
  truncated: boolean;
  byteLength: number;
  displayNumber?: string;
};

export type PreviewSegmentWire = {
  index: number;
  revision: string;
  firstTurn: number;
  lastTurn: number;
  byteLength: number;
  hasOlder: boolean;
  hasNewer: boolean;
  turns: PreviewTurnWire[];
};

export type CookedPreviewSegment = {
  index: number;
  revision: string;
  firstTurn: number;
  lastTurn: number;
  byteLength: number;
  hasOlder: boolean;
  hasNewer: boolean;
  turns: Array<
    ReturnType<typeof adaptTranscript>['turns'][number] & {
      segmentIndex: number;
      truncated?: boolean;
      byteLength?: number;
    }
  >;
};

type CookableDetail = SessionDetailPayload & {
  title?: string;
  medians?: unknown;
  revision?: string;
  teammate?: unknown;
  relationshipNavigation?: AdaptTranscriptOptions['relationshipNavigation'];
  gitContext?: unknown;
};

/**
 * Cook one kickstart source-preview segment's wire turns through Fairtrade's
 * `adaptTranscript` while stripping read-only/partition fields so partial
 * segments are accepted cleanly.
 */
export function cookSegment(
  detail: CookableDetail,
  segment: PreviewSegmentWire,
  options: AdaptTranscriptOptions = {},
): CookedPreviewSegment {
  const {
    turns: _frameTurns,
    relationships: _relationships,
    earlierHistory: _earlierHistory,
    nativeMetadata: _nativeMetadata,
    title: _title,
    medians: _medians,
    revision: _revision,
    teammate: _teammate,
    relationshipNavigation: _navigation,
    gitContext: _gitContext,
    ...session
  } = detail;
  const adapted = adaptTranscript(
    { ...session, turns: segment.turns },
    undefined,
    undefined,
    options,
  );
  const facts = new Map(segment.turns.map((turn) => [turn.index, turn]));
  return {
    index: segment.index,
    revision: segment.revision,
    firstTurn: segment.firstTurn,
    lastTurn: segment.lastTurn,
    byteLength: segment.byteLength,
    hasOlder: segment.hasOlder,
    hasNewer: segment.hasNewer,
    turns: adapted.turns.map((turn) => {
      const wire = facts.get(turn.index);
      return {
        ...turn,
        segmentIndex: segment.index,
        ...(wire?.truncated ? { truncated: true as const } : {}),
        ...(wire ? { byteLength: wire.byteLength } : {}),
      };
    }),
  };
}
