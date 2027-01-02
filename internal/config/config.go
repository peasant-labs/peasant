// Package config parses and validates YAML configuration for the peasant ingest pipeline.
//
// If no config file exists, Load returns sensible defaults rather than creating a
// file automatically. Users should run `peasant kickstart` to generate an initial config.
//
// CLI note: --source-path replaces (not appends to) config paths. --force and
// --include-active are separate runtime flags handled in the CLI layer (S10); they
// are not stored in this config struct.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp/syntax"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

// SaveAtomic validates and atomically replaces the configuration at path.
// The temporary file is created beside the destination so rename cannot cross
// filesystem boundaries. Callers must pass the exact path selected by the user.
func SaveAtomic(path string, cfg *Config) error {
	if path == "" {
		return fmt.Errorf("config save: destination path is empty while preparing an atomic configuration replacement; no file was changed; pass the resolved --config or --config-dir path and retry")
	}
	if cfg == nil {
		return fmt.Errorf("config save: configuration is nil while preparing %q; no file was changed; load or construct a valid configuration and retry", path)
	}

	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("config save: marshal configuration for %q before atomic replacement: %w; no file was changed; correct the unsupported configuration value and retry", path, err)
	}
	return SaveAtomicYAML(path, data)
}

// SaveAtomicYAML validates a configuration document with Parse and atomically
// replaces the file at path with it, byte for byte. It is SaveAtomic for a
// caller that edits the document rather than the Config, so the keys the file
// does not name stay unnamed and its comments survive. A document Parse
// refuses changes nothing.
func SaveAtomicYAML(path string, data []byte) error {
	if path == "" {
		return fmt.Errorf("config save: destination path is empty while preparing an atomic configuration replacement; no file was changed; pass the resolved --config or --config-dir path and retry")
	}
	if _, err := Parse(data); err != nil {
		return fmt.Errorf("config save: validate serialized configuration for %q before atomic replacement: %w; no file was changed; correct the reported field and retry", path, err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, defaults.PublicDirPerm); err != nil {
		return fmt.Errorf("config save: create destination directory %q before writing %q: %w; no file was changed; fix directory ownership or permissions and retry", dir, path, err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("config save: create temporary file beside %q during atomic replacement: %w; no file was changed; fix directory ownership or free space and retry", path, err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		_ = tmp.Close()
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(defaults.PublicFilePerm); err != nil {
		return fmt.Errorf("config save: set permissions on temporary file %q for %q: %w; the destination was not changed; fix filesystem permission support and retry", tmpPath, path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("config save: write temporary file %q for %q: %w; the destination was not changed; free disk space or repair the filesystem and retry", tmpPath, path, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("config save: sync temporary file %q for %q before replacement: %w; the destination was not changed; repair the filesystem and retry", tmpPath, path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config save: close temporary file %q for %q before replacement: %w; the destination was not changed; repair the filesystem and retry", tmpPath, path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("config save: atomically replace %q from temporary file %q: %w; the previous destination remains available; fix destination permissions and retry", path, tmpPath, err)
	}
	committed = true

	return syncSavedConfigDir(dir, path)
}

// SelectionMatcher compiles the persisted selection through the canonical
// matcher used by ingest, push, discovery lists, and prune. The project mode is
// part of it: at discovery, opt-out takes in projects that were on no list yet.
func (c *Config) SelectionMatcher() ingest.SelectionMatcher {
	matcher := CompileSelectionMatcher(c.Selection)
	if c.Daemon.ImportsNewProjects() {
		return matcher.ImportingNewProjects()
	}
	return matcher
}

// CompileSelectionMatcher compiles a selection without requiring a full Config.
func CompileSelectionMatcher(selection SelectionConfig) ingest.SelectionMatcher {
	b := ingest.NewSelectionMatcherBuilder()
	if selection.KnownProjects != nil {
		known := make([]ingest.KnownProject, len(*selection.KnownProjects))
		for index, project := range *selection.KnownProjects {
			known[index] = ingest.KnownProject{
				Repository: ingest.RepositoryCohortKey(project.Repository),
				GitRemotes: project.GitRemotes, FirstCommits: project.FirstCommits, ClonePaths: project.ClonePaths, Sessions: project.Sessions, UnreadFolders: project.UnreadFolders,
			}
		}
		b.SetKnownProjects(known)
	}
	for harness, selected := range selection.Harnesses {
		b.AddHarness(harness)
		for _, project := range selected.Projects {
			b.AddProjectWithClonePaths(harness, project.GitRemote, project.Name, project.ClonePaths, project.Branches...)
		}
		for _, sessionID := range selected.Sessions {
			b.AddSession(harness, sessionID)
		}
		if selection.Mode == SelectionModeSelected {
			for _, excluded := range selected.Exclusions.Branches {
				b.AddBranchExclusion(harness, excluded.ClonePath, excluded.Branches...)
			}
			for _, sessionID := range selected.Exclusions.Sessions {
				b.AddSessionExclusion(harness, sessionID)
			}
		}
	}
	return b.Build()
}

// MockDataStoreOptions holds the parsed components and sections to mock.
type MockDataStoreOptions struct {
	Components map[defaults.MockComponent]bool
	Sections   map[defaults.MockSection]bool
	// Disable is set when the caller explicitly passed "none", meaning mock
	// mode should be turned off entirely regardless of config.yaml.
	Disable bool
}

func (o *MockDataStoreOptions) HasComponent(c defaults.MockComponent) bool {
	if o == nil {
		return false
	}
	return o.Components[c]
}

func (o *MockDataStoreOptions) HasSection(s defaults.MockSection) bool {
	if o == nil {
		return false
	}
	return o.Sections[s]
}

func (o *MockDataStoreOptions) String() string {
	if o == nil {
		return ""
	}
	var parts []string
	for c := range o.Components {
		parts = append(parts, string(c))
	}
	for s := range o.Sections {
		parts = append(parts, string(s))
	}
	return strings.Join(parts, ",")
}

// ApplyMockOverrides updates the mock config based on CLI flags.
// CLI flags REPLACE configured sections for the component.
// Passing opts.Disable = true (from --mock-data-store=none) turns off mock mode entirely.
func (cfg *Config) ApplyMockOverrides(opts *MockDataStoreOptions, component defaults.MockComponent) {
	if opts == nil {
		return
	}
	// Explicit disable: --mock-data-store=none turns off mock mode regardless of config.yaml.
	if opts.Disable {
		cfg.Sources.Mock.Enabled = false
		return
	}
	// Any non-disable flag enables mock mode globally.
	cfg.Sources.Mock.Enabled = true

	// Case 1: Component explicitly mentioned (e.g., --mock-data-store=web).
	// This means ALL sections for this component are mocked.
	if opts.HasComponent(component) {
		switch component {
		case defaults.MockComponents.Web:
			cfg.Sources.Mock.Web = nil
		case defaults.MockComponents.TUI:
			cfg.Sources.Mock.TUI = nil
		case defaults.MockComponents.API:
			cfg.Sources.Mock.API = nil
		}
		return
	}

	// Case 2: Specific sections mentioned (e.g., --mock-data-store=dashboard,sessions).
	// These REPLACE the configured sections for THIS component.
	if len(opts.Sections) > 0 {
		sections := make([]defaults.MockSection, 0, len(opts.Sections))
		for s := range opts.Sections {
			sections = append(sections, s)
		}
		switch component {
		case defaults.MockComponents.Web:
			cfg.Sources.Mock.Web = sections
		case defaults.MockComponents.TUI:
			cfg.Sources.Mock.TUI = sections
		case defaults.MockComponents.API:
			cfg.Sources.Mock.API = sections
		}
	}
}

// PushMethod controls which sessions peasant push uploads.
type PushMethod string

const (
	// PushMethodAll uploads all unpushed sessions.
	PushMethodAll PushMethod = "all"
	// PushMethodBySource uploads sessions filtered to configured source providers.
	PushMethodBySource PushMethod = "by-source"
	// PushMethodIndividual requires interactive session selection (not yet implemented).
	PushMethodIndividual PushMethod = "individual"
)

// String implements fmt.Stringer.
func (m PushMethod) String() string { return string(m) }

// IsValid reports whether the PushMethod is a known value.
func (m PushMethod) IsValid() bool { return slices.Contains(AllPushMethods, m) }

// AllPushMethods are the push methods a stored configuration may carry.
var AllPushMethods = []PushMethod{PushMethodAll, PushMethodBySource, PushMethodIndividual}

// OfferedPushMethods are the push methods a user may choose. Individual is
// accepted in a stored configuration but not offered: every push without
// --source-harness refuses it, a git hook's push included.
var OfferedPushMethods = []PushMethod{PushMethodAll, PushMethodBySource}

// SharePreference records the user's chosen publication intent. It is a stored
// preference only: peasant never publishes on its own, and kickstart in
// particular publishes nothing when it runs or when it finishes. Sharing always
// happens later as a separate, explicit `peasant village push`.
type SharePreference string

const (
	// SharePreferenceKeepLocal records that transcripts should stay on this
	// machine until the user explicitly publishes. It is the safe default and,
	// like the "no license" default, is the zero value: an omitted or empty
	// stored preference means keep-local, so configs written before this
	// preference existed already read as keep-local and are never rewritten.
	SharePreferenceKeepLocal SharePreference = ""
	// SharePreferenceShareLater records that the user intends to publish later
	// with an explicit push. It still publishes nothing on its own.
	SharePreferenceShareLater SharePreference = "share-later"
)

// String implements fmt.Stringer.
func (p SharePreference) String() string { return string(p) }

// IsValid reports whether the SharePreference is a known value. The empty value
// is valid and denotes keep-local.
func (p SharePreference) IsValid() bool { return slices.Contains(AllSharePreferences, p) }

// AllSharePreferences is the closed set of publication preferences.
var AllSharePreferences = []SharePreference{SharePreferenceKeepLocal, SharePreferenceShareLater}

// AutoPublishIntended reports whether the user asked to publish automatically
// and still plans to publish. Keep-local wins: an intent stored beside a
// keep-local preference is not an intent, so the two never hold together
// whichever of them was written last.
func (p PushConfig) AutoPublishIntended() bool {
	return p.AutoPublishIntent && p.SharePreference == SharePreferenceShareLater
}

// Visibility controls the default visibility for pushed transcripts.
// Type alias for schema.Visibility — single source of truth in the
// github.com/peasant-labs/schema module.
type Visibility = schema.Visibility

const (
	// VisibilityPublic makes pushed transcripts visible to anyone.
	VisibilityPublic = schema.VisibilityPublic
	// VisibilityPrivate makes pushed transcripts visible only to the owner.
	VisibilityPrivate = schema.VisibilityPrivate
	// VisibilityGroup makes pushed transcripts visible to group members.
	VisibilityGroup = schema.VisibilityGroup
	// VisibilityShared is a deprecated alias for VisibilityGroup.
	// Deprecated: Use VisibilityGroup instead.
	VisibilityShared = schema.VisibilityGroup
)

// License is the default content license applied to pushed transcripts.
// Type alias for schema.License — single source of truth in the
// github.com/peasant-labs/schema module.
type License = schema.License

const (
	// LicenseCC0 dedicates the transcript to the public domain (CC0-1.0).
	LicenseCC0 = schema.LicenseCC0
	// LicenseCCBY licenses under Creative Commons Attribution (CC-BY-4.0).
	LicenseCCBY = schema.LicenseCCBY
	// LicenseCCBYSA licenses under CC Attribution-ShareAlike (CC-BY-SA-4.0).
	LicenseCCBYSA = schema.LicenseCCBYSA
)

// PushFieldVisibility controls which RAW-identity metadata fields are included in
// either part of a multipart publication. GitBranch and HostSlug are plain
// booleans that default to false (user must opt-in to share). GitRemote,
// ProjectPath, and ProjectName are tri-state: an absent YAML key defaults to
// true (peasant sends the repository label plus the git remote URL by
// default; see config.ProjectIdentitySentence), while an explicit `false`
// withholds the field. Call Resolve to read the effective plain-bool values.
//
// NOTE: project.hash is NOT gated here. It is a per-installation salted
// HMAC-SHA256 (non-correlatable across users) and is ALWAYS sent, so the village
// can group a single user's sessions by project without recovering any
// plaintext. The deprecated `projectHash` key is parsed (ProjectHashLegacy) only
// to emit a one-line deprecation note; it never gates anything.
type PushFieldVisibility struct {
	// GitRemote controls whether git remote URL is included. Tri-state:
	// nil (key absent) defaults to true; an explicit value is kept.
	GitRemote *bool `yaml:"gitRemote"`
	// GitBranch controls whether branch name is included. Default: false — may contain feature descriptions.
	GitBranch bool `yaml:"gitBranch"`
	// ProjectPath controls whether local project path is included. Tri-state:
	// nil (key absent) defaults to true; an explicit value is kept.
	ProjectPath *bool `yaml:"projectPath"`
	// HostSlug controls whether host slug is included. Default: false — for tracked projects, IS the git remote in slug form.
	HostSlug bool `yaml:"hostSlug"`
	// ProjectName controls whether the project name is included. Tri-state:
	// nil (key absent) defaults to true; an explicit value is kept.
	ProjectName *bool `yaml:"projectName"`
	// ProjectHashLegacy is a PARSE-ONLY presence flag for the deprecated
	// `push.fields.projectHash` key. nil = key absent. It NEVER gates the hash
	// (project.hash is always sent); it exists solely so the push path can emit a
	// one-line stderr deprecation note when a stale config still carries the key.
	// yaml.Unmarshal is non-strict, so an absent key leaves this nil.
	ProjectHashLegacy *bool `yaml:"projectHash"`
}

// PushFields is the resolved, plain-bool form of PushFieldVisibility produced
// by Resolve. Every field here is a definite yes/no — the tri-state
// absent-defaults-to-true resolution has already happened, so a consumer
// never has to reason about nil.
type PushFields struct {
	GitRemote   bool
	GitBranch   bool
	ProjectPath bool
	HostSlug    bool
	ProjectName bool
}

// Resolve returns the effective plain-bool field visibility: an absent
// GitRemote, ProjectPath, or ProjectName key (nil) resolves to true (peasant
// sends the repository label and the git remote URL by default); an explicit
// value is kept as given. GitBranch and HostSlug pass through unchanged.
func (f PushFieldVisibility) Resolve() PushFields {
	return PushFields{
		GitRemote:   resolveTriState(f.GitRemote, true),
		GitBranch:   f.GitBranch,
		ProjectPath: resolveTriState(f.ProjectPath, true),
		HostSlug:    f.HostSlug,
		ProjectName: resolveTriState(f.ProjectName, true),
	}
}

// resolveTriState returns fallback when value is absent (nil), else the
// explicit value it points to.
func resolveTriState(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

// HasDeprecatedProjectHashKey reports whether the loaded config carried the
// deprecated `push.fields.projectHash` key. Used by the push path to emit a
// one-line deprecation note. It never affects what is sent.
func (f PushFieldVisibility) HasDeprecatedProjectHashKey() bool {
	return f.ProjectHashLegacy != nil
}

// DefaultPushFieldVisibility returns the tri-state defaults: GitRemote,
// ProjectPath, and ProjectName are left absent (nil), which Resolve treats as
// on — peasant sends the repository label and the git remote URL by default.
// GitBranch and HostSlug stay off until the user opts in.
func DefaultPushFieldVisibility() PushFieldVisibility {
	return PushFieldVisibility{
		GitRemote:   nil,
		GitBranch:   false,
		ProjectPath: nil,
		HostSlug:    false,
		ProjectName: nil,
	}
}

// PushConfig controls the peasant push command behavior.
type PushConfig struct {
	// Method controls which sessions are selected for upload.
	Method PushMethod `yaml:"method"`
	// Sources lists the provider names used when Method is PushMethodBySource.
	Sources []string `yaml:"sources,omitempty"`
	// Visibility is the default visibility a transcript's first publication
	// opens at. An update of a published transcript keeps the audience it has
	// on the village.
	Visibility Visibility `yaml:"visibility"`
	// SharePreference records whether the user wants to keep transcripts local
	// or intends to publish later. Chosen during kickstart. Empty is treated as
	// keep-local. It is a stored preference only and never triggers a publish.
	SharePreference SharePreference `yaml:"sharePreference,omitempty"`
	// AutoPublishIntent records the "yes" answer to kickstart's "publish
	// automatically?" question. It is an intent only: it installs no hook,
	// saves no auto-publish rule, and publishes nothing. The rules in
	// hooks.yaml decide what a push publishes. The intent lets the first
	// publish offer auto-publish already ticked. It holds only beside
	// SharePreferenceShareLater; see AutoPublishIntended.
	AutoPublishIntent bool `yaml:"autoPublishIntent,omitempty"`
	// License is the default content license a transcript's first publication
	// carries (chosen during kickstart). An update of a transcript this machine
	// has published to the village account keeps the license it has there;
	// without a local publication receipt for that account an update cannot be
	// told from a first publication and carries this license too. Empty ⇒ no
	// license is sent ⇒ the village stores NULL. Overridable per-run with the
	// --license flag, which also relicenses published transcripts.
	License License `yaml:"license,omitempty"`
	// Fields controls which metadata fields are included in push payloads.
	Fields PushFieldVisibility `yaml:"fields"`
	// Concurrency is the default number of parallel uploads (and the HTTP
	// connection-pool size). 0 (or omitted) means "use the CPU-derived default",
	// max(1, NumCPU/2). The --concurrency CLI flag overrides this value.
	Concurrency int `yaml:"concurrency,omitempty"`
}

// DaemonConfig controls the background daemon behavior.
type DaemonConfig struct {
	// ProjectMode says what happens to a project that appears after the sessions
	// to import were chosen. "opt-in" imports only what was chosen. "opt-out"
	// imports it too, once a list was saved (selection.knownProjects).
	ProjectMode string `yaml:"projectMode"`
}

const (
	// ProjectModeOptIn imports only what was chosen.
	ProjectModeOptIn = "opt-in"
	// ProjectModeOptOut also imports projects that appear later.
	ProjectModeOptOut = "opt-out"
)

// ImportsNewProjects reports whether a project that appears later is imported.
func (d DaemonConfig) ImportsNewProjects() bool { return d.ProjectMode == ProjectModeOptOut }

// Theme selects which terminal color mode the TUI renders in. Its two values
// share their string representation with internal/tui/theme.Mode
// ("dark"/"light"); theme.ModeFromConfig converts a validated Theme's string
// into a theme.Mode at TUI mount.
type Theme string

const (
	// ThemeDark selects dark terminal colors.
	ThemeDark Theme = "dark"
	// ThemeLight selects light terminal colors.
	ThemeLight Theme = "light"
)

// String implements fmt.Stringer.
func (t Theme) String() string { return string(t) }

// IsValid reports whether the Theme is a known value.
func (t Theme) IsValid() bool { return slices.Contains(AllThemes, t) }

// AllThemes is the closed set of terminal themes.
var AllThemes = []Theme{ThemeDark, ThemeLight}

// DisplayConfig controls terminal rendering preferences for the TUI.
type DisplayConfig struct {
	// Theme selects dark or light terminal colors. Empty means nobody chose:
	// the terminal's own background decides. It is left out of a saved file
	// while empty, so a theme in the file is always one a person picked.
	Theme Theme `yaml:"theme,omitempty"`
}

// SelectionMode controls how the ingest pipeline selects sessions.
type SelectionMode string

const (
	// SelectionModeAll ingests everything from enabled providers (no filter).
	SelectionModeAll SelectionMode = "all"
	// SelectionModeSelected ingests only projects/branches/sessions in the allowlist.
	SelectionModeSelected SelectionMode = "selected"
)

// String implements fmt.Stringer.
func (m SelectionMode) String() string { return string(m) }

// IsValid reports whether the SelectionMode is a known value.
func (m SelectionMode) IsValid() bool { return slices.Contains(AllSelectionModes, m) }

// AllSelectionModes is the closed set of selection modes.
var AllSelectionModes = []SelectionMode{SelectionModeAll, SelectionModeSelected}

// ProjectSelection identifies a project by git remote (or project name fallback)
// and optionally restricts ingestion to specific branches.
type ProjectSelection struct {
	// GitRemote is the primary project identifier (e.g., "git@github.com:user/repo.git").
	GitRemote string `yaml:"gitRemote,omitempty"`
	// Name is a fallback identifier when no git remote is available (e.g., local project name).
	// Name-only matching uses the folder basename. ClonePaths supplies exact
	// physical identity when differently located projects share that basename.
	Name string `yaml:"name,omitempty"`
	// ClonePaths lists the resolved absolute physical paths for the local clones
	// selected by this entry. One Git remote can have more than one clone path.
	// Branches applies to every clone path in the entry.
	ClonePaths []string `yaml:"clonePaths,omitempty"`
	// Branches restricts ingestion to specific branches within this project.
	// Empty means all branches are included.
	Branches []string `yaml:"branches,omitempty"`
}

// BranchExclusion identifies branches denied for one exact physical clone.
type BranchExclusion struct {
	// ClonePath is the resolved absolute physical path for the local clone.
	ClonePath string `yaml:"clonePath"`
	// Branches lists exact branch names denied for this clone.
	Branches []string `yaml:"branches"`
}

// SelectionExclusions holds exact denials for one harness.
type SelectionExclusions struct {
	// Branches denies branches only for their exact physical clone path.
	Branches []BranchExclusion `yaml:"branches,omitempty"`
	// Sessions denies exact session IDs for this harness.
	Sessions []string `yaml:"sessions,omitempty"`
}

// SelectionHarnessConfig holds positive selection and exact exclusions for one harness.
type SelectionHarnessConfig struct {
	// Projects lists the allowed projects (by git remote or name).
	Projects []ProjectSelection `yaml:"projects,omitempty"`
	// Sessions lists explicitly allowed session IDs (for session-level picks
	// that don't fit into project grouping).
	Sessions []string `yaml:"sessions,omitempty"`
	// Exclusions lists exact branch and session denials applied after positive
	// selection. Exclusions are valid only in selected mode.
	Exclusions SelectionExclusions `yaml:"exclusions,omitempty"`
}

// KnownProject is one project that was on the list when the sessions to import
// were last saved, chosen or not.
type KnownProject struct {
	// Repository is the key all worktrees of the project share. It is left out for
	// a folder that is no Git repository or was gone, which is known by its path.
	Repository string `yaml:"repository,omitempty"`
	// GitRemotes lists every remote it was seen with, so another clone is not new.
	GitRemotes []string `yaml:"gitRemotes,omitempty"`
	// FirstCommits names the start of its history when it has no remote, so it is
	// not new after it was moved.
	FirstCommits []string `yaml:"firstCommits,omitempty"`
	// ClonePaths lists the folders its sessions worked in.
	ClonePaths []string `yaml:"clonePaths,omitempty"`
	// Sessions lists sessions that name no folder.
	Sessions []string `yaml:"sessions,omitempty"`
	// UnreadFolders lists folders of transcripts that could not be read then. What
	// is in them was on no list, so it is not new either.
	UnreadFolders []string `yaml:"unreadFolders,omitempty"`
}

// SelectionConfig controls which projects, branches, and sessions are ingested.
// Persisted from kickstart wizard selections and used by peasant ingest to filter.
type SelectionConfig struct {
	// Mode controls whether the selection filter is active.
	// "all" means ingest everything; "selected" means apply the allowlist.
	Mode SelectionMode `yaml:"mode"`
	// AutoIngestNewBranches controls whether new branches in fully-selected
	// projects are automatically included in subsequent ingestions.
	AutoIngestNewBranches bool `yaml:"autoIngestNewBranches"`
	// Harnesses maps harness name to its selection allowlist.
	Harnesses map[string]SelectionHarnessConfig `yaml:"harnesses,omitempty"`
	// KnownProjects are the projects that were on the list at the last save. A
	// project that is on it and has no rule was left out, and daemon.projectMode
	// never imports it. Nil means no such list was saved: then nothing counts as
	// new. An empty list means nothing was found.
	KnownProjects *[]KnownProject `yaml:"knownProjects,omitempty"`

	// DeprecatedProviders captures the legacy "selection.providers:" key (renamed to
	// "harnesses" in the bestiary harness migration) so validate() can reject it with
	// remediation rather than silently ignoring it.
	// TEMPORARY (bestiary migration): remove this field and its validate() check at the
	// private->public launch, once no pre-rename installs remain — same lifecycle as
	// Sources.DeprecatedClaude and defaults.LegacyHarness*.
	DeprecatedProviders map[string]SelectionHarnessConfig `yaml:"providers,omitempty"`
}

// Config holds the complete configuration for the peasant ingest pipeline.
type Config struct {
	Version   int             `yaml:"version"`
	User      UserConfig      `yaml:"user"`
	Redaction RedactionConfig `yaml:"redaction"`
	Sources   SourcesConfig   `yaml:"sources"`
	Output    OutputConfig    `yaml:"output"`
	Village   VillageConfig   `yaml:"village"`
	Daemon    DaemonConfig    `yaml:"daemon"`
	Push      PushConfig      `yaml:"push"`
	Selection SelectionConfig `yaml:"selection"`
	Display   DisplayConfig   `yaml:"display,omitempty"`
	// Write carries the write.* budgets the ingest pipeline enforces
	// (batch bounds, per-worker buffers, staged-memory caps, and the
	// flush interval). Unset knobs take the shipped defaults at the
	// effective worker count; see ingest.WriteConfig.
	Write ingest.WriteConfig `yaml:"write"`

	// ClaudeRetentionDays is the Claude Code cleanupPeriodDays value the
	// onboarding flow lets the user choose. It is NOT a peasant setting: it is
	// written to ~/.claude/settings.json by the retention writer, never to
	// config.yaml. The yaml:"-" tag keeps it out of the persisted file while
	// still letting the settings flow carry the choice through its draft to the
	// commit, after which the program hands it to the existing retention writer.
	ClaudeRetentionDays int `yaml:"-"`
}

// VillageConfig holds the village server connection settings.
type VillageConfig struct {
	URL       string `yaml:"url"`
	Connected bool   `yaml:"connected"`
}

// UserConfig identifies the user running the ingest pipeline.
type UserConfig struct {
	Email string `yaml:"email"`
}

// PatternCategory classifies what kind of sensitive data a custom pattern targets.
// The valid values mirror redact.Category but are defined here for config-layer clarity
// and to allow YAML unmarshalling without pulling redact types into YAML tags.
type PatternCategory string

const (
	// CategorySecrets targets API keys, tokens, credentials, and other secret values.
	CategorySecrets PatternCategory = "secrets"
	// CategoryPII targets personally identifiable information (email, phone, SSN, etc.).
	CategoryPII PatternCategory = "pii"
	// CategoryPaths targets filesystem paths that may expose usernames.
	CategoryPaths PatternCategory = "paths"
	// CategoryProject targets project identity such as repository aliases.
	CategoryProject PatternCategory = "project"
)

// String implements fmt.Stringer.
func (p PatternCategory) String() string { return string(p) }

// CustomPattern is a user-defined regex redaction rule that can be specified in config.yaml.
// Each pattern is compiled and validated at config load time (fail-closed).
type CustomPattern struct {
	ID          string          `yaml:"id"`
	Category    PatternCategory `yaml:"category"`
	Pattern     string          `yaml:"pattern"`
	Replacement string          `yaml:"replacement"`
}

// RedactionConfig controls how sensitive data is redacted from transcripts.
type RedactionConfig struct {
	Level          redact.RedactionLevel `yaml:"level"`
	CustomPatterns []CustomPattern       `yaml:"custom_patterns,omitempty"`
}

// UnmarshalYAML refuses a setting this section does not have. The decoder would
// leave it out without a word, so a misspelled custom_patterns would lose the
// person's own patterns. No release ever wrote another setting here.
func (c *RedactionConfig) UnmarshalYAML(node *yaml.Node) error {
	// Decoding first refuses a section that contains itself, which the walk
	// below would follow for ever.
	type fields RedactionConfig
	if err := node.Decode((*fields)(c)); err != nil {
		return err
	}
	if key := unknownRedactionSetting(node); key != nil {
		return unknownRedactionSettingError(key)
	}
	return nil
}

// unknownRedactionSetting is the key of the first setting the redaction section
// does not have, or nil. It follows merged sections, whose settings count too.
func unknownRedactionSetting(node *yaml.Node) *yaml.Node {
	switch node.Kind {
	case yaml.AliasNode:
		return unknownRedactionSetting(node.Alias)
	case yaml.SequenceNode:
		for _, merged := range node.Content {
			if key := unknownRedactionSetting(merged); key != nil {
				return key
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			switch key := node.Content[i]; key.Value {
			case redactionLevelKey, customPatternsKey:
			case "<<":
				if inner := unknownRedactionSetting(node.Content[i+1]); inner != nil {
					return inner
				}
			default:
				return key
			}
		}
	}
	return nil
}

// SourcesConfig defines which conversation harnesses are enabled and where their
// data lives on disk. YAML keys use canonical bestiary.Harness identifiers.
type SourcesConfig struct {
	ClaudeCode     SourceProviderConfig `yaml:"claude-code"`
	OpenCode       SourceProviderConfig `yaml:"opencode"`
	Codex          SourceProviderConfig `yaml:"codex"`
	Cursor         SourceProviderConfig `yaml:"cursor"`
	Strike         SourceProviderConfig `yaml:"strike"`
	Pi             SourceProviderConfig `yaml:"pi"`
	AntigravityCLI SourceProviderConfig `yaml:"antigravity-cli"`

	// deprecatedClaude captures the legacy "claude:" key for error reporting.
	// Parsing errors out if this is set; the field exists only so the YAML
	// decoder will populate it (rather than silently rejecting the key).
	DeprecatedClaude SourceProviderConfig `yaml:"claude"`

	Mock MockConfig `yaml:"mock"`
}

// Provider returns the mutable source configuration for an ingestion harness.
func (s *SourcesConfig) Provider(harness defaults.Harness) (*SourceProviderConfig, bool) {
	switch harness {
	case defaults.HarnessClaudeCode:
		return &s.ClaudeCode, true
	case defaults.HarnessOpenCode:
		return &s.OpenCode, true
	case defaults.HarnessCodex:
		return &s.Codex, true
	case defaults.HarnessCursor:
		return &s.Cursor, true
	case defaults.HarnessStrike:
		return &s.Strike, true
	case defaults.HarnessPi:
		return &s.Pi, true
	case defaults.HarnessAntigravityCLI:
		return &s.AntigravityCLI, true
	default:
		return nil, false
	}
}

// MockConfig controls mock data provider behavior for development/testing.
// Each component field lists sections that should use mock data.
// Example YAML:
//
//	mock:
//	  enabled: true
//	  web: [dashboard, sessions, trends]
//	  tui: [sessions]
//	  api: [sessions]
type MockConfig struct {
	Enabled defaults.MockEnabled   `yaml:"enabled"`
	Web     []defaults.MockSection `yaml:"web,omitempty"`
	TUI     []defaults.MockSection `yaml:"tui,omitempty"`
	API     []defaults.MockSection `yaml:"api,omitempty"`
}

// SourceProviderConfig holds the toggle and raw disk paths for one provider.
// Paths are raw (may contain tildes); callers must expand them via
// ingest.NewResolvedPath before use.
type SourceProviderConfig struct {
	Enabled bool     `yaml:"enabled"`
	Paths   []string `yaml:"paths"`
}

// OutputConfig controls where ingested data is written and when existing output
// is considered stale.
type OutputConfig struct {
	// BasePath is the raw output directory path (may contain tildes).
	BasePath string `yaml:"basePath"`
	// StalenessThresholdSec is the number of seconds after which output is
	// considered stale and eligible for re-ingestion. Defaults to 60.
	StalenessThresholdSec int `yaml:"stalenessThresholdSec"`
}

// BaseConfig returns a Config populated with default values from the defaults
// package. Used by LoadDefaults, Parse, and ftue.Save to eliminate duplication.
func BaseConfig() *Config {
	return &Config{
		Version:   defaults.ConfigVersion,
		Redaction: RedactionConfig{Level: redact.Standard},
		Sources: SourcesConfig{
			Pi: SourceProviderConfig{Enabled: true, Paths: []string{defaults.DefaultPiPath.String()}},
			ClaudeCode: SourceProviderConfig{
				Enabled: true,
				Paths:   []string{defaults.DefaultClaudePath.String()},
			},
			OpenCode: SourceProviderConfig{
				Enabled: true,
				Paths:   []string{defaults.DefaultOpenCodePath.String()},
			},
			Codex: SourceProviderConfig{
				Enabled: true,
				Paths:   []string{defaults.DefaultCodexPath.String()},
			},
			Cursor: SourceProviderConfig{
				Enabled: true,
				Paths:   []string{defaults.DefaultCursorPath.String()},
			},
			Strike: SourceProviderConfig{
				Enabled: false,
				Paths:   []string{defaults.DefaultStrikePath.String()},
			},
			AntigravityCLI: SourceProviderConfig{
				Enabled: true,
				Paths:   []string{defaults.DefaultAntigravityCLIPath.String()},
			},
			Mock: MockConfig{
				Enabled: defaults.DefaultMockEnabled,
				Web:     defaults.DefaultMockWebSections,
				TUI:     defaults.DefaultMockTUISections,
				API:     defaults.DefaultMockAPISections,
			},
		},
		Output: OutputConfig{
			BasePath:              defaults.ResolveOutputBasePath().String(),
			StalenessThresholdSec: defaults.ConfigStalenessThresholdSec,
		},
		Village: VillageConfig{
			URL: defaults.DefaultVillageURL.String(),
		},
		Daemon: DaemonConfig{
			ProjectMode: ProjectModeOptIn,
		},
		Push: PushConfig{
			Method:          PushMethodAll,
			Visibility:      VisibilityPrivate,
			SharePreference: SharePreferenceKeepLocal,
			Fields:          DefaultPushFieldVisibility(),
		},
		Selection: SelectionConfig{
			Mode:                  SelectionModeAll,
			AutoIngestNewBranches: true,
		},
		// The write budgets resolve to the shipped defaults at load: scalar
		// knobs are filled here, and the staged-memory cap (which depends on
		// the run's effective worker count) derives at the use sites, so a
		// saved file never pins another machine's worker count.
		Write: defaultWriteConfig(),
	}
}

// defaultWriteConfig fills the write.* scalar knobs with the shipped
// defaults, leaving the staged-memory cap unset so it derives from the run's
// effective worker count at the use sites. A saved file therefore never pins
// another machine's worker count.
func defaultWriteConfig() ingest.WriteConfig {
	cfg := ingest.DefaultWriteConfig(1)
	cfg.StagedMemoryBytes = 0
	return cfg
}

// Load reads the YAML config file at path, validates it, and returns the result.
//
// If path is empty or the file does not exist, Load returns LoadDefaults without
// an error. If path does not exist but a sibling config.toml exists, Load
// migrates the TOML to YAML automatically before reading.
//
// Users who want a config file should run `peasant kickstart`.
func Load(path string, fs ingest.FileSystem, git ingest.GitResolver) (*Config, error) {
	return load(path, fs, git, true)
}

// LoadForBrowsing validates all configuration except the ingestion selector.
// Stored browsing is independent of selection. Preserve the raw selector so
// publication metadata can refuse invalid policy rather than inventing consent.
// Ingest, push, prune and configuration writes must continue to use strict Load.
func LoadForBrowsing(path string, fs ingest.FileSystem, git ingest.GitResolver) (*Config, error) {
	return load(path, fs, git, false)
}

// LoadForHarnessOnly supplies a selected native harness's documented default
// before the ordinary strict ingestion validation runs.
func LoadForHarnessOnly(path string, fs ingest.FileSystem, git ingest.GitResolver, harness defaults.Harness) (*Config, error) {
	return loadWithSourceFallback(path, fs, git, true, &harness)
}

func load(path string, fs ingest.FileSystem, git ingest.GitResolver, selectionRequired bool) (*Config, error) {
	return loadWithSourceFallback(path, fs, git, selectionRequired, nil)
}

func loadWithSourceFallback(path string, fs ingest.FileSystem, git ingest.GitResolver, selectionRequired bool, harnessOnly *defaults.Harness) (*Config, error) {
	if path == "" {
		return LoadDefaults(context.Background(), git), nil
	}

	data, err := fs.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Check for a config.toml sibling and migrate if present.
			// Use fs.Stat (not os.Stat) so this works with MemFS in tests.
			ext := filepath.Ext(path)
			tomlPath := strings.TrimSuffix(path, ext) + ".toml"
			if _, statErr := fs.Stat(tomlPath); statErr == nil {
				if migErr := MigrateTOML(tomlPath, path); migErr != nil {
					return nil, migErr
				}
				// Re-read the now-created YAML file.
				data, err = fs.ReadFile(path)
				if err != nil {
					return nil, fmt.Errorf("config: read migrated %q: %w", path, err)
				}
				return parseWithSourceFallback(data, selectionRequired, harnessOnly)
			}
			return LoadDefaults(context.Background(), git), nil
		}
		return nil, fmt.Errorf("config: read %q: %w", path, err)
	}

	return parseWithSourceFallback(data, selectionRequired, harnessOnly)
}

// LoadDefaults returns a Config populated with sensible production defaults.
// The user.email field is auto-detected from git config --global user.email when
// git is non-nil; if the lookup fails the field is left empty.
func LoadDefaults(ctx context.Context, git ingest.GitResolver) *Config {
	cfg := BaseConfig()

	email := ""
	if git != nil {
		if e, err := git.UserEmail(ctx); err == nil {
			email = e
		}
	}
	cfg.User = UserConfig{Email: email}

	return cfg
}

// Parse decodes raw YAML bytes into a Config, applies missing-field defaults, and
// validates the result. Returns an error if any field fails validation.
func Parse(data []byte) (*Config, error) {
	return parse(data, true)
}

// ParseForBrowsing is Parse without the selection check, as LoadForBrowsing is
// Load without it.
func ParseForBrowsing(data []byte) (*Config, error) {
	return parse(data, false)
}

// ParseForHarnessOnly is the non-writing counterpart used by dry runs.
func ParseForHarnessOnly(data []byte, harness defaults.Harness) (*Config, error) {
	return parseWithSourceFallback(data, true, &harness)
}

func parse(data []byte, selectionRequired bool) (*Config, error) {
	return parseWithSourceFallback(data, selectionRequired, nil)
}

func parseWithSourceFallback(data []byte, selectionRequired bool, harnessOnly *defaults.Harness) (*Config, error) {
	cfg := BaseConfig()

	if err := requireOneDocument(data); err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, yamlError(err)
	}
	if harnessOnly != nil {
		fallback, known := defaults.SourcePathFor(*harnessOnly)
		if !known {
			return nil, fmt.Errorf("config: harness-only source %q has no documented default path", *harnessOnly)
		}
		if provider, ok := cfg.Sources.Provider(*harnessOnly); ok && len(provider.Paths) == 0 {
			provider.Paths = []string{fallback.String()}
		}
	}

	if err := validate(cfg, selectionRequired); err != nil {
		return nil, err
	}

	return cfg, nil
}

// CustomPatternsToUserPatterns converts []CustomPattern from config into []redact.UserPattern
// suitable for passing to redact.NewRedactor. Each pattern is validated:
//   - ID must be non-empty
//   - Category must be a known redact.Category value (cast + IsValid check)
//   - Pattern must be a non-empty, valid regular expression
//
// Returns an error on the first invalid pattern (fail-closed). The error names the pattern by
// its place in the list and never quotes it: a pattern, or a category typed in its place, can
// be the very words the person wants hidden. Safe to call from cmd/peasant.
func CustomPatternsToUserPatterns(patterns []CustomPattern) ([]redact.UserPattern, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	out := make([]redact.UserPattern, 0, len(patterns))
	for i, p := range patterns {
		if p.ID == "" {
			return nil, fmt.Errorf("config: redaction.custom_patterns: pattern %d has no id", i+1)
		}
		cat := redact.Category(p.Category)
		if !cat.IsValid() {
			problem := "an unknown category"
			if p.Category == "" {
				problem = "no category"
			}
			return nil, fmt.Errorf("config: redaction.custom_patterns: pattern %d has %s (use %s, %s, %s or %s)",
				i+1, problem, CategorySecrets, CategoryPII, CategoryPaths, CategoryProject)
		}
		if p.Pattern == "" {
			return nil, fmt.Errorf("config: your %s custom pattern doesn't say what to hide. Add a pattern to it", ordinal(i+1))
		}
		// Deliberately keep the stdlib parser: the pinned redact executor uses
		// stdlib regexp, which rejects RE2-only syntax such as \C. regexp.Compile's
		// accept set is syntax.Parse with Perl flags: simplifying the parsed tree
		// and syntax.Compile add no errors. Remove when redact uses go-re2.
		if _, err := syntax.Parse(p.Pattern, syntax.Perl); err != nil {
			// The code is fixed text. The error itself quotes the pattern.
			detail := ""
			var syntaxErr *syntax.Error
			if errors.As(err, &syntaxErr) {
				detail = ": " + syntaxErr.Code.String()
			}
			return nil, fmt.Errorf("config: redaction.custom_patterns: pattern %d is not a valid regular expression%s", i+1, detail)
		}
		out = append(out, redact.UserPattern{
			ID:          p.ID,
			Category:    cat,
			Pattern:     p.Pattern,
			Replacement: p.Replacement,
		})
	}
	return out, nil
}

// ordinal writes a place in a list as a person says it, such as 1st or 12th.
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

// validate checks configuration constraints, deferring only selection for browsing.
func validate(cfg *Config, selectionRequired bool) error {
	if cfg.Version != defaults.ConfigVersion {
		return fmt.Errorf("config: unsupported config version %d (only version %d is supported)", cfg.Version, defaults.ConfigVersion)
	}

	// Parsing and OFFERING are separate steps on purpose. An unrecognised value is
	// a typo and fails here. A recognised value this version no longer offers -
	// today, minimal - still parses, because an existing configuration carrying it
	// must keep working: ResolveRedactionPolicy raises it and discloses the change.
	// Refusing it here would dead-end its owner at load time, before any surface
	// could explain the remedy.
	if !cfg.Redaction.Level.IsValid() {
		return fmt.Errorf("config: unknown redaction level %q (the level this version offers is %s)",
			cfg.Redaction.Level, RedactionLevelMenu())
	}

	if cfg.Output.StalenessThresholdSec < 0 {
		return fmt.Errorf("config: stalenessThresholdSec must be >= 0, got %d", cfg.Output.StalenessThresholdSec)
	}

	// The legacy "claude:" key is no longer accepted. If the user's config still
	// uses it, error out with clear remediation rather than silently mapping it.
	if cfg.Sources.DeprecatedClaude.Enabled || len(cfg.Sources.DeprecatedClaude.Paths) > 0 {
		return fmt.Errorf(
			"config: sources.claude is no longer accepted (the harness was renamed to %q).\n"+
				"  What this means: peasant will not ingest any Claude Code sessions until the config is updated.\n"+
				"  How to fix: in your config.yaml, rename the YAML key from `claude:` to `claude-code:`.\n"+
				"  Example:\n"+
				"    sources:\n"+
				"      claude-code:    # was 'claude'\n"+
				"        enabled: true\n"+
				"        paths: [~/.claude/projects]",
			defaults.HarnessClaudeCode,
		)
	}

	if cfg.Sources.ClaudeCode.Enabled && len(cfg.Sources.ClaudeCode.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessClaudeCode)
	}

	if cfg.Sources.OpenCode.Enabled && len(cfg.Sources.OpenCode.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessOpenCode)
	}

	if cfg.Sources.Codex.Enabled && len(cfg.Sources.Codex.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessCodex)
	}

	if cfg.Sources.Cursor.Enabled && len(cfg.Sources.Cursor.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessCursor)
	}

	if cfg.Sources.Strike.Enabled && len(cfg.Sources.Strike.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessStrike)
	}
	if cfg.Sources.Pi.Enabled && len(cfg.Sources.Pi.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessPi)
	}
	if cfg.Sources.AntigravityCLI.Enabled && len(cfg.Sources.AntigravityCLI.Paths) == 0 {
		return fmt.Errorf("config: enabled source %q must have at least one path", defaults.HarnessAntigravityCLI)
	}

	// Validate mock section values when mock is enabled.
	if cfg.Sources.Mock.Enabled {
		for _, s := range cfg.Sources.Mock.Web {
			if !defaults.IsValidMockSection(s) {
				return fmt.Errorf("config: unknown mock.web section %q (valid: %v)", s, defaults.AllMockSections)
			}
		}
		for _, s := range cfg.Sources.Mock.TUI {
			if !defaults.IsValidMockSection(s) {
				return fmt.Errorf("config: unknown mock.tui section %q (valid: %v)", s, defaults.AllMockSections)
			}
		}
		for _, s := range cfg.Sources.Mock.API {
			if !defaults.IsValidMockSection(s) {
				return fmt.Errorf("config: unknown mock.api section %q (valid: %v)", s, defaults.AllMockSections)
			}
		}
	}

	// Validate custom patterns at load time (fail-closed), then their IDs
	// against each other.
	if _, err := CustomPatternsToUserPatterns(cfg.Redaction.CustomPatterns); err != nil {
		return err
	}
	seen := make(map[string]int, len(cfg.Redaction.CustomPatterns))
	for i, p := range cfg.Redaction.CustomPatterns {
		if first, duplicate := seen[p.ID]; duplicate {
			return fmt.Errorf("config: redaction.custom_patterns: patterns %d and %d have the same id", first, i+1)
		}
		seen[p.ID] = i + 1
	}

	// Validate push config.
	if cfg.Push.Method != "" && !cfg.Push.Method.IsValid() {
		return fmt.Errorf("config: unknown push.method %q (valid: all, by-source, individual)", cfg.Push.Method)
	}
	// "shared" is no longer accepted — require users to update their config explicitly.
	if cfg.Push.Visibility == "shared" {
		return fmt.Errorf("config: push.visibility %q is no longer valid; use %q instead", "shared", "group")
	}
	if cfg.Push.Visibility != "" && !cfg.Push.Visibility.IsValid() {
		return fmt.Errorf("config: unknown push.visibility %q (valid: public, private, group)", cfg.Push.Visibility)
	}
	if cfg.Push.License != "" && !cfg.Push.License.IsValid() {
		return fmt.Errorf("config: unknown push.license %q (valid: %s)", cfg.Push.License, schema.LicenseMenu())
	}
	if cfg.Push.SharePreference != "" && !cfg.Push.SharePreference.IsValid() {
		return fmt.Errorf("config: unknown push.sharePreference %q (valid: %q for keep-local, or %q)",
			cfg.Push.SharePreference, SharePreferenceKeepLocal, SharePreferenceShareLater)
	}
	if cfg.Push.Method == PushMethodBySource && len(cfg.Push.Sources) == 0 {
		return fmt.Errorf("config: push.method is %q but push.sources is empty", PushMethodBySource)
	}
	if cfg.Village.Connected && cfg.Village.URL == "" {
		return fmt.Errorf("config: village.connected is true but village.url is empty")
	}

	if selectionRequired {
		if err := ValidateSelection(cfg.Selection); err != nil {
			return err
		}
	}

	// Validate display config.
	if cfg.Display.Theme != "" && !cfg.Display.Theme.IsValid() {
		return fmt.Errorf("config: unknown display.theme %q (valid: dark, light)", cfg.Display.Theme)
	}

	// Validate the write budgets at the run's worker estimate. Unset knobs
	// take the shipped defaults and the staged-memory cap derives, so a bad
	// write.* section fails here, before the first session is read, rather
	// than mid-harvest. The pipeline re-resolves at its own effective worker
	// count, which only tightens the derived cap.
	if err := cfg.Write.WithDefaults(runtime.NumCPU()).Validate(); err != nil {
		return err
	}
	return nil
}

// ValidateSelection checks the persisted ingestion policy without changing it.
// Publication metadata uses the same boundary as strict configuration loading.
func ValidateSelection(selection SelectionConfig) error {
	if selection.Mode != "" && !selection.Mode.IsValid() {
		return fmt.Errorf("config: unknown selection.mode %q (valid: all, selected)", selection.Mode)
	}
	// The legacy "selection.providers:" key was renamed to "selection.harnesses:" in
	// the bestiary harness migration. Reject it with remediation rather than silently
	// ignoring it (consistent with the sources.claude rejection above).
	// TEMPORARY (bestiary migration): remove this check at the private->public launch.
	if len(selection.DeprecatedProviders) > 0 {
		return fmt.Errorf(
			"config: selection.providers is no longer accepted (renamed to selection.harnesses).\n" +
				"  What this means: peasant will not apply your selection allowlist until the config is updated.\n" +
				"  How to fix: in your config.yaml, rename the YAML key `providers:` under `selection:` to `harnesses:`.\n" +
				"  Example:\n" +
				"    selection:\n" +
				"      harnesses:    # was 'providers'\n" +
				"        claude-code:\n" +
				"          projects: [...]")
	}
	if err := validateKnownProjects(selection.KnownProjects); err != nil {
		return err
	}
	return validateSelectionExclusions(selection)
}

// validateKnownProjects refuses an entry that names no project. Peasant would
// read past it and import a project that was left out. It does not quote a folder
// or a remote, for the reason validateSelectionExclusions gives.
func validateKnownProjects(projects *[]KnownProject) error {
	if projects == nil {
		return nil
	}
	for index, project := range *projects {
		if project.Repository == "" && len(project.GitRemotes)+len(project.FirstCommits)+len(project.ClonePaths)+len(project.Sessions)+len(project.UnreadFolders) == 0 {
			return fmt.Errorf("config: selection.knownProjects[%d] names no project. Give it a repository, gitRemotes or clonePaths, or remove it", index)
		}
		for pathIndex, folder := range project.ClonePaths {
			if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || strings.TrimSpace(folder) != folder {
				return fmt.Errorf("config: selection.knownProjects[%d].clonePaths[%d] is not an absolute, clean path. Correct it or remove it", index, pathIndex)
			}
		}
	}
	return nil
}

// validateSelectionExclusions names a wrong entry by its place in the file. It
// does not quote a folder, a branch or a session, which can be the words the
// person hides with a redaction pattern of their own.
func validateSelectionExclusions(selection SelectionConfig) error {
	harnessNames := make([]string, 0, len(selection.Harnesses))
	for harness := range selection.Harnesses {
		harnessNames = append(harnessNames, harness)
	}
	sort.Strings(harnessNames)

	for _, harness := range harnessNames {
		exclusions := selection.Harnesses[harness].Exclusions
		if len(exclusions.Branches) == 0 && len(exclusions.Sessions) == 0 {
			continue
		}
		harnessPath := fmt.Sprintf("selection.harnesses[%q]", harness)
		if selection.Mode != SelectionModeSelected {
			return newSelectionExclusionValidationError(
				harnessPath+".exclusions",
				"exact exclusions cannot be used",
				fmt.Sprintf("selection.mode is %q instead of %q", selection.Mode, SelectionModeSelected),
				"set selection.mode to selected or remove the exclusions",
			)
		}
		if strings.TrimSpace(harness) == "" {
			return newSelectionExclusionValidationError(
				harnessPath,
				"the harness name is empty",
				"an exact exclusion needs a harness identity",
				"move the exclusions under a supported non-empty harness key",
			)
		}
		if !ingest.Harness(harness).IsKnown() {
			return newSelectionExclusionValidationError(
				harnessPath,
				fmt.Sprintf("harness %q is not supported", harness),
				"an exact exclusion can only match a known ingestion harness",
				"use a supported harness key or remove the exclusions",
			)
		}

		seenSessions := make(map[string]int, len(exclusions.Sessions))
		for index, rawSessionID := range exclusions.Sessions {
			fieldPath := fmt.Sprintf("%s.exclusions.sessions[%d]", harnessPath, index)
			if rawSessionID == "" {
				return newSelectionExclusionValidationError(
					fieldPath,
					"the session ID is empty",
					"empty text cannot identify one stored session",
					"set a valid session UUID or remove this entry",
				)
			}
			if strings.TrimSpace(rawSessionID) != rawSessionID {
				return newSelectionExclusionValidationError(
					fieldPath,
					"the session ID is not normalized",
					"leading or trailing whitespace prevents an exact session match",
					"remove the surrounding whitespace and retry",
				)
			}
			if _, err := ingest.NewSessionID(rawSessionID); err != nil {
				return newSelectionExclusionValidationError(
					fieldPath,
					"the session ID is malformed",
					"the value is not a valid session identifier",
					"copy the exact session UUID from Peasant or remove this entry",
				)
			}
			if firstIndex, duplicate := seenSessions[rawSessionID]; duplicate {
				return newSelectionExclusionValidationError(
					fieldPath,
					fmt.Sprintf("the session ID duplicates sessions[%d]", firstIndex),
					"one exact session denial must appear only once per harness",
					"remove the duplicate session entry",
				)
			}
			seenSessions[rawSessionID] = index
		}

		seenClonePaths := make(map[string]int, len(exclusions.Branches))
		for exclusionIndex, exclusion := range exclusions.Branches {
			rowPath := fmt.Sprintf("%s.exclusions.branches[%d]", harnessPath, exclusionIndex)
			clonePathField := rowPath + ".clonePath"
			switch {
			case exclusion.ClonePath == "":
				return newSelectionExclusionValidationError(
					clonePathField,
					"the clone path is empty",
					"a branch denial needs one exact physical clone identity",
					"set the resolved absolute clone path or remove this entry",
				)
			case strings.TrimSpace(exclusion.ClonePath) != exclusion.ClonePath:
				return newSelectionExclusionValidationError(
					clonePathField,
					"the clone path is not normalized",
					"leading or trailing whitespace prevents an exact physical path match",
					"remove the surrounding whitespace and use the resolved absolute path",
				)
			case !filepath.IsAbs(exclusion.ClonePath):
				return newSelectionExclusionValidationError(
					clonePathField,
					"the clone path is not absolute",
					"a relative path does not provide stable physical clone identity",
					"replace it with the resolved absolute clone path",
				)
			case filepath.Clean(exclusion.ClonePath) != exclusion.ClonePath:
				return newSelectionExclusionValidationError(
					clonePathField,
					"the clone path is not clean",
					"dot segments or redundant separators do not provide canonical physical identity",
					"write the path without them",
				)
			}
			if firstIndex, duplicate := seenClonePaths[exclusion.ClonePath]; duplicate {
				return newSelectionExclusionValidationError(
					clonePathField,
					fmt.Sprintf("the clone path duplicates branches[%d].clonePath", firstIndex),
					"one exact clone must have one branch exclusion row per harness",
					"merge the branch names into the first row and remove this duplicate",
				)
			}
			seenClonePaths[exclusion.ClonePath] = exclusionIndex
			if len(exclusion.Branches) == 0 {
				return newSelectionExclusionValidationError(
					rowPath+".branches",
					"the branch list is empty",
					"the row does not identify any exact branch to deny",
					"add at least one branch name or remove this row",
				)
			}
			seenBranches := make(map[string]int, len(exclusion.Branches))
			for branchIndex, branch := range exclusion.Branches {
				fieldPath := fmt.Sprintf("%s.branches[%d]", rowPath, branchIndex)
				normalized := strings.TrimSpace(branch)
				switch {
				case branch == "":
					return newSelectionExclusionValidationError(
						fieldPath,
						"the branch name is empty",
						"empty text cannot identify one Git branch",
						"set the exact case-sensitive branch name or remove this entry",
					)
				case normalized != branch:
					return newSelectionExclusionValidationError(
						fieldPath,
						"the branch name is not normalized",
						"leading or trailing whitespace prevents an exact branch match",
						"remove the surrounding whitespace",
					)
				}
				if reason := invalidGitBranchReason(branch); reason != "" {
					return newSelectionExclusionValidationError(
						fieldPath,
						"the branch name is not a valid Git branch name",
						reason,
						"use the exact branch name reported by Git or remove this entry",
					)
				}
				if firstIndex, duplicate := seenBranches[branch]; duplicate {
					return newSelectionExclusionValidationError(
						fieldPath,
						fmt.Sprintf("the branch name duplicates branches[%d]", firstIndex),
						"one exact branch denial must appear only once per clone",
						"remove the duplicate branch name",
					)
				}
				seenBranches[branch] = branchIndex
			}
		}
	}
	return nil
}

func invalidGitBranchReason(branch string) string {
	switch {
	case branch == "@":
		return "Git reserves the single at-sign ref name"
	case strings.HasPrefix(branch, "-"):
		return "Git branch shorthand cannot start with a hyphen"
	case strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/"):
		return "Git branch names cannot start or end with a slash"
	case strings.Contains(branch, "//"):
		return "Git branch names cannot contain consecutive slashes"
	case strings.Contains(branch, ".."):
		return "Git branch names cannot contain two consecutive dots"
	case strings.Contains(branch, "@{"):
		return "Git branch names cannot contain the reflog sequence @{"
	case strings.HasSuffix(branch, "."):
		return "Git branch names cannot end with a dot"
	}
	for _, component := range strings.Split(branch, "/") {
		if strings.HasPrefix(component, ".") {
			return "Git branch path components cannot start with a dot"
		}
		if strings.HasSuffix(strings.ToLower(component), ".lock") {
			return "Git branch path components cannot end with .lock"
		}
	}
	for _, character := range branch {
		if character <= ' ' || character == 0x7f || strings.ContainsRune("~^:?*[\\", character) {
			return fmt.Sprintf("Git branch names cannot contain character %q", character)
		}
	}
	return ""
}

func newSelectionExclusionValidationError(fieldPath, what, why, fix string) error {
	return fmt.Errorf(
		"config: %s: what: %s; why: %s; where: selection validation in internal/config/config.go; when: while loading exact selection exclusions; meaning: Peasant did not load the selection because this denial cannot be applied exactly; fix: %s",
		fieldPath,
		what,
		why,
		fix,
	)
}
