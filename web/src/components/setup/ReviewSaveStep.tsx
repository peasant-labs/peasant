'use client';

import { BrandMark } from '@peasant-labs/fairtrade/ui';
import { ConfigDiff } from '@/components/kickstart/ConfigDiff';
import { ConflictPane } from '@/components/kickstart/ConflictPane';
import type { KickstartCopy } from '@/lib/kickstart/copy';
import type { KickstartField, KickstartSession, KickstartStop } from '@/lib/kickstart/model';
import type { KickstartSessionApi } from '@/lib/kickstart/useKickstartSession';
import { describeValue, visibleStops } from '@/lib/kickstart/view';
import { KickstartConnectAnswer, KickstartFieldKind, KickstartStopKind } from '@/lib/kickstart/values';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

/**
 * Step 3: one row per answer, each with a way back to where it was given, then
 * the exact changes to the file. A value with one option has no way back,
 * because there is nothing to change.
 */
export function ReviewSaveStep({
  stop,
  session,
  api,
  copy,
  how,
  username,
  onEdit,
}: {
  stop: KickstartStop;
  session: KickstartSession;
  api: KickstartSessionApi;
  copy: KickstartCopy;
  /** The answer of step 1, as the page holds it. */
  how: KickstartConnectAnswer;
  /** Who this computer is logged in as, or null when that is not known. */
  username: string | null;
  onEdit: (stop: KickstartStop) => void;
}) {
  const conflicts = session.conflicts.length > 0 ? session.conflicts : api.refusal;
  const asked = visibleStops(session).filter((candidate) => candidate.kind !== KickstartStopKind.Review && candidate.kind !== KickstartStopKind.Ingest);

  const value = (field: KickstartField) => {
    if (field.kind !== KickstartFieldKind.Action) return describeValue(field.value, field);
    const label = field.options.find((option) => option.value === how.wire)?.label ?? describeValue(field.value, field);
    if (how !== KickstartConnectAnswer.Accept || username === null) return label;
    return (
      <>
        {label}{' '}
        <span className="setup-dim">
          · <BrandMark name="github" size={14} label="github" /> <span className="setup-asis" {...feedbackMaskProps(MaskCategory.SensitiveInputs)}>{username}</span>
        </span>
      </>
    );
  };

  return (
    <>
      <ConflictPane copy={copy} session={session} rows={conflicts} resolve={(field, resolution) => void api.resolve(field, resolution)} />
      <dl className="setup-review">
        {asked.flatMap((from) =>
          from.fields.map((field) => (
            <div key={field.key} className="setup-review-row">
              <dt>{field.label}</dt>
              <dd>{value(field)}</dd>
              {field.options.length > 1 && (
                <button type="button" className="setup-link" aria-label={`edit ${field.label}`} onClick={() => onEdit(from)}>
                  edit
                </button>
              )}
            </div>
          )),
        )}
      </dl>
      {stop.diff !== null && stop.diff.hunks.length > 0 && <ConfigDiff diff={stop.diff} />}
    </>
  );
}
