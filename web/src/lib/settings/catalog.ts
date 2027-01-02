import { closed } from '@peasant-labs/fairtrade/closed-value';
import { LocalSettingKind, type LocalSetting } from '@peasant-labs/schema';

/**
 * The settings page's groups. A group is the set of keys one block of rows
 * shows; a section (below) is the page that shows one or more groups.
 *
 * The server owns the keys, their kinds, their menus, and which ones may be
 * changed (GET /api/v1/settings). This module owns only where each key sits on
 * the page and the words next to it. A key the server serves that this map does
 * not name still renders, as a plain row in `advanced`; the page test fails for
 * it, so a new key gets a group on purpose.
 */
export const SETTINGS_GROUPS = [
  { id: 'village', label: 'account' },
  { id: 'auto-publish', label: 'automatic publishing' },
  { id: 'redaction', label: 'redaction' },
  { id: 'projects', label: 'projects' },
  { id: 'sources', label: 'sources' },
  { id: 'fields-sent', label: 'fields sent' },
  { id: 'advanced', label: 'other settings' },
  { id: 'files', label: 'files' },
] as const;

export type SettingsGroupId = (typeof SETTINGS_GROUPS)[number]['id'];

/**
 * The settings sections, in navigation order: each is one view of the page,
 * reached at `/settings?section=<id>`, with its title, one line on what it
 * holds, and the groups it shows. Every group sits in exactly one section.
 */
export const SETTINGS_SECTIONS = [
  { id: 'account', label: 'account', groups: ['village'] },
  { id: 'automatic-publishing', label: 'automatic publishing', groups: ['auto-publish'] },
  { id: 'redaction', label: 'redaction', groups: ['redaction'] },
  { id: 'projects', label: 'projects', groups: ['projects'] },
  { id: 'sources', label: 'sources', groups: ['sources'] },
  { id: 'advanced', label: 'advanced', groups: ['fields-sent', 'advanced', 'files'] },
] as const satisfies readonly { id: string; label: string; groups: readonly SettingsGroupId[] }[];

export type SettingsSectionId = (typeof SETTINGS_SECTIONS)[number]['id'];
export type SettingsSection = (typeof SETTINGS_SECTIONS)[number];

/** The section a link or a bare `/settings` opens on. */
export const DEFAULT_SETTINGS_SECTION: SettingsSectionId = 'account';

/** The section with this id; an unknown or missing id opens the default. */
export function settingsSection(id: string | null | undefined): SettingsSection {
  return SETTINGS_SECTIONS.find((section) => section.id === id) ?? SETTINGS_SECTIONS.find((section) => section.id === DEFAULT_SETTINGS_SECTION)!;
}

/** The section that shows a group. */
export function sectionOfGroup(group: SettingsGroupId): SettingsSection {
  return SETTINGS_SECTIONS.find((section) => (section.groups as readonly string[]).includes(group))!;
}

/** The link to a section. */
export function settingsSectionHref(id: SettingsSectionId): string {
  return `/settings?section=${id}`;
}

/** The group a key the page does not place renders in. */
export const FALLBACK_GROUP: SettingsGroupId = 'advanced';

/**
 * Every key GET /api/v1/settings serves, and the group it shows in. The page
 * test holds this map to internal/api/testdata/settings-keys.yaml: a key there
 * with no entry here fails, and so does an entry for a key the server no
 * longer serves.
 */
export const SETTING_GROUP_OF: Readonly<Record<string, SettingsGroupId>> = {
  'village.connected': 'village',
  'push.sharePreference': 'village',
  'push.autoPublishIntent': 'village',

  'redaction.level': 'redaction',
  'redaction.custom_patterns': 'redaction',

  'selection.mode': 'projects',
  'selection.autoIngestNewBranches': 'projects',
  'selection.harnesses': 'projects',
  'selection.knownProjects': 'projects',
  'daemon.projectMode': 'projects',

  'sources.claude-code.enabled': 'sources',
  'sources.claude-code.paths': 'sources',
  'sources.opencode.enabled': 'sources',
  'sources.opencode.paths': 'sources',
  'sources.codex.enabled': 'sources',
  'sources.codex.paths': 'sources',
  'sources.cursor.enabled': 'sources',
  'sources.cursor.paths': 'sources',
  'sources.strike.enabled': 'sources',
  'sources.strike.paths': 'sources',
  'sources.pi.enabled': 'sources',
  'sources.pi.paths': 'sources',
  'sources.antigravity-cli.enabled': 'sources',
  'sources.antigravity-cli.paths': 'sources',

  'push.fields.gitRemote': 'fields-sent',
  'push.fields.projectName': 'fields-sent',
  'push.fields.projectPath': 'fields-sent',
  'push.fields.gitBranch': 'fields-sent',
  'push.fields.hostSlug': 'fields-sent',

  'display.theme': 'advanced',
  'user.email': 'advanced',
  'village.url': 'advanced',
  'push.method': 'advanced',
  'push.sources': 'advanced',
  'push.concurrency': 'advanced',
  'output.stalenessThresholdSec': 'advanced',
  'output.basePath': 'advanced',
  'write.holdTargetMs': 'advanced',
  'write.activationSessions': 'advanced',
  'write.batchBytes': 'advanced',
  'write.batchSessions': 'advanced',
  'write.bufferBytes': 'advanced',
  'write.stagedMemoryBytes': 'advanced',
  'write.flushIntervalMs': 'advanced',
  'write.sweepRows': 'advanced',
  'write.harvestTargetMinutes': 'advanced',
  'sources.mock.enabled': 'advanced',
  'sources.mock.web': 'advanced',
  'sources.mock.tui': 'advanced',
  'sources.mock.api': 'advanced',
  'push.visibility': 'advanced',
  'push.license': 'advanced',

  'version': 'files',
  // Retired keys peasant still reads, to refuse or ignore them.
  'sources.claude.enabled': 'files',
  'sources.claude.paths': 'files',
  'selection.providers': 'files',
  'push.fields.projectHash': 'files',
};

/** The retired keys, listed together in `files` with how peasant treats each. */
export const RETIRED_KEYS: readonly string[] = ['sources.claude.enabled', 'sources.claude.paths', 'selection.providers', 'push.fields.projectHash'];

export function groupOf(key: string): SettingsGroupId {
  return SETTING_GROUP_OF[key] ?? FALLBACK_GROUP;
}

/** The words next to one key. Chrome is lowercase; a value keeps its case. */
export interface KeyCopy {
  label: string;
  help?: string;
  /** The words for each menu value of a choice key. A value with none shows as itself. */
  options?: Readonly<Record<string, string>>;
}

export const KEY_COPY: Readonly<Record<string, KeyCopy>> = {
  'push.sharePreference': {
    label: 'publishing plan',
    help: 'picked at setup. it never publishes on its own.',
    options: { '': 'keep local', 'share-later': 'publish later' },
  },
  'push.autoPublishIntent': {
    label: 'offer automatic publishing',
    help: 'on: select automatic publishing the next time you publish. choosing keep local turns this preference off. nothing publishes until you confirm.',
  },
  'redaction.level': {
    label: 'level',
    help: 'hides secrets, pii, paths and project details. applies to every publish, by hand or automatic.',
  },
  'selection.mode': {
    label: 'index sessions from',
    options: { all: 'all projects', selected: 'selected projects' },
  },
  'selection.autoIngestNewBranches': {
    label: 'include new branches automatically',
    help: 'only in projects you selected in full.',
  },
  // The words of the box beside the list of sessions; setup.test.ts holds them equal.
  'daemon.projectMode': { label: 'automatically import sessions from new projects from now on' },
  'push.fields.gitRemote': { label: 'repository label and git remote url' },
  'push.fields.projectName': { label: 'project name' },
  'push.fields.projectPath': { label: 'project path, if there is no repository label' },
  'push.fields.gitBranch': { label: 'branch name' },
  'push.fields.hostSlug': { label: 'host slug' },
  'display.theme': {
    label: 'terminal theme',
    help: 'the colors peasant uses in the terminal.',
    options: { '': 'follow the terminal' },
  },
  'user.email': { label: 'your email', help: 'empty uses your git email.' },
  'village.url': { label: 'peasant online address', help: 'where peasant publishes. empty uses the default.' },
  'push.method': {
    label: 'what peasant village push sends',
    options: { all: 'all sessions', 'by-source': 'by source' },
  },
  'push.sources': {
    label: 'sources for by source',
    help: 'the tools peasant village push reads when it sends by source. separate them with commas.',
  },
  'push.concurrency': { label: 'parallel uploads', help: 'empty uses half your cpu cores.' },
  'output.stalenessThresholdSec': { label: 're-import after, in seconds' },
  'output.basePath': { label: 'import folder' },
  'push.visibility': { label: 'default visibility' },
  'push.license': { label: 'default license', options: { '': 'none' } },
};

/** The copy for a key, or the key itself for one this page has no words for. */
export function copyOf(key: string): KeyCopy {
  return KEY_COPY[key] ?? { label: key };
}

/** The words for one menu value of a choice key. */
export function optionLabel(key: string, option: string): string {
  return KEY_COPY[key]?.options?.[option] ?? (option === '' ? 'not set' : option);
}

/**
 * The value a row shows: what applies (`effective`), so an unset key never
 * reads as off or blank when its default is on or filled. It falls back to the
 * file's value only when nothing applies.
 */
export function shownValue(setting: LocalSetting): unknown {
  return setting.effective ?? setting.value ?? null;
}

/** A key's value as words, for a row that shows it without a control. */
export function describeValue(setting: LocalSetting): string {
  const value = shownValue(setting);
  if (value === null || value === undefined) return 'not set';
  switch (setting.kind) {
    case LocalSettingKind.Boolean:
      return value ? 'on' : 'off';
    case LocalSettingKind.Choice:
      return optionLabel(setting.key, String(value));
    case LocalSettingKind.StringList:
      return Array.isArray(value) && value.length > 0 ? value.join(', ') : 'none';
    case LocalSettingKind.Structured:
      if (Array.isArray(value)) return value.length === 0 ? 'none' : `${value.length} ${value.length === 1 ? 'entry' : 'entries'}`;
      if (value && typeof value === 'object') {
        const size = Object.keys(value).length;
        return size === 0 ? 'none' : `${size} ${size === 1 ? 'entry' : 'entries'}`;
      }
      return String(value);
    default:
      return String(value) === '' ? 'not set' : String(value);
  }
}

/** What `daemon.projectMode` holds: whether projects that appear later are imported. */
export const ProjectMode = {
  ChosenOnly: closed('opt-in', 'only what was chosen'),
  NewOnesToo: closed('opt-out', 'new projects too'),
} as const;

/** What `selection.mode` holds when sessions were chosen; anything else imports every project. */
export const SelectionMode = {
  Selected: closed('selected', 'the chosen sessions'),
} as const;

/** Whether no sessions were chosen, so every project is imported. */
export function importsEveryProject(mode: LocalSetting | undefined): boolean {
  return mode === undefined || shownValue(mode) !== SelectionMode.Selected.wire;
}

/** Whether `daemon.projectMode` asks for projects that appear later. */
export function importsNewProjects(mode: LocalSetting | undefined): boolean {
  return mode !== undefined && shownValue(mode) === ProjectMode.NewOnesToo.wire;
}

/** Whether the file names a value that differs from the one that applies. */
export function overridden(setting: LocalSetting): boolean {
  if (setting.value === null || setting.value === undefined) return false;
  return JSON.stringify(setting.value) !== JSON.stringify(setting.effective);
}


/** A source harness's keys: `sources.<harness>.enabled` and `.paths`. */
export function sourceHarnesses(settings: readonly LocalSetting[]): string[] {
  const harnesses: string[] = [];
  for (const setting of settings) {
    const match = /^sources\.([^.]+)\.enabled$/.exec(setting.key);
    // The retired and development sources are read-only; they are not tools to read from.
    if (match && setting.editable && match[1] !== 'mock') harnesses.push(match[1]);
  }
  return harnesses;
}
