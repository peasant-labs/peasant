'use client';

import { useEffect, useMemo, useRef, useState } from 'react';
import { fetchSettings } from '@/lib/api/settings';
import { NEW_PROJECTS_FIELD } from '@/lib/kickstart/view';
import { importsNewProjects } from '@/lib/settings/catalog';
import type { KickstartField } from '@/lib/kickstart/model';
import type { KickstartSessionApi } from '@/lib/kickstart/useKickstartSession';

const PROJECT_MODE_KEY = 'daemon.projectMode';

/** Whether the saved setting itself asks for new projects. Not known reads as no. */
async function savedAsOn(): Promise<boolean> {
  try {
    const { settings } = await fetchSettings();
    return importsNewProjects(settings.find((setting) => setting.key === PROJECT_MODE_KEY));
  } catch {
    return false;
  }
}

/**
 * The box about new projects as setup shows it. The server serves what is true
 * today, and a computer on which nothing was chosen yet imports everything, so
 * there it would start ticked. Setup asks the question for the first time: the box
 * starts empty, unless the person turned the setting on before.
 */
export function useNewProjectsBox(api: KickstartSessionApi): { field: KickstartField | null; ready: boolean } {
  const { session, started, answer } = api;
  const field = useMemo(() => session?.stops.flatMap((stop) => stop.fields).find((found) => found.key === NEW_PROJECTS_FIELD) ?? null, [session]);
  const [asked, setAsked] = useState<string | null>(null);
  const asking = useRef<string | null>(null);
  const id = session?.id ?? null;
  const settle = started && field?.value === true;

  useEffect(() => {
    if (id === null || asking.current === id) return;
    asking.current = id;
    if (!settle) {
      setAsked(id);
      return;
    }
    void savedAsOn()
      .then((on) => on || answer(NEW_PROJECTS_FIELD, false))
      .then(() => setAsked(id));
  }, [answer, id, settle]);

  return { field, ready: id !== null && asked === id };
}
