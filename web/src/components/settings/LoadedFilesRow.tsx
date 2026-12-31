'use client';

import type { LocalSetting } from '@peasant-labs/schema';
import { SettingRow } from '@/lib/ft-ui';
import { updateSetting } from '@/lib/api/settings';
import { LOADED_FILES_COPY, copyOf, describeValue, optionLabel, shownValue } from '@/lib/settings/catalog';
import type { OnSettingSaved } from './SettingKeyRow';

/** The menu's value while the keys differ. It is shown and cannot be picked. */
const SEPARATE = 'separate';

/**
 * One choice for the instruction and the memory files an agent loads. It writes
 * the key of each. When config.yaml holds another value for each, the row shows
 * both, and picking one of the menu's values sets both again.
 */
export function LoadedFilesRow({ settings, onSaved }: { settings: readonly LocalSetting[]; onSaved: OnSettingSaved }) {
  const values = settings.map((setting) => String(shownValue(setting) ?? ''));
  const separate = values.some((value) => value !== values[0]);
  const options = (settings[0].options ?? []).map((value) => ({ value, label: optionLabel(settings[0].key, value) }));

  const commit = async (next: boolean | string) => {
    const saved: LocalSetting[] = [];
    try {
      for (const setting of settings) saved.push(await updateSetting(setting.key, String(next)));
    } catch (failure) {
      // The row puts its earlier value back first. Then it shows what was saved.
      setTimeout(() => saved.forEach(onSaved));
      throw failure;
    }
    saved.forEach(onSaved);
  };

  return (
    <SettingRow
      data-setting-keys={settings.map((setting) => setting.key).join(' ')}
      label={LOADED_FILES_COPY.label}
      help={separate
        ? `${settings.map((setting) => `${copyOf(setting.key).label}: ${describeValue(setting)}.`).join(' ')} ${LOADED_FILES_COPY.setBoth}`
        : LOADED_FILES_COPY.help}
      control="select"
      value={separate ? SEPARATE : values[0]}
      options={separate ? [{ value: SEPARATE, label: LOADED_FILES_COPY.separate, disabled: true }, ...options] : options}
      onCommit={commit}
    />
  );
}
