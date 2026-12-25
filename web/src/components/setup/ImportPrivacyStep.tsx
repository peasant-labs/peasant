'use client';

import { ArrowRight } from 'lucide-react';
import { Harness } from '@peasant-labs/schema';
import { ProviderIcon, Select, Switch } from '@/lib/ft-ui';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';
import type { KickstartField, KickstartStop, LocalSettingValue } from '@/lib/kickstart/model';
import { KickstartFieldKind, KickstartLineKind } from '@/lib/kickstart/values';
import { selectedOptionLabel } from '@/lib/kickstart/view';
import { SETUP_COPY } from '@/lib/setup/copy';
import { ServerText } from '@/components/ServerText';

/** The served fields this step adds something to. Any other field is drawn from its kind alone. */
const RETENTION_FIELD = 'claude-retention-days';
const REDACTION_FIELD = 'redaction-level';

/** The served example on one line: the text before, and what the redactor made of it. */
function Example({ field }: { field: KickstartField }) {
  const before = field.example.filter((line) => line.kind === KickstartLineKind.Before);
  const after = field.example.filter((line) => line.kind === KickstartLineKind.After);
  if (before.length === 0 || after.length === 0) return null;
  return (
    <p className="setup-example" {...feedbackMaskProps(MaskCategory.TranscriptContent)}>
      <span>example</span>
      <span className="setup-example-from">{before.map((line) => line.text).join(' ')}</span>
      <ArrowRight aria-hidden="true" />
      <span className="sr-only">becomes</span>
      <span className="setup-example-to">{after.map((line) => line.text).join(' ')}</span>
    </p>
  );
}

function Control({ field, answer, id }: { field: KickstartField; answer: (value: LocalSettingValue) => void; id: string }) {
  if (field.kind === KickstartFieldKind.Toggle) {
    return <Switch id={id} checked={field.value === true} onChange={(next: boolean) => answer(next)} />;
  }
  // One option is not a choice: it is what peasant does, so it is stated.
  if (field.options.length <= 1) return <span className="setup-value">{selectedOptionLabel(field) ?? 'not set'}</span>;
  // A saved value that is none of the options stays visible rather than reading as the first one.
  const known = selectedOptionLabel(field) !== null;
  return (
    <Select
      id={id}
      className="setup-select"
      value={known ? String(field.value) : ''}
      onChange={(event) => answer(event.target.value)}
    >
      {!known && <option value="" disabled>{field.value === null ? 'not set' : String(field.value)}</option>}
      {field.options.map((option) => (
        <option key={option.value} value={option.value}>
          {option.label}
        </option>
      ))}
    </Select>
  );
}

/** Step 2: one row per served field, each with its control at the end of the row. */
export function ImportPrivacyStep({ stop, answer }: { stop: KickstartStop; answer: (key: string, value: LocalSettingValue) => void }) {
  return (
    <div className="setup-rows">
      {stop.fields.map((field) => {
        const id = `setup-${field.key}`;
        const labelled = field.kind === KickstartFieldKind.Toggle || field.options.length > 1;
        return (
          <div key={field.key} className="setup-row" data-field={field.key}>
            <div className="setup-row-text">
              <div className="setup-name">
                {field.key === RETENTION_FIELD && <ProviderIcon harness={Harness.ClaudeCode} accent />}
                {labelled ? <label htmlFor={id}>{field.label}</label> : <span>{field.label}</span>}
              </div>
              {field.description !== null && <p className="setup-sub">{field.description}</p>}
              <Example field={field} />
              {field.key === REDACTION_FIELD && (
                <p className="setup-soon">
                  {SETUP_COPY.ownPatterns} <span className="setup-tag">soon</span>
                </p>
              )}
              {field.refusal !== null && (
                <p className="ks-refusal" role="alert">
                  <ServerText>{field.refusal.error}</ServerText>
                </p>
              )}
            </div>
            <div className="setup-row-ctl">
              <Control field={field} id={id} answer={(value) => answer(field.key, value)} />
            </div>
          </div>
        );
      })}
    </div>
  );
}
