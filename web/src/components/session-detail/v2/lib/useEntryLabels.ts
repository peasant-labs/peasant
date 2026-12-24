'use client';
import { TargetKind as SchemaTargetKind } from '@peasant-labs/schema';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  fetchAnnotationTypes,
  fetchSessionAnnotations,
  entryApplicableTypes,
  type AnnotationType,
  type SessionAnnotationRow,
} from '@/lib/api/annotations';
import { NOTE_TYPE_ID } from '@peasant-labs/fairtrade/ui';
import type { SavedTurnLabel } from '../canvas/TurnLabelPopover';

export interface UseEntryLabelsResult {
  /** Annotation types whose allowedTargetKinds includes "entry". */
  entryTypes: AnnotationType[];
  /** Saved + optimistic labels keyed by entry index (turn.index). */
  labelsByEntry: Map<number, SavedTurnLabel[]>;
  /** Merge a freshly-saved label optimistically. */
  addLabel: (label: SavedTurnLabel) => void;
  /** Every annotation of the session, as served. */
  annotations: SessionAnnotationRow[];
  /** Reads the annotations again; resolves once the answer is in `annotations`. */
  reloadAnnotations: () => Promise<void>;
}

/**
 * Map a backend annotation row to a SavedTurnLabel, carrying the projected
 * owner and author identities through when the row projected them. Returns
 * null for annotations that do not target a single entry (no targetEntryIndex),
 * and for notes, which the transcript shows beside the turn instead.
 */
export function summaryToTurnLabel(a: SessionAnnotationRow): SavedTurnLabel | null {
  if (a.targetKind !== SchemaTargetKind.Entry || a.targetEntryIndex == null || a.typeId === NOTE_TYPE_ID) return null;
  return {
    entryIndex: a.targetEntryIndex,
    typeId: a.typeId,
    typeName: a.typeName,
    value: a.value,
    id: a.id,
    ...(a.owner ? { owner: a.owner } : {}),
    ...(a.author ? { author: a.author } : {}),
  };
}

/**
 * Group backend entry annotations into a Map<entryIndex, SavedTurnLabel[]>.
 * Non-entry annotations (session/project/meta) are dropped.
 */
export function groupEntryAnnotations(
  annotations: SessionAnnotationRow[],
): Map<number, SavedTurnLabel[]> {
  const map = new Map<number, SavedTurnLabel[]>();
  for (const a of annotations) {
    const label = summaryToTurnLabel(a);
    if (!label) continue;
    const arr = map.get(label.entryIndex) ?? [];
    arr.push(label);
    map.set(label.entryIndex, arr);
  }
  return map;
}

/**
 * Loads entry-applicable annotation types and existing entry-level annotations
 * for a session via REST, exposing a merged label map. Newly-saved labels are
 * added optimistically; the WebSocket annotations channel does not yet emit
 * entry-axis updates, so REST is the source of truth on load.
 */
export function useEntryLabels(sessionId: string): UseEntryLabelsResult {
  const [allTypes, setAllTypes] = useState<AnnotationType[]>([]);
  const [serverAnnotations, setServerAnnotations] = useState<SessionAnnotationRow[]>([]);
  // Optimistic labels created this session, not yet (or in addition to) reloaded.
  const [optimistic, setOptimistic] = useState<SavedTurnLabel[]>([]);

  useEffect(() => {
    let cancelled = false;
    // Types and annotations are independent; failures are non-fatal (the
    // affordance simply hides when no entry types load).
    fetchAnnotationTypes()
      .then((types) => {
        if (!cancelled) setAllTypes(types);
      })
      .catch(() => {
        if (!cancelled) setAllTypes([]);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    let cancelled = false;
    if (!sessionId) return;
    fetchSessionAnnotations(sessionId)
      .then((rows) => {
        if (!cancelled) setServerAnnotations(rows);
      })
      .catch(() => {
        if (!cancelled) setServerAnnotations([]);
      });
    return () => {
      cancelled = true;
    };
  }, [sessionId]);

  const shownSession = useRef(sessionId);
  useEffect(() => {
    shownSession.current = sessionId;
  }, [sessionId]);
  const reloadAnnotations = useCallback(async () => {
    const rows = await fetchSessionAnnotations(sessionId);
    if (shownSession.current === sessionId) setServerAnnotations(rows);
  }, [sessionId]);

  // free text on a turn is a note, written in the margin; the label menu keeps the closed values
  const entryTypes = useMemo(() => entryApplicableTypes(allTypes).filter((type) => type.typeId !== NOTE_TYPE_ID), [allTypes]);

  const labelsByEntry = useMemo(() => {
    const map = groupEntryAnnotations(serverAnnotations);
    // Merge optimistic labels, skipping any already present by DB id.
    for (const label of optimistic) {
      const arr = map.get(label.entryIndex) ?? [];
      if (label.id && arr.some((l) => l.id === label.id)) continue;
      arr.push(label);
      map.set(label.entryIndex, arr);
    }
    return map;
  }, [serverAnnotations, optimistic]);

  const addLabel = useCallback((label: SavedTurnLabel) => {
    setOptimistic((prev) => [...prev, label]);
  }, []);

  return { entryTypes, labelsByEntry, addLabel, annotations: serverAnnotations, reloadAnnotations };
}
