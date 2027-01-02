'use client';

import type { KickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartSession, KickstartStop } from '@/lib/kickstart/model';
import type { KickstartSessionApi } from '@/lib/kickstart/useKickstartSession';
import type { VillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { KickstartFieldKind, KickstartStopKind } from '@/lib/kickstart/values';
import { conflictsAt, NEW_PROJECTS_FIELD } from '@/lib/kickstart/view';
import { FieldControl, NoticeText } from './ChoiceStep';
import { ConflictPane } from './ConflictPane';
import { ConnectionStep } from './ConnectionStep';
import { FieldExample } from './PrivacyStep';
import { ReviewStep } from './ReviewStep';
import { SelectionStep } from './SelectionStep';

/**
 * One served stop. The stop kind picks the layout (a connection question, a
 * configuration section, the review) and each field's kind picks its control.
 * Nothing else is decided here: the stops, their order, which are visible, the
 * words, the options and the values are the server's, drawn as served.
 */
export function StopRenderer({
  stop,
  session,
  api,
  copy,
  signIn,
}: {
  stop: KickstartStop;
  session: KickstartSession;
  api: KickstartSessionApi;
  /** The words this scope uses for the conflict rows. */
  copy: KickstartCopy;
  /** How the browser sign-in is going; the connection stop shows it. Its answers are in the foot. */
  signIn: VillageSignIn;
}) {
  const answer = (key: string, value: Parameters<KickstartSessionApi['answer']>[1]) => void api.answer(key, value);
  const wide =
    stop.kind === KickstartStopKind.Review ||
    stop.fields.some((field) => field.kind === KickstartFieldKind.Tree || field.example.length > 0);

  return (
    <div className={wide ? 'ks-stop ks-stop-wide' : 'ks-stop'}>
      <h2 className="ks-title">{stop.title}</h2>
      {stop.intro !== null && <p className="ks-intro">{stop.intro}</p>}
      {stop.hints.length > 0 && (
        <ul className="ks-hints">
          {stop.hints.map((hint) => (
            <li key={hint} className="ks-hint">
              {hint}
            </li>
          ))}
        </ul>
      )}

      {stop.kind !== KickstartStopKind.Review && (
        <ConflictPane copy={copy} session={session} rows={conflictsAt(session, stop)} resolve={(field, resolution) => void api.resolve(field, resolution)} />
      )}
      {stop.kind === KickstartStopKind.Review ? (
        <ReviewStep stop={stop} session={session} api={api} copy={copy} />
      ) : (
        stop.fields.map((field) => {
          if (field.kind === KickstartFieldKind.Tree) return <SelectionStep key={field.key} field={field} api={api} />;
          if (stop.kind === KickstartStopKind.Connection && field.kind === KickstartFieldKind.Action) {
            return <ConnectionStep key={field.key} field={field} signIn={signIn} />;
          }
          if (field.kind === KickstartFieldKind.Notice) return <NoticeText key={field.key} field={field} />;
          if (field.example.length > 0) {
            return (
              <div key={field.key} className="ks-split">
                <FieldControl field={field} answer={answer} hideRefusal />
                <FieldExample field={field} />
              </div>
            );
          }
          if (field.key === NEW_PROJECTS_FIELD) {
            return (
              <div key={field.key} className="ks-under-list">
                <FieldControl field={field} answer={answer} />
              </div>
            );
          }
          return <FieldControl key={field.key} field={field} answer={answer} />;
        })
      )}
    </div>
  );
}
