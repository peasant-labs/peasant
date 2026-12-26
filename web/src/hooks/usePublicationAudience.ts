'use client';
import { VillageShareStatus as SchemaVillageShareStatus } from '@peasant-labs/schema';

import { useEffect, useMemo, useRef, useState } from 'react';
import { fetchPublications } from '@/lib/api/publications';

/** How many collectives can read a session, and how many have still to approve it. */
export interface PublicationAudience { readonly readers: number; readonly waiting: number }

function audienceOf(members: readonly { status: string }[]): PublicationAudience {
  const having = (status: string) => members.filter((member) => member.status === status).length;
  return { readers: having(SchemaVillageShareStatus.Approved), waiting: having(SchemaVillageShareStatus.Pending) };
}

/**
 * How many collectives can read each of the named published sessions, read
 * from Village through the publications read (`include=audience`). Only the
 * rows on screen are asked for, once per successful root-list refresh. A failed read leaves
 * those sessions out, so their label states no count rather than a wrong one.
 */
export function usePublicationAudience(sessionIds: readonly string[], revision: unknown): ReadonlyMap<string, PublicationAudience> {
  const [counts, setCounts] = useState<ReadonlyMap<string, PublicationAudience>>(() => new Map());
  const asked = useRef(new Set<string>());
  const generation = useRef(0);
  const mounted = useRef(true);
  const key = useMemo(() => [...new Set(sessionIds)].sort().join(','), [sessionIds]);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  useEffect(() => {
    generation.current++;
    asked.current.clear();
    setCounts(new Map());
  }, [revision]);

  useEffect(() => {
    const requestedGeneration = generation.current;
    const missing = key === '' ? [] : key.split(',').filter((id) => !asked.current.has(id));
    if (missing.length === 0) return;
    for (const id of missing) asked.current.add(id);
    // Filter changes may retain a session's answer within this refresh, but a
    // late answer from an older root-list refresh must not overwrite it.
    fetchPublications(missing, { audience: true })
      .then((publications) => {
        if (!mounted.current || generation.current !== requestedGeneration) return;
        setCounts((previous) => {
          const next = new Map(previous);
          for (const publication of publications) {
            if (publication.audience) next.set(publication.sessionId, audienceOf(publication.audience));
          }
          return next;
        });
      })
      .catch(() => {
        // Retry on the next visible-set change or successful root refresh.
        if (generation.current !== requestedGeneration) return;
        for (const id of missing) asked.current.delete(id);
      });
  }, [key, revision]);

  return counts;
}
