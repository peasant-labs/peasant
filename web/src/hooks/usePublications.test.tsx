import { act, renderHook, waitFor } from '@testing-library/react';
import { LocalPublicationState, zSyncPushRequest, type LocalPublication } from '@peasant-labs/schema';
import { LocalRoute } from '@peasant-labs/schema/local-api';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { parse } from 'yaml';
import { PublishProvider, usePublishState } from '@/contexts/PublishContext';
import homePages from '@/app/testdata/home-pages.yaml?raw';
import { PUBLICATIONS_PATH } from '@/lib/api/publications';
import { usePublications } from './usePublications';

const { publish: push } = parse(homePages) as { publish: { request: unknown; response: unknown } };
const { Published, Unpublished } = LocalPublicationState;

/** The state reads so far, oldest first, each answered by the test. */
let reads: { ids: string[]; answer: (states: Record<string, LocalPublication['state']>) => Promise<void>; fail: () => Promise<void> }[];

beforeEach(() => {
  reads = [];
  vi.stubGlobal('fetch', vi.fn((input: string) => {
    const url = new URL(input, 'http://mounted.test');
    if (url.pathname === LocalRoute.PushSyncSessions.pattern) return Promise.resolve(Response.json(push.response));
    expect(url.pathname).toBe(PUBLICATIONS_PATH);
    return new Promise<Response>((done, refuse) => {
      reads.push({
        ids: url.searchParams.get('sessionIds')!.split(','),
        answer: (states) => act(async () => {
          done(Response.json({ publications: Object.entries(states).map(([sessionId, state]) => ({ sessionId, state, autoPublish: false, outsideSelection: false })) }));
        }),
        fail: () => act(async () => { refuse(new TypeError('offline')); }),
      });
    });
  }));
});
afterEach(() => { vi.unstubAllGlobals(); });

function mountState(ids: readonly string[], revision: unknown = 0) {
  const view = renderHook((props: { ids: readonly string[]; revision: unknown }) => ({ known: usePublications(props.ids, props.revision), publish: usePublishState().publish }), {
    wrapper: PublishProvider,
    initialProps: { ids, revision },
  });
  return {
    state: (id: string) => view.result.current.known.get(id)?.state,
    show: (next: readonly string[], nextRevision: unknown = revision) => view.rerender({ ids: next, revision: nextRevision }),
    /** Publishes `a` and waits until the publish has settled. */
    publish: () => act(async () => { await view.result.current.publish('a', zSyncPushRequest.parse(push.request), 0); }),
  };
}

describe('usePublications', () => {
  it('reads the state again when a publish settles, and shows the old one until the answer', async () => {
    const list = mountState(['a', 'b']);
    await reads[0].answer({ a: Unpublished, b: Published });
    await list.publish();
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(reads[1].ids).toEqual(['a', 'b']);
    expect([list.state('a'), list.state('b')]).toEqual([Unpublished, Published]);
    await reads[1].answer({ a: Published, b: Published });
    expect(list.state('a')).toBe(Published);
    expect(reads).toHaveLength(2);
  });

  it('ignores an older answer that comes after a newer one', async () => {
    const list = mountState(['a']);
    await list.publish();
    await waitFor(() => expect(reads).toHaveLength(2));
    await reads[1].answer({ a: Published });
    await reads[0].answer({ a: Unpublished });
    expect(list.state('a')).toBe(Published);
  });

  it('keeps the old state when a later read fails, and asks again with the next rows', async () => {
    const list = mountState(['a']);
    await reads[0].answer({ a: Published });
    await list.publish();
    await waitFor(() => expect(reads).toHaveLength(2));
    await reads[1].fail();
    expect(list.state('a')).toBe(Published);
    list.show(['a', 'b']);
    expect(reads.at(-1)!.ids).toEqual(['a', 'b']);
  });

  it('reads again once when the list was read again, and asks only for the rows that join otherwise', async () => {
    const list = mountState(['a', 'b']);
    await reads[0].answer({ a: Unpublished, b: Unpublished });
    list.show(['a', 'b', 'c']);
    expect(reads.slice(1).map(({ ids }) => ids)).toEqual([['c']]);
    await reads[1].answer({ c: Unpublished });
    list.show(['a', 'd'], 1);
    expect(reads.slice(2).map(({ ids }) => ids)).toEqual([['a', 'd']]);
  });

  it('asks again for rows that were off the screen when a publish settled', async () => {
    const list = mountState(['a']);
    await reads[0].answer({ a: Unpublished });
    list.show(['b']);
    await reads[1].answer({ b: Unpublished });
    await list.publish();
    await waitFor(() => expect(reads).toHaveLength(3));
    list.show(['a']);
    expect(reads.slice(2).map(({ ids }) => ids)).toEqual([['b'], ['a']]);
    expect(list.state('a')).toBe(Unpublished);
  });
});
