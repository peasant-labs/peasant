import type { PositionedHostResponse, PositionedReadTransport, PositionedTarget } from '@peasant-labs/fairtrade/ui';
import {
  TranscriptReadTransportKind,
  TranscriptSegmentPartitionKind,
  zTranscriptSegmentPartition,
  type TurnOutlineSubagentStub,
} from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { getApiBaseUrl } from '@/lib/api/base';
import { parseTranscriptRoute, parseTranscriptRouteQuery, ProjectRouteKind } from '@/lib/navigation/projectRoutes';

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const SHORT_DAY = '(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun)';
const LONG_DAY = '(?:Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday)';
const MONTH = `(${MONTHS.join('|')})`;
const TIME = '(\\d{2}):(\\d{2}):(\\d{2})';
// The three HTTP-date forms (RFC 9110 section 5.6.7): IMF-fixdate, and the
// obsolete RFC 850 and asctime forms a recipient must still accept. All are GMT.
const IMF_FIXDATE = new RegExp(`^${SHORT_DAY}, (\\d{2}) ${MONTH} (\\d{4}) ${TIME} GMT$`);
const RFC850_DATE = new RegExp(`^${LONG_DAY}, (\\d{2})-${MONTH}-(\\d{2}) ${TIME} GMT$`);
const ASCTIME_DATE = new RegExp(`^${SHORT_DAY} ${MONTH} ( \\d|\\d{2}) ${TIME} (\\d{4})$`);

/** Milliseconds since the epoch for a valid HTTP-date, or undefined. */
function httpDate(value: string, now: number): number | undefined {
  let day: string, month: string, year: number, hour: string, minute: string, second: string;
  let match = IMF_FIXDATE.exec(value);
  if (match) {
    [, day, month, , hour, minute, second] = match;
    year = Number(match[3]);
  } else if ((match = RFC850_DATE.exec(value))) {
    [, day, month, , hour, minute, second] = match;
    const current = new Date(now).getUTCFullYear();
    year = Math.floor(current / 100) * 100 + Number(match[3]);
    if (year > current + 50) year -= 100;
  } else if ((match = ASCTIME_DATE.exec(value))) {
    [, month, day, hour, minute, second] = match;
    year = Number(match[6]);
  } else {
    return undefined;
  }
  const monthIndex = MONTHS.indexOf(month);
  const time = Date.UTC(year, monthIndex, Number(day), Number(hour), Number(minute), Number(second));
  const date = new Date(time);
  if (
    date.getUTCDate() !== Number(day)
    || date.getUTCMonth() !== monthIndex
    || date.getUTCHours() !== Number(hour)
    || date.getUTCMinutes() !== Number(minute)
    || date.getUTCSeconds() !== Number(second)
  ) {
    return undefined;
  }
  return time;
}

/**
 * The longest wait a `Retry-After` can set before the reader asks again. A
 * busy server's answer is a hint; a reader left waiting minutes or years on
 * one header would read as a broken page, and the busy state offers `try now`.
 */
export const RETRY_AFTER_MAX_SECONDS = 60;

/**
 * A `Retry-After` value in seconds, at most RETRY_AFTER_MAX_SECONDS:
 * delta-seconds, or an HTTP-date measured against the injected clock (a date
 * already past is no wait). Anything else is undefined, which the reader treats
 * as its own default wait.
 */
export function retryAfterSeconds(value: string | null, now: () => number): number | undefined {
  if (value === null) return undefined;
  const trimmed = value.trim();
  if (/^\d+$/.test(trimmed)) return Math.min(Number(trimmed), RETRY_AFTER_MAX_SECONDS);
  const at = now();
  const date = httpDate(trimmed, at);
  return date === undefined ? undefined : Math.min(Math.max(0, Math.ceil((date - at) / 1000)), RETRY_AFTER_MAX_SECONDS);
}

type RequestFields = {
  partition?: unknown;
  index?: unknown;
  page?: unknown;
  turn?: unknown;
  limit?: unknown;
  revision?: unknown;
  representation?: unknown;
};

type FetchFn = typeof fetch;

function bodyRepresentation(body: unknown): string | undefined {
  if (typeof body !== 'object' || body === null) return undefined;
  const ctx = (body as { context?: unknown }).context;
  if (typeof ctx !== 'object' || ctx === null) return undefined;
  const rep = (ctx as { representation?: unknown }).representation;
  return typeof rep === 'string' ? rep : undefined;
}

function raceWithSignal<T>(promise: Promise<T>, signal: AbortSignal): Promise<T> {
  if (signal.aborted) {
    return Promise.reject(signal.reason ?? new DOMException('Aborted', 'AbortError'));
  }
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(signal.reason ?? new DOMException('Aborted', 'AbortError'));
    signal.addEventListener('abort', onAbort, { once: true });
    promise.then(
      (value) => {
        signal.removeEventListener('abort', onAbort);
        resolve(value);
      },
      (err) => {
        signal.removeEventListener('abort', onAbort);
        reject(err);
      },
    );
  });
}

async function fetchPositioned(
  fetchFn: FetchFn,
  apiBase: string,
  now: () => number,
  path: string,
  method: string,
  signal: AbortSignal,
  query?: URLSearchParams,
): Promise<PositionedHostResponse> {
  const qs = query && query.toString() ? `?${query.toString()}` : '';
  const response = await fetchFn(`${apiBase}${path}${qs}`, {
    method,
    cache: 'no-store',
    signal,
  });
  const value: unknown = await response.json().catch(() => undefined);
  const seconds = retryAfterSeconds(response.headers.get('Retry-After'), now);
  return { status: response.status, body: value, ...(seconds === undefined ? {} : { retryAfterSeconds: seconds }) };
}

/**
 * A single-session, one-shot handle for the initial parallel `outline` +
 * `segments/0?v=2` reads started as soon as the route supplies `sessionId`.
 * Not a cache: each promise is consumed at most once by the matching
 * `peasantPositionedTransport(sessionId)` and aborted on session change or
 * unmount.
 */
export interface PositionedInitialRead {
  readonly sessionId: string;
  consumeOutline(signal: AbortSignal): Promise<PositionedHostResponse> | null;
  consumeSegment0(signal: AbortSignal): Promise<PositionedHostResponse> | null;
  abort(): void;
}

/**
 * Starts the initial `outline` and `segments/0?v=2&partition=main` requests in
 * parallel for `sessionId` before app-level route gates (such as
 * `projects/resolve`) finish. Call `abort()` on session change or unmount.
 */
export function startPositionedInitialRead(
  sessionId: string,
  options: {
    now?: () => number;
    fetchImpl?: FetchFn;
    apiBaseUrl?: string;
  } = {},
): PositionedInitialRead {
  const now = options.now ?? Date.now;
  const fetchFn: FetchFn = options.fetchImpl ?? ((input, init) => fetch(input, init));
  const apiBase = options.apiBaseUrl ?? getApiBaseUrl();
  const controller = new AbortController();

  const segQuery = new URLSearchParams({
    v: '2',
    partition: TranscriptSegmentPartitionKind.Main,
  });

  let outlinePromise: Promise<PositionedHostResponse> | null = fetchPositioned(
    fetchFn,
    apiBase,
    now,
    LocalRoute.GetSessionTranscriptOutline.path({ id: sessionId }),
    LocalRoute.GetSessionTranscriptOutline.method,
    controller.signal,
  ).catch(() => ({
    status: 0,
    body: undefined,
  }));

  let segment0Promise: Promise<PositionedHostResponse> | null = fetchPositioned(
    fetchFn,
    apiBase,
    now,
    LocalRoute.GetSessionTranscriptSegment.path({ id: sessionId, index: 0 }),
    LocalRoute.GetSessionTranscriptSegment.method,
    controller.signal,
    segQuery,
  ).catch(() => ({
    status: 0,
    body: undefined,
  }));

  return {
    sessionId,
    consumeOutline(signal: AbortSignal) {
      if (outlinePromise === null || controller.signal.aborted) return null;
      const pending = outlinePromise;
      outlinePromise = null;
      return raceWithSignal(pending, signal);
    },
    consumeSegment0(signal: AbortSignal) {
      if (segment0Promise === null || controller.signal.aborted) return null;
      const pending = segment0Promise;
      segment0Promise = null;
      return raceWithSignal(pending, signal);
    },
    abort() {
      outlinePromise = null;
      segment0Promise = null;
      controller.abort();
    },
  };
}

let bootInitialRead: PositionedInitialRead | null = null;

/**
 * Starts the initial parallel `outline` + `segments/0?v=2` reads from the
 * current route URL before React hydration. Single-session, one-shot slot:
 * never caches across sessions and aborts any prior unconsumed boot read.
 */
export function primePositionedBootRead(
  pathname: string,
  search: string,
  options?: {
    now?: () => number;
    fetchImpl?: FetchFn;
    apiBaseUrl?: string;
  },
): PositionedInitialRead | null {
  const route = parseTranscriptRoute(pathname);
  const isViewer = route.kind === ProjectRouteKind.Canonical || route.kind === ProjectRouteKind.Legacy;
  if (!isViewer) return null;
  const query = parseTranscriptRouteQuery(search);
  if (!query) return null;
  if (bootInitialRead?.sessionId === route.sessionId) {
    return bootInitialRead;
  }
  bootInitialRead?.abort();
  bootInitialRead = startPositionedInitialRead(route.sessionId, options);
  return bootInitialRead;
}

/**
 * Non-destructively peeks at the module-eval boot read for `sessionId`.
 * Render phases (including React StrictMode and discarded concurrent or
 * Suspense renders) may invoke `useState` initializers more than once before
 * commit, so render code must peek here and transfer ownership via
 * `adoptPositionedBootRead` in an effect.
 */
export function peekPositionedBootRead(sessionId: string): PositionedInitialRead | null {
  return bootInitialRead?.sessionId === sessionId ? bootInitialRead : null;
}

/**
 * Transfers ownership of the module-eval boot read to the mounted router for
 * `sessionId`, clearing the module slot so it can never be reused across
 * sessions. If a boot read exists for a different session, it is aborted.
 */
export function adoptPositionedBootRead(sessionId: string): PositionedInitialRead | null {
  if (bootInitialRead === null) return null;
  const current = bootInitialRead;
  bootInitialRead = null;
  if (current.sessionId === sessionId) {
    return current;
  }
  current.abort();
  return null;
}

if (typeof window !== 'undefined') {
  primePositionedBootRead(window.location.pathname, window.location.search);
}

/** The query keys an opening read sends with fixed values. */
const OPENING_KEYS: ReadonlySet<string> = new Set(['v', 'partition', 'page']);

/**
 * An opening read names nothing but the session, so a 400 refuses the id
 * itself: no session here can have it. That is the same answer as a session
 * this computer does not hold, which the reader knows as 404. A read that names
 * a turn or a revision keeps its own answer.
 */
function refusedIdAsMissing(response: PositionedHostResponse, query: URLSearchParams | undefined): PositionedHostResponse {
  const opening = [...(query?.keys() ?? [])].every((key) => OPENING_KEYS.has(key));
  return response.status === 400 && opening ? { ...response, status: 404 } : response;
}

/** Whether this computer has no such session. A read that fails throws or answers false: only the server's own answer says a session is missing. */
export async function sessionIsMissing(sessionId: string, signal: AbortSignal): Promise<boolean> {
  const route = LocalRoute.GetSessionTranscriptOutline;
  const response = await fetchPositioned(fetch, getApiBaseUrl(), Date.now, route.path({ id: sessionId }), route.method, signal);
  return refusedIdAsMissing(response, undefined).status === 404;
}

/**
 * HTTP-only positioned read transport for Peasant's local v=2 transcript API.
 * Response validation, status interpretation (200/400/404/409/410/503), and
 * representation coherence belong to Fairtrade's `usePositionedTranscript`.
 *
 * On initial mount, `outline` launches both `GET .../transcript/outline` and
 * `GET .../transcript/segments/0?v=2` in parallel so page 1 paints immediately:
 * if Segment 0 wins the race, it is handed straight to the subsequent
 * `segment({ partition: main, index: 0 })` read with zero extra round-trip; if
 * the outline wins first, styled loading turn shells paint and upgrade in place
 * when Segment 0 settles. When the route already started those two reads via
 * `startPositionedInitialRead`, both calls adopt the in-flight promises.
 */
function extractRowSubagentStubs(body: unknown): Map<number, TurnOutlineSubagentStub[]> {
  const stubsByPos = new Map<number, TurnOutlineSubagentStub[]>();
  if (typeof body !== 'object' || body === null) return stubsByPos;
  const rows = (body as { rows?: unknown }).rows;
  if (!Array.isArray(rows)) return stubsByPos;
  for (const row of rows) {
    if (typeof row !== 'object' || row === null) continue;
    const pos = (row as { position?: unknown }).position;
    const stubs = (row as { subagentStubs?: unknown }).subagentStubs;
    if (typeof pos !== 'number' || !Array.isArray(stubs) || stubs.length === 0) continue;
    const valid = stubs.filter(
      (s): s is TurnOutlineSubagentStub =>
        typeof s === 'object' && s !== null && typeof (s as { subagentSessionId?: unknown }).subagentSessionId === 'string',
    );
    if (valid.length > 0) stubsByPos.set(pos, valid);
  }
  return stubsByPos;
}

export function peasantPositionedTransport(
  sessionId: string,
  options: {
    now?: () => number;
    fetchImpl?: FetchFn;
    apiBaseUrl?: string;
    onEmptyDirectory?: () => void;
    onRowSubagentStubs?: (stubsByPosition: ReadonlyMap<number, TurnOutlineSubagentStub[]>) => void;
    initialRead?: PositionedInitialRead | null;
  } = {},
): PositionedReadTransport {
  const now = options.now ?? Date.now;
  const fetchFn: FetchFn = options.fetchImpl ?? ((input, init) => fetch(input, init));
  const apiBase = options.apiBaseUrl ?? getApiBaseUrl();
  const initialRead = options.initialRead?.sessionId === sessionId ? options.initialRead : null;

  let prefetchedSegment0: Promise<PositionedHostResponse> | null = null;

  async function request(path: string, method: string, signal: AbortSignal, query?: URLSearchParams): Promise<PositionedHostResponse> {
    return refusedIdAsMissing(await fetchPositioned(fetchFn, apiBase, now, path, method, signal, query), query);
  }

  function notifyRowStubs(res: PositionedHostResponse): PositionedHostResponse {
    if (res.status === 200 && options.onRowSubagentStubs) {
      const stubs = extractRowSubagentStubs(res.body);
      if (stubs.size > 0) options.onRowSubagentStubs(stubs);
    }
    return res;
  }

  function params(raw: object): { fields: RequestFields; query: URLSearchParams; partitionKind: TranscriptSegmentPartitionKind } {
    const fields: RequestFields = raw;
    const query = new URLSearchParams({ v: '2' });
    let partitionKind: TranscriptSegmentPartitionKind = TranscriptSegmentPartitionKind.Main;
    if (fields.partition !== undefined) {
      const partition = zTranscriptSegmentPartition.parse(fields.partition);
      partitionKind = partition.kind;
      query.set('partition', partition.kind);
      if (partition.sectionIndex != null) query.set('section', String(partition.sectionIndex));
    }
    for (const key of ['revision', 'representation'] as const) {
      if (typeof fields[key] === 'string') query.set(key, fields[key]);
    }
    return { fields, query, partitionKind };
  }

  return {
    outline: async (raw, signal) => {
      const fields: RequestFields = raw;
      const query = new URLSearchParams();
      if (typeof fields.limit === 'number' && Number.isSafeInteger(fields.limit) && fields.limit > 0) {
        query.set('limit', String(fields.limit));
      }
      if (typeof fields.representation === 'string') {
        query.set('representation', fields.representation);
      }
      if (fields.representation === undefined && query.toString() === '' && initialRead !== null) {
        const earlyOutline = initialRead.consumeOutline(signal);
        if (earlyOutline !== null) {
          const prefetched = await earlyOutline;
          if (!signal.aborted && prefetched.status !== 0) {
            return notifyRowStubs(prefetched);
          }
        }
      }
      // Launch Segment 0 in parallel with the outline on initial mount so the
      // faster of the two drives first paint without waiting for a second RTT.
      if (fields.representation === undefined && initialRead === null && prefetchedSegment0 === null) {
        const segQuery = new URLSearchParams({
          v: '2',
          partition: TranscriptSegmentPartitionKind.Main,
        });
        prefetchedSegment0 = request(
          LocalRoute.GetSessionTranscriptSegment.path({ id: sessionId, index: 0 }),
          LocalRoute.GetSessionTranscriptSegment.method,
          signal,
          segQuery,
        ).catch(() => ({
          status: 0,
          body: undefined,
        }));
      }
      return notifyRowStubs(await request(
        LocalRoute.GetSessionTranscriptOutline.path({ id: sessionId }),
        LocalRoute.GetSessionTranscriptOutline.method,
        signal,
        query,
      ));
    },
    directory: async (raw, signal) => {
      const { fields, query, partitionKind } = params(raw);
      if (typeof fields.page === 'number') query.set('page', String(fields.page));
      const res = await request(
        LocalRoute.GetSessionTranscriptSegments.path({ id: sessionId }),
        LocalRoute.GetSessionTranscriptSegments.method,
        signal,
        query,
      );
      if (
        res.status === 200
        && partitionKind === TranscriptSegmentPartitionKind.Main
        && typeof res.body === 'object'
        && res.body !== null
        && (res.body as { context?: { totalSegments?: unknown } }).context?.totalSegments === 0
      ) {
        options.onEmptyDirectory?.();
      }
      return res;
    },
    segment: async (raw, signal) => {
      const { fields, query, partitionKind } = params(raw);
      if (typeof fields.index !== 'number' || !Number.isSafeInteger(fields.index) || fields.index < 0) {
        throw new TypeError('Cannot read a transcript segment: its index must be a nonnegative integer.');
      }
      const notifySegmentStubs = (res: PositionedHostResponse): PositionedHostResponse => (
        partitionKind === TranscriptSegmentPartitionKind.Main ? notifyRowStubs(res) : res
      );
      if (
        fields.index === 0
        && partitionKind === TranscriptSegmentPartitionKind.Main
      ) {
        const pending = initialRead !== null
          ? initialRead.consumeSegment0(signal)
          : prefetchedSegment0 !== null
            ? (() => {
                const p = prefetchedSegment0;
                prefetchedSegment0 = null;
                return p;
              })()
            : null;
        if (pending !== null) {
          const prefetched = await pending;
          if (!signal.aborted && prefetched.status === 200) {
            const requestedRep = typeof fields.representation === 'string' ? fields.representation : undefined;
            const gotRep = bodyRepresentation(prefetched.body);
            if (requestedRep === undefined || gotRep === requestedRep) {
              return notifySegmentStubs(prefetched);
            }
          }
        }
      }
      return notifySegmentStubs(await request(
        LocalRoute.GetSessionTranscriptSegment.path({ id: sessionId, index: fields.index }),
        LocalRoute.GetSessionTranscriptSegment.method,
        signal,
        query,
      ));
    },
    window: (raw, signal) => {
      const { fields, query } = params(raw);
      if (typeof fields.turn === 'number') query.set('anchor', String(fields.turn));
      return request(
        LocalRoute.GetSessionTranscriptWindow.path({ id: sessionId }),
        LocalRoute.GetSessionTranscriptWindow.method,
        signal,
        query,
      );
    },
  };
}

/**
 * Host target for `usePositionedTranscript`: identifies the local session read
 * and carries an optional `?turn=N` deep-link recorded index.
 */
export function peasantPositionedTarget(
  sessionId: string,
  requestedTurn: number | null | undefined,
): PositionedTarget {
  return {
    transport: { kind: TranscriptReadTransportKind.LocalSession, sessionId },
    ...(typeof requestedTurn === 'number' && Number.isSafeInteger(requestedTurn) ? { turn: requestedTurn } : {}),
  };
}
