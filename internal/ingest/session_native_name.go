package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/schema"
)

const (
	// SessionNameExtraKey stores a harness-native session title on an indexed entry
	// so metrics compute runs can recover it uniformly across harnesses without a
	// wire or migration change.
	SessionNameExtraKey = "session_name"

	// ClaudeSummaryExtraKey preserves Claude Code `summary` records in entry.Extra
	// even when preview truncation omits or bounds the summary entry text.
	ClaudeSummaryExtraKey = "claude_summary"

	// DefaultFallbackSessionName is the canonical display name used when a
	// session has no custom, harness, or first-turn name.
	DefaultFallbackSessionName = "Untitled session"

	nativeTitleSQLiteMagic       = "SQLite format 3\x00"
	nativeTitleMaxJSONFileBytes  = 1 << 20
	nativeTitleMaxJSONLFileBytes = 64 << 20
	nativeTitleSQLiteReadTimeout = 5 * time.Second
)

// SessionNameSource identifies which tier of the unified session naming
// priority order supplied the effective session name.
type SessionNameSource string

const (
	// SessionNameSourceCustom identifies a user/custom session name (highest priority).
	SessionNameSourceCustom SessionNameSource = "custom"
	// SessionNameSourceHarness identifies a harness-generated or sidecar-recorded name.
	SessionNameSourceHarness SessionNameSource = "harness"
	// SessionNameSourceFirstTurn identifies a fallback name derived from the first user turn.
	SessionNameSourceFirstTurn SessionNameSource = "first_turn"
	// SessionNameSourceFallback identifies the generic unnamed-session fallback label.
	SessionNameSourceFallback SessionNameSource = "fallback"
)

// SessionNameCandidates captures candidate session names across the unified
// priority hierarchy: CustomName > HarnessName > FirstTurnName > fallback.
//
// Pointer fields distinguish an absent candidate (nil) from an explicit clear
// (non-nil pointer to "") so harness events such as an empty Strike
// session.titled or empty Pi session_info can intentionally clear inherited
// harness or first-turn titles.
type SessionNameCandidates struct {
	CustomName    *string `json:"customName,omitempty"`
	HarnessName   *string `json:"harnessName,omitempty"`
	FirstTurnName *string `json:"firstTurnName,omitempty"`
}

// IsEmpty reports whether all candidate tiers are unset (nil).
func (c SessionNameCandidates) IsEmpty() bool {
	return c.CustomName == nil && c.HarnessName == nil && c.FirstTurnName == nil
}

// Merge returns a new SessionNameCandidates keeping each non-nil tier from c
// and filling any nil tiers from other.
func (c SessionNameCandidates) Merge(other SessionNameCandidates) SessionNameCandidates {
	return SessionNameCandidates{
		CustomName:    coalesceSessionNamePtr(c.CustomName, other.CustomName),
		HarnessName:   coalesceSessionNamePtr(c.HarnessName, other.HarnessName),
		FirstTurnName: coalesceSessionNamePtr(c.FirstTurnName, other.FirstTurnName),
	}
}

func coalesceSessionNamePtr(primary, secondary *string) *string {
	src := primary
	if src == nil {
		src = secondary
	}
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

// ResolveSessionName selects the winning session name and its tier according to
// the unified priority order: CustomName > HarnessName > FirstTurnName > fallback.
// An empty or whitespace-only fallback defaults to DefaultFallbackSessionName.
// A non-nil empty CustomName preserves an explicit clear ("") at custom priority.
func ResolveSessionName(candidates SessionNameCandidates, fallback string) (string, SessionNameSource) {
	if candidates.CustomName != nil {
		if *candidates.CustomName == "" {
			return "", SessionNameSourceCustom
		}
		if trimmed := strings.TrimSpace(*candidates.CustomName); trimmed != "" {
			return trimmed, SessionNameSourceCustom
		}
	}
	if candidates.HarnessName != nil {
		if trimmed := strings.TrimSpace(*candidates.HarnessName); trimmed != "" {
			return trimmed, SessionNameSourceHarness
		}
	}
	if candidates.FirstTurnName != nil {
		if trimmed := strings.TrimSpace(*candidates.FirstTurnName); trimmed != "" {
			return trimmed, SessionNameSourceFirstTurn
		}
	}
	if strings.TrimSpace(fallback) != "" {
		return fallback, SessionNameSourceFallback
	}
	return DefaultFallbackSessionName, SessionNameSourceFallback
}

// AdapterSessionNamer is an optional capability implemented by a SourceAdapter
// whose harness records session names outside indexed transcript entries (such
// as SQLite session tables, sidecar JSON metadata, or session index files).
type AdapterSessionNamer interface {
	ResolveSessionNames(ctx context.Context, sid SessionID, sourcePath string) (SessionNameCandidates, error)
}

// IndexerSessionNamer is an optional capability implemented by a TranscriptIndexer
// whose harness records session names on indexed transcript entries (such as
// Pi session_info or Claude custom-title/ai-title/summary records).
type IndexerSessionNamer interface {
	ExtractIndexedSessionNames(entries []schema.SessionEntry) (SessionNameCandidates, error)
}

// CollectIndexedSessionNames extracts session name candidates purely from
// already-indexed transcript entries via the harness's IndexerSessionNamer.
// It performs no filesystem or external database I/O and is safe inside a
// database transaction.
func CollectIndexedSessionNames(harness Harness, indexed []schema.SessionEntry) (SessionNameCandidates, error) {
	return CollectIndexedSessionNamesWith(harness, indexed, NewIndexerRegistry(&OSFileSystem{}, IndexerRegistryOptions{}))
}

// CollectIndexedSessionNamesWith extracts session name candidates from indexed
// entries using an injected indexer registry without external I/O.
func CollectIndexedSessionNamesWith(harness Harness, indexed []schema.SessionEntry, indexers map[Harness]Indexer) (SessionNameCandidates, error) {
	if indexer, ok := indexers[harness]; ok && indexer != nil {
		if namer, implements := indexer.(IndexerSessionNamer); implements {
			return namer.ExtractIndexedSessionNames(indexed)
		}
	}
	return SessionNameCandidates{}, nil
}

// CollectExternalSessionNames reads harness-native session name candidates stored
// outside indexed entries (for example sidecar files, index JSONL, or SQLite)
// via the harness's AdapterSessionNamer. Callers should run this outside SQLite
// write transactions.
func CollectExternalSessionNames(ctx context.Context, harness Harness, sid SessionID, sourcePath string) (SessionNameCandidates, error) {
	return CollectExternalSessionNamesWith(ctx, harness, sid, sourcePath, DefaultAdapterRegistry, &OSFileSystem{})
}

// CollectExternalSessionNamesWith reads external session name candidates using
// an injected adapter registry and FileSystem, propagating adapter errors.
func CollectExternalSessionNamesWith(
	ctx context.Context,
	harness Harness,
	sid SessionID,
	sourcePath string,
	adapters map[Harness]AdapterFactory,
	fs FileSystem,
) (SessionNameCandidates, error) {
	if err := ctx.Err(); err != nil {
		return SessionNameCandidates{}, err
	}
	if fs == nil {
		fs = &OSFileSystem{}
	}
	if factory, ok := adapters[harness]; ok && factory != nil && sourcePath != "" && sid != "" {
		adapter := factory(fs, nil, salt.Salt{})
		if namer, implements := adapter.(AdapterSessionNamer); implements {
			return namer.ResolveSessionNames(ctx, sid, sourcePath)
		}
	}
	return SessionNameCandidates{}, nil
}

// CollectSessionNames collects session name candidates for a session by
// consulting its TranscriptIndexer (if it implements IndexerSessionNamer) and
// its SourceAdapter (if it implements AdapterSessionNamer and sourcePath is
// provided), merging candidates across the unified tiers.
func CollectSessionNames(ctx context.Context, harness Harness, sid SessionID, sourcePath string, indexed []schema.SessionEntry) (SessionNameCandidates, error) {
	fs := &OSFileSystem{}
	return CollectSessionNamesWith(ctx, harness, sid, sourcePath, indexed, DefaultAdapterRegistry, NewIndexerRegistry(fs, IndexerRegistryOptions{}), fs)
}

// CollectSessionNamesWith collects session name candidates using injected
// adapter/indexer registries and FileSystem.
func CollectSessionNamesWith(
	ctx context.Context,
	harness Harness,
	sid SessionID,
	sourcePath string,
	indexed []schema.SessionEntry,
	adapters map[Harness]AdapterFactory,
	indexers map[Harness]Indexer,
	fs FileSystem,
) (SessionNameCandidates, error) {
	if fs == nil {
		fs = &OSFileSystem{}
	}
	indexedNames, err := CollectIndexedSessionNamesWith(harness, indexed, indexers)
	if err != nil {
		return SessionNameCandidates{}, err
	}
	adapterNames, err := CollectExternalSessionNamesWith(ctx, harness, sid, sourcePath, adapters, fs)
	if err != nil {
		return SessionNameCandidates{}, err
	}
	return indexedNames.Merge(adapterNames), nil
}

// StripLeadingSystemReminders removes zero or more leading
// `<system-reminder>...</system-reminder>` blocks from text and trims remaining
// whitespace. When the text contains only `<system-reminder>` blocks, it returns "".
func StripLeadingSystemReminders(text string) string {
	cur := strings.TrimLeftFunc(text, unicode.IsSpace)
	for strings.HasPrefix(cur, TagSystemReminder) {
		end := strings.Index(cur, TagSystemReminderClose)
		if end < 0 {
			break
		}
		cur = strings.TrimLeftFunc(cur[end+len(TagSystemReminderClose):], unicode.IsSpace)
	}
	return strings.TrimSpace(cur)
}

// CuratedOpenCodeTitle reports whether an OpenCode title represents a curated
// human or AI session title rather than a generated slug or default placeholder.
func CuratedOpenCodeTitle(title, slug string) (string, bool) {
	trimmedTitle := strings.TrimSpace(title)
	trimmedSlug := strings.TrimSpace(slug)
	if trimmedTitle == "" {
		return "", false
	}
	if trimmedSlug != "" && trimmedTitle == trimmedSlug {
		return "", false
	}
	if trimmedTitle == "New session" || trimmedTitle == "Child session" ||
		strings.HasPrefix(trimmedTitle, "New session - ") ||
		strings.HasPrefix(trimmedTitle, "Child session - ") {
		return "", false
	}
	return trimmedTitle, true
}

func mergeExtraStringField(existing *string, key, value string) (*string, error) {
	fields := make(map[string]json.RawMessage)
	if existing != nil && strings.TrimSpace(*existing) != "" {
		if err := json.Unmarshal([]byte(*existing), &fields); err != nil {
			return nil, fmt.Errorf("decode extension object to merge %q: %w", key, err)
		}
		if fields == nil {
			fields = make(map[string]json.RawMessage)
		}
	}
	rawValue, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode extension value for %q: %w", key, err)
	}
	fields[key] = rawValue
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode merged extension object for %q: %w", key, err)
	}
	result := string(encoded)
	return &result, nil
}

func extractExtraStringField(fields map[string]json.RawMessage, keys ...string) (string, bool) {
	for _, key := range keys {
		raw, present := fields[key]
		if !present {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) == nil {
			if value == "" {
				return "", true
			}
			trimmed := strings.TrimSpace(value)
			if trimmed == "" {
				return "", false
			}
			return trimmed, true
		}
	}
	return "", false
}

// ExtractHarnessSessionNameExtra extracts SessionNameExtraKey from indexed
// entry.Extra JSON objects across entries, keeping the last recorded value.
// An exact empty string maps to CustomName (explicit clear); non-empty strings
// map to HarnessName.
func ExtractHarnessSessionNameExtra(entries []schema.SessionEntry) SessionNameCandidates {
	var candidates SessionNameCandidates
	for _, entry := range entries {
		if entry.Extra == nil || strings.TrimSpace(*entry.Extra) == "" {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(*entry.Extra), &fields); err != nil || fields == nil {
			continue
		}
		if value, ok := extractExtraStringField(fields, SessionNameExtraKey); ok {
			v := value
			if v == "" {
				candidates.CustomName = &v
			} else {
				candidates.HarnessName = &v
			}
		}
	}
	return candidates
}

func isSQLiteFile(fsys FileSystem, path string) bool {
	if fsys == nil {
		fsys = &OSFileSystem{}
	}
	if reader, ok := fsys.(fileHeaderReader); ok {
		header, err := reader.ReadFileHeader(path, len(nativeTitleSQLiteMagic))
		return err == nil && len(header) >= len(nativeTitleSQLiteMagic) && string(header[:len(nativeTitleSQLiteMagic)]) == nativeTitleSQLiteMagic
	}
	info, err := fsys.Stat(path)
	if err != nil || info.IsDir() || info.Size() < int64(len(nativeTitleSQLiteMagic)) {
		return false
	}
	data, err := fsys.ReadFile(path)
	return err == nil && len(data) >= len(nativeTitleSQLiteMagic) && string(data[:len(nativeTitleSQLiteMagic)]) == nativeTitleSQLiteMagic
}
