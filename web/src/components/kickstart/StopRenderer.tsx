'use client';

import clsx from 'clsx';
import type { KickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartSession, KickstartStop, LocalSettingValue } from '@/lib/kickstart/model';
import type { KickstartSessionApi } from '@/lib/kickstart/useKickstartSession';
import type { VillageSignIn } from '@/lib/kickstart/useVillageSignIn';
import { KickstartStopKey, publicationAnswers } from '@/lib/kickstart/view';
import { KickstartConnectAnswer, KickstartFieldKind, KickstartStopKind } from '@/lib/kickstart/values';
import { FieldControl, NoticeText } from './ChoiceStep';
import { ConnectionStep } from './ConnectionStep';
import { FieldExample } from './PrivacyStep';
import { ReviewStep } from './ReviewStep';
import { SelectionStep } from './SelectionStep';

/**
 * One served stop. The stop kind picks the layout (a connection question, a
 * configuration section, the review) and each field's kind picks its control.
 * Field content and values come from the served session.
 */
export function StopRenderer({
  stop,
  session,
  api,
  copy,
  signIn,
  answeredConnection,
  waitingForDiscovery,
}: {
  stop: KickstartStop;
  session: KickstartSession;
  api: KickstartSessionApi;
  /** The words this scope uses for the review's conflict rows. */
  copy: KickstartCopy;
  signIn: VillageSignIn;
  /** Called once the connection question's answer has been recorded. */
  answeredConnection: () => void;
  waitingForDiscovery: boolean;
}) {
  const answer = (key: string, value: LocalSettingValue) => void api.answerValues(publicationAnswers(stop, key, value));
  const wide =
    stop.kind === KickstartStopKind.Review ||
    stop.fields.some((field) => field.kind === KickstartFieldKind.Tree || field.example.length > 0);

  return (
    <div className={clsx('ks-stop', wide && 'ks-stop-wide', stop.key === KickstartStopKey.Publication && 'ks-publication')}>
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

      {stop.kind === KickstartStopKind.Review ? (
        <ReviewStep stop={stop} session={session} api={api} copy={copy} />
      ) : (
        stop.fields.map((field) => {
          if (field.kind === KickstartFieldKind.Tree) {
            return <SelectionStep key={field.key} field={field} api={api} waitingForDiscovery={waitingForDiscovery} />;
          }
          if (waitingForDiscovery) return null;
          if (stop.kind === KickstartStopKind.Connection && field.kind === KickstartFieldKind.Action) {
            return (
              <ConnectionStep
                key={field.key}
                field={field}
                signIn={signIn}
                answer={async (key, value) => {
                  // Authentication hides this action field. Confirm it through
                  // the session's connect answer so every tab gets the new view.
                  const answered = value === KickstartConnectAnswer.Accept.wire
                    ? await api.answerConnect(KickstartConnectAnswer.Accept)
                    : await api.answerValues({ [key]: value });
                  if (answered) answeredConnection();
                }}
              />
            );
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
          return <FieldControl key={field.key} field={field} answer={answer} />;
        })
      )}
    </div>
  );
}
