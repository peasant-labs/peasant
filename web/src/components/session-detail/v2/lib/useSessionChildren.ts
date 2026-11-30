'use client';

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { cleanSessionTitle, type SubagentChildDetailVM } from '@peasant-labs/fairtrade/ui';
import { PageSize, zChildSessionPage, type ChildSessionSummary } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { getApiBaseUrl } from '@/lib/api/base';
import { transcriptHref, type ProjectHash } from '@/lib/navigation/projectRoutes';

export interface UseSessionChildrenOptions {
  sessionId: string;
  projectHash: ProjectHash;
  /** Session representation or revision key; changes reset and re-fetch loaded children. */
  representation: string;
  /** Gate fetching until after page 1 has painted. */
  enabled: boolean;
  /** Optional hint from the opening WS frame; explicit 0 skips fetching. */
  childSessionCount?: number;
  /** Optional SPA navigation handler for clicking a child link. */
  onOpenChild?: (href: string, childSessionId: string) => void;
  /** Injectable fetch for tests. */
  fetchImpl?: typeof fetch;
  /** Injectable API base URL for tests. */
  apiBaseUrl?: string;
}

export interface UseSessionChildrenResult {
  childDetailsBySessionId: ReadonlyMap<string, SubagentChildDetailVM>;
  items: readonly ChildSessionSummary[];
  page: number;
  total: number;
  hasMore: boolean;
  loading: boolean;
  error: string | null;
  loadMore: () => void;
}

interface ChildrenState {
  key: string;
  items: ChildSessionSummary[];
  page: number;
  total: number;
  hasMore: boolean;
  loading: boolean;
  error: string | null;
}

function emptyState(key: string): ChildrenState {
  return {
    key,
    items: [],
    page: 0,
    total: 0,
    hasMore: false,
    loading: false,
    error: null,
  };
}

function mergeChildren(
  existing: readonly ChildSessionSummary[],
  incoming: readonly ChildSessionSummary[],
): ChildSessionSummary[] {
  if (existing.length === 0) return [...incoming];
  const byId = new Map<string, ChildSessionSummary>();
  for (const item of existing) byId.set(item.id, item);
  for (const item of incoming) byId.set(item.id, item);
  return [...byId.values()];
}

/**
 * Progressively fetches paged child (subagent) session summaries from
 * `GET /api/v1/sessions/{id}/children?page=1&perPage=25` strictly after first
 * paint (`enabled === true`). Keyed on `(sessionId, representation)`,
 * abortable on unmount or key change, and feeds Fairtrade's
 * `childDetailsBySessionId` slot without custom subagent cards.
 */
export function useSessionChildren({
  sessionId,
  projectHash,
  representation,
  enabled,
  childSessionCount,
  onOpenChild,
  fetchImpl,
  apiBaseUrl,
}: UseSessionChildrenOptions): UseSessionChildrenResult {
  const key = `${sessionId}\u0000${representation}`;
  const [state, setState] = useState<ChildrenState>(() => emptyState(key));
  const controllerRef = useRef<AbortController | null>(null);
  const inFlightPageRef = useRef<number | null>(null);
  const activeKeyRef = useRef(key);
  const onOpenChildRef = useRef(onOpenChild);
  onOpenChildRef.current = onOpenChild;

  const fetchPage = useCallback(
    (targetPage: number, targetKey: string) => {
      if (inFlightPageRef.current === targetPage && activeKeyRef.current === targetKey) {
        return;
      }
      controllerRef.current?.abort();
      const controller = new AbortController();
      controllerRef.current = controller;
      inFlightPageRef.current = targetPage;

      setState((prev) => ({
        ...(prev.key === targetKey ? prev : emptyState(targetKey)),
        loading: true,
        error: null,
      }));

      const base = apiBaseUrl ?? getApiBaseUrl();
      const path = LocalRoute.ListSessionChildren.path({ id: sessionId });
      const qs = new URLSearchParams({
        page: String(targetPage),
        perPage: String(PageSize.P25),
      });
      const doFetch: typeof fetch = fetchImpl ?? ((input, init) => fetch(input, init));

      void doFetch(`${base}${path}?${qs.toString()}`, {
        method: LocalRoute.ListSessionChildren.method,
        cache: 'no-store',
        signal: controller.signal,
      })
        .then(async (response) => {
          if (!response.ok) {
            throw new Error(`could not load subagent sessions (status ${response.status})`);
          }
          const raw: unknown = await response.json();
          return zChildSessionPage.parse(raw);
        })
        .then((parsed) => {
          if (controller.signal.aborted || activeKeyRef.current !== targetKey) return;
          setState((prev) => {
            const baseItems = prev.key === targetKey && targetPage > 1 ? prev.items : [];
            return {
              key: targetKey,
              items: mergeChildren(baseItems, parsed.items),
              page: parsed.page,
              total: parsed.total,
              hasMore: parsed.hasMore,
              loading: false,
              error: null,
            };
          });
        })
        .catch((err: unknown) => {
          if (controller.signal.aborted || activeKeyRef.current !== targetKey) return;
          const message = err instanceof Error ? err.message : 'could not load subagent sessions';
          setState((prev) => ({
            ...(prev.key === targetKey ? prev : emptyState(targetKey)),
            loading: false,
            error: message,
          }));
        })
        .finally(() => {
          if (controllerRef.current === controller) {
            controllerRef.current = null;
            inFlightPageRef.current = null;
          }
        });
    },
    [apiBaseUrl, fetchImpl, sessionId],
  );

  // Reset and fetch page 1 once first paint has landed (`enabled === true`).
  useEffect(() => {
    activeKeyRef.current = key;
    controllerRef.current?.abort();
    controllerRef.current = null;
    inFlightPageRef.current = null;

    if (!enabled || childSessionCount === 0) {
      setState(emptyState(key));
      return () => {
        controllerRef.current?.abort();
      };
    }

    fetchPage(1, key);
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
      inFlightPageRef.current = null;
    };
  }, [key, enabled, childSessionCount, fetchPage]);

  const current = state.key === key ? state : emptyState(key);

  const loadMore = useCallback(() => {
    if (!enabled || current.loading || !current.hasMore) return;
    fetchPage(current.page + 1, key);
  }, [enabled, current.loading, current.hasMore, current.page, fetchPage, key]);

  const childDetailsBySessionId = useMemo<ReadonlyMap<string, SubagentChildDetailVM>>(() => {
    const map = new Map<string, SubagentChildDetailVM>();
    for (const item of current.items) {
      const href = transcriptHref(projectHash, item.id);
      const cleanedTitle = item.title ? cleanSessionTitle(item.title) : '';
      const title = cleanedTitle || item.title || undefined;
      map.set(item.id, {
        sessionId: item.id,
        ...(title ? { title } : {}),
        turnCount: item.turnCount,
        ...(item.status ? { status: item.status } : {}),
        href,
        onOpen: () => {
          onOpenChildRef.current?.(href, item.id);
        },
      });
    }
    return map;
  }, [current.items, projectHash]);

  return {
    childDetailsBySessionId,
    items: current.items,
    page: current.page,
    total: current.total,
    hasMore: current.hasMore,
    loading: current.loading,
    error: current.error,
    loadMore,
  };
}
