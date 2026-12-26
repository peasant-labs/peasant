import { useEffect, useRef, useState } from 'react';
import { cleanSessionTitle } from '@peasant-labs/fairtrade/ui';
import { PageSize } from '@peasant-labs/schema';
import { fetchGroupedLocalSessions } from '@/lib/api/grouped';

const NO_TITLES: ReadonlyMap<string, string> = new Map();

/**
 * The stored titles of the newest sessions, by session id, read from the
 * grouped list: the sessions channel carries no title. One read answers with a
 * page and the items after it. Together they cover the rows a complete list
 * draws, also when helper groups without a parent take places on the page.
 * `everything` reads the later pages, one at a time, so a search finds a title
 * on any of them. Once every page is read, a new revision reads the first page
 * only: a new session appears there.
 *
 * A session without a stored title is absent, and so is a helper session, which
 * the grouped list folds under its parent. After a failed read the rest stay
 * absent too: the caller then shows what it shows for a session without one.
 */
export function useStoredTitles(revision: unknown, everything: boolean): ReadonlyMap<string, string> {
  const [titles, setTitles] = useState(NO_TITLES);
  const done = useRef<{ revision: unknown; pages: number; all: boolean }>({ revision: undefined, pages: 0, all: false });

  useEffect(() => {
    let active = true;
    const read = async () => {
      if (done.current.revision !== revision) done.current = { ...done.current, revision, pages: 0 };
      while (done.current.pages === 0 || (everything && !done.current.all)) {
        const page = done.current.pages + 1;
        const answer = await fetchGroupedLocalSessions({}, { page, perPage: PageSize.P100 });
        if (!active) return;
        const found = [...answer.items, ...answer.nextItems].flatMap(({ transcript }): [string, string][] => {
          const title = cleanSessionTitle(transcript?.title ?? '');
          return transcript && title ? [[transcript.session.id, title]] : [];
        });
        setTitles((known) => new Map([...known, ...found]));
        const last = answer.items.length === 0 || page * PageSize.P100 >= answer.total;
        done.current = { revision, pages: page, all: done.current.all || last };
      }
    };
    void read().catch(() => {});
    return () => { active = false; };
  }, [revision, everything]);

  return titles;
}
