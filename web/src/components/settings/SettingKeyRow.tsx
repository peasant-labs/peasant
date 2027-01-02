'use client';

import { useId, useRef, useState, type ReactNode } from 'react';
import { CircleCheck, CircleX, Loader, Pencil } from 'lucide-react';
import { LocalSettingKind, type LocalSetting } from '@peasant-labs/schema';
import { closed } from '@peasant-labs/fairtrade/closed-value';
import { SETTING_ROW_STATES, SettingRow, Switch } from '@/lib/ft-ui';
import { updateSetting } from '@/lib/api/settings';
import { copyOf, describeValue, optionLabel, overridden, shownValue } from '@/lib/settings/catalog';
import { conditionalFeedbackMaskProps, feedbackMaskProps } from '@/lib/feedback/masking';
import type { MaskCategory } from '@/lib/feedback/types';

/** Called with the row the server saved, so the page shows what applies now. */
export type OnSettingSaved = (saved: LocalSetting) => void;

type NonTextSettingKind = typeof LocalSettingKind.Boolean | typeof LocalSettingKind.Choice;

/** Fails closed on inferred `editable: boolean`; static read-only non-text literals need `editable: false as const` or `LocalSetting`. */
type SupportsMaskCategory<S extends LocalSetting> =
  [Exclude<S['kind'], NonTextSettingKind>] extends [never]
    ? S extends { editable: false }
      ? MaskCategory
      : never
    : MaskCategory;

interface SettingKeyRowProps<S extends LocalSetting = LocalSetting> {
  setting: S;
  onSaved: OnSettingSaved;
  /** Replaces the catalog label, for a row that leads with a provider mark. */
  label?: ReactNode;
  /** Replaces the catalog help. */
  help?: ReactNode;
  /** Every key the row shows, when it shows more than its own. */
  keys?: readonly string[];
  /** Masks the user's rendered value (and input) without masking the row's label or buttons. */
  maskCategory?: SupportsMaskCategory<S>;
}

const STACKED_TEXT_THRESHOLD = 40;

function requireSettingRowState<S extends 'idle' | 'pending' | 'settled' | 'failed'>(state: S): S {
  if (!SETTING_ROW_STATES.includes(state)) {
    throw new Error(`Fairtrade SETTING_ROW_STATES is missing state ${JSON.stringify(state)}`);
  }
  return state;
}

const RowStatus = Object.freeze({
  Idle: closed(requireSettingRowState('idle'), 'idle'),
  Pending: closed(requireSettingRowState('pending'), 'saving'),
  Settled: closed(requireSettingRowState('settled'), 'saved'),
  Failed: closed(requireSettingRowState('failed'), 'not saved'),
} as const);
type RowStatus = (typeof RowStatus)[keyof typeof RowStatus];

/** The text a text control shows for a value. */
function textOf(setting: LocalSetting, value: unknown): string {
  if (value === null || value === undefined) return '';
  if (setting.kind === LocalSettingKind.StringList && Array.isArray(value)) return value.join(', ');
  return String(value);
}

/**
 * The JSON a control's next value sends. Empty text unsets the key, so its
 * default applies again. A whole number is required for an integer key; other
 * input is refused here, before any request, and the reason shows on the row.
 */
function wireValue(setting: LocalSetting, next: boolean | string): unknown {
  switch (setting.kind) {
    case LocalSettingKind.Boolean:
      return Boolean(next);
    case LocalSettingKind.Choice:
      return String(next);
    case LocalSettingKind.Integer: {
      const text = String(next).trim();
      if (text === '') return null;
      if (!/^-?\d+$/.test(text)) throw new Error(`"${text}" is not a whole number. enter one, or leave it empty for the default.`);
      return Number(text);
    }
    case LocalSettingKind.StringList: {
      const items = String(next).split(',').map((item) => item.trim()).filter(Boolean);
      return items.length === 0 ? null : items;
    }
    default: {
      const text = String(next).trim();
      return text === '' ? null : text;
    }
  }
}

/** A key the page may not change: its value, and how it changes instead. */
export function ReadOnlyRow({ label, value, help, keys, action, maskCategory }: {
  label: ReactNode;
  value: ReactNode;
  help?: ReactNode;
  keys: readonly string[];
  action?: ReactNode;
  maskCategory?: MaskCategory;
}) {
  return (
    <div className="srow stg-readonly" data-setting-keys={keys.join(' ')}>
      <span className="srow-text-col">
        <span className="srow-label">{label}</span>
        {help && <span className="srow-help">{help}</span>}
      </span>
      <span className="srow-control stg-readonly-control">
        <span className="stg-readonly-value" {...conditionalFeedbackMaskProps(maskCategory)}>
          {value}
        </span>
        {action}
        {/* the status slot a saving row keeps, so values line up with the controls above and below */}
        <span className="srow-status" aria-hidden="true" />
      </span>
    </div>
  );
}

/** Where the last change of a row stands, in the slot fairtrade's rows keep for it. */
function RowStatusMark({ status }: { status: RowStatus }) {
  return (
    <span className={`srow-status srow-status-${status.wire}`} aria-live="polite">
      {status === RowStatus.Pending && <><Loader className="srow-status-icon srow-spin" aria-hidden="true" /><span>{status.label}</span></>}
      {status === RowStatus.Settled && <><CircleCheck className="srow-status-icon" aria-hidden="true" /><span>{status.label}</span></>}
      {status === RowStatus.Failed && <><CircleX className="srow-status-icon" aria-hidden="true" /><span>{status.label}</span></>}
    </span>
  );
}

/**
 * A switch that moves only when the server has done what it stands for. Fairtrade's
 * row moves at once and goes back when the change is refused, which would say "on"
 * while the work behind it is still running.
 */
export function ConfirmedSwitchRow({ settingKey, label, value, disabled = false, onCommit }: {
  settingKey: string;
  label: string;
  value: boolean;
  disabled?: boolean;
  onCommit: (next: boolean) => Promise<void>;
}) {
  const id = useId();
  const [status, setStatus] = useState<RowStatus>(RowStatus.Idle);
  const [error, setError] = useState<string | null>(null);

  const change = async (next: boolean) => {
    setStatus(RowStatus.Pending);
    setError(null);
    try {
      await onCommit(next);
      setStatus(RowStatus.Settled);
    } catch (failure) {
      setStatus(RowStatus.Failed);
      setError(failure instanceof Error ? failure.message : String(failure));
    }
  };

  return (
    <div className={`srow srow-${status.wire}`} data-status={status.wire} data-setting-keys={settingKey}>
      <div className="srow-text-col">
        <span className="srow-label-line">
          <label className="srow-label" htmlFor={id}>{label}</label>
        </span>
        {status === RowStatus.Failed && <span className="srow-error" role="alert">{error}</span>}
      </div>
      <div className="srow-control">
        <Switch id={id} checked={value} busy={status === RowStatus.Pending} disabled={disabled} stateMarker={false} onChange={(next: boolean) => void change(next)} />
        <RowStatusMark status={status} />
      </div>
    </div>
  );
}

/**
 * Peasant-owned `.srow` text control for masked settings so the value and edit
 * input carry `feedbackMaskProps` directly while labels and action buttons stay
 * unmasked without a MutationObserver.
 */
function MaskedTextSettingRow({ settingKeys, label, help, value, onCommit, maskCategory }: {
  settingKeys: string;
  label: string;
  help?: ReactNode;
  value: string;
  onCommit: (next: string) => Promise<void>;
  maskCategory: MaskCategory;
}) {
  const id = useId();
  const editRef = useRef<HTMLButtonElement>(null);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(value);
  const [pendingValue, setPendingValue] = useState<string | null>(null);
  const [status, setStatus] = useState<RowStatus>(RowStatus.Idle);
  const [error, setError] = useState<string | null>(null);

  const shown = pendingValue ?? value;
  const stacked = shown.length > STACKED_TEXT_THRESHOLD;
  const busy = status === RowStatus.Pending;

  const close = () => {
    setEditing(false);
    requestAnimationFrame(() => editRef.current?.focus());
  };

  const save = async () => {
    if (draft === shown) {
      close();
      return;
    }
    const previous = shown;
    setPendingValue(draft);
    setStatus(RowStatus.Pending);
    setError(null);
    try {
      await onCommit(draft);
      setPendingValue(null);
      setStatus(RowStatus.Settled);
    } catch (failure) {
      setPendingValue(null);
      setStatus(RowStatus.Failed);
      setError(failure instanceof Error ? failure.message : String(failure) || 'the change could not be saved.');
      setDraft(previous);
    }
    close();
  };

  return (
    <div
      className={['srow', `srow-${status.wire}`, 'srow-text-row', stacked ? 'srow-stacked' : ''].filter(Boolean).join(' ')}
      data-status={status.wire}
      data-setting-keys={settingKeys}
    >
      <div className="srow-text-col">
        <span className="srow-label-line">
          <span className="srow-label" id={`${id}-label`}>{label}</span>
        </span>
        {help && <span className="srow-help" id={`${id}-help`}>{help}</span>}
        {status === RowStatus.Failed && <span className="srow-error" role="alert" {...feedbackMaskProps(maskCategory)}>{error}</span>}
      </div>
      <div className="srow-control">
        {editing ? (
          <span className="srow-text srow-text-editing">
            <input
              id={id}
              className="input is-input srow-input"
              value={draft}
              autoFocus
              aria-label={label}
              disabled={busy}
              onChange={(event) => setDraft(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter') {
                  event.preventDefault();
                  void save();
                } else if (event.key === 'Escape') {
                  event.preventDefault();
                  close();
                }
              }}
              {...feedbackMaskProps(maskCategory)}
            />
            <button type="button" className="btn btn-primary btn-sm srow-save" onClick={() => void save()} disabled={busy}>
              save
            </button>
            <button type="button" className="btn btn-ghost btn-sm srow-cancel" onClick={close} disabled={busy}>
              cancel
            </button>
          </span>
        ) : (
          <span className="srow-text">
            <span className="srow-text-value" id={`${id}-value`} {...feedbackMaskProps(maskCategory)}>
              {shown}
            </span>
            <button
              type="button"
              ref={editRef}
              className="btn btn-secondary btn-sm srow-edit"
              aria-label={`edit ${label}`}
              aria-describedby={`${id}-value`}
              onClick={() => { setDraft(shown); setEditing(true); }}
              disabled={busy}
            >
              <Pencil aria-hidden="true" /> edit
            </button>
          </span>
        )}
        <RowStatusMark status={status} />
      </div>
    </div>
  );
}

/**
 * One setting with the control its kind takes: a switch, a menu, or a text
 * field that saves on `save`. Each change is one PATCH. A refused change puts
 * the previous value back and shows the server's reason.
 */
export function SettingKeyRow<S extends LocalSetting = LocalSetting>({
  setting,
  onSaved,
  label,
  help,
  keys,
  maskCategory,
}: SettingKeyRowProps<S>) {
  // Remounts the row when a save lands on the value it already showed (a
  // cleared field whose default applies again), so the field shows it.
  const [resync, setResync] = useState(0);
  const copy = copyOf(setting.key);
  const rowKeys = (keys ?? [setting.key]).join(' ');
  const shown = shownValue(setting);
  const rowLabel = label ?? copy.label;
  const rowHelp = help ?? helpOf(setting, copy.help, maskCategory);

  const isReadOnly = !setting.editable || setting.kind === LocalSettingKind.Structured;
  const control = setting.kind === LocalSettingKind.Boolean ? 'switch' : setting.kind === LocalSettingKind.Choice ? 'select' : 'text';
  const value = setting.kind === LocalSettingKind.Boolean ? Boolean(shown) : setting.kind === LocalSettingKind.Choice ? String(shown ?? '') : textOf(setting, shown);

  if (isReadOnly) {
    return (
      <ReadOnlyRow
        keys={keys ?? [setting.key]}
        label={rowLabel}
        value={describeValue(setting)}
        help={help ?? setting.description ?? copy.help}
        maskCategory={maskCategory}
      />
    );
  }

  const options = (setting.options ?? []).map((option) => ({ value: option, label: optionLabel(setting.key, option) }));

  const commit = async (next: boolean | string) => {
    const saved = await updateSetting(setting.key, wireValue(setting, next));
    onSaved(saved);
    if (control === 'text' && textOf(saved, shownValue(saved)) === value && String(next) !== value) {
      setResync((count) => count + 1);
    }
  };

  if (maskCategory && control === 'text') {
    const textLabel = typeof rowLabel === 'string' ? rowLabel : copy.label;
    return (
      <MaskedTextSettingRow
        key={resync}
        settingKeys={rowKeys}
        label={textLabel}
        help={rowHelp}
        value={String(value)}
        onCommit={commit}
        maskCategory={maskCategory}
      />
    );
  }

  const row = (
    <SettingRow
      key={resync}
      data-setting-keys={rowKeys}
      label={control === 'text' && typeof rowLabel !== 'string' ? copy.label : rowLabel}
      help={rowHelp}
      control={control}
      value={value}
      options={options}
      // A menu with one entry is shown, not offered.
      disabled={control === 'select' && options.length <= 1}
      onCommit={commit}
    />
  );

  // Server-fetched settings carry a runtime kind; wrap non-text controls safely instead of throwing.
  if (maskCategory) {
    return (
      <div style={{ display: 'contents' }} {...feedbackMaskProps(maskCategory)}>
        {row}
      </div>
    );
  }

  return row;
}

/** The help under a key: the catalog's words, and what applies when the file says otherwise. */
function helpOf(setting: LocalSetting, help: string | undefined, maskCategory: MaskCategory | undefined): ReactNode {
  if (!overridden(setting)) return help;
  const note = `config.yaml says ${JSON.stringify(setting.value)}; ${describeValue(setting)} applies.`;
  const maskedNote = maskCategory ? <span {...feedbackMaskProps(maskCategory)}>{note}</span> : note;
  return help ? <>{help} {maskedNote}</> : maskedNote;
}
