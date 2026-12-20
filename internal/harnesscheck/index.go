package harnesscheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// FixtureIndex is the committed per-harness index. It carries only what the
// fixture bytes do not: source, privacy pass and the capture version.
type FixtureIndex struct {
	Fixtures []Fixture `yaml:"fixtures"`
}

// Fixture is one committed corpus session.
type Fixture struct {
	ID             string        `yaml:"id"`
	Harness        string        `yaml:"harness"`
	CaptureVersion string        `yaml:"capture_version"`
	Source         FixtureSource `yaml:"source"`
	PrivacyPass    *PrivacyPass  `yaml:"privacy_pass,omitempty"`
}

// PrivacyPass records the reviewed redaction that produced a history fixture.
type PrivacyPass struct {
	ReviewedBy       string         `yaml:"reviewed_by"`
	ReviewedAt       string         `yaml:"reviewed_at"`
	Substitutions    []Substitution `yaml:"substitutions"`
	RedactionVersion string         `yaml:"redaction_version"`
}

// Substitution is one redaction category that ran over a history fixture.
type Substitution struct {
	Category SubstitutionCategory `yaml:"category"`
	Detail   string               `yaml:"detail"`
}

// Validate checks one fixture row against its directory identity.
func (f Fixture) Validate(dirHarness, dirName string) error {
	if f.ID == "" {
		return fmt.Errorf("fixture row has no id")
	}
	wantID := dirHarness + "/" + dirName
	if f.ID != wantID {
		return fmt.Errorf("fixture %q must match its directory %q", f.ID, wantID)
	}
	if f.Harness != dirHarness {
		return fmt.Errorf("fixture %q names harness %q, but its directory is under %q", f.ID, f.Harness, dirHarness)
	}
	if !slices.Contains(allSupportedHarnesses(), f.Harness) {
		return fmt.Errorf("fixture %q names a harness this check does not support: %q", f.ID, f.Harness)
	}
	if strings.TrimSpace(f.CaptureVersion) == "" {
		return fmt.Errorf("fixture %q has no capture_version", f.ID)
	}
	if f.Source == "" {
		return fmt.Errorf("fixture %q has no source", f.ID)
	}
	source, err := ParseFixtureSource(string(f.Source))
	if err != nil {
		return fmt.Errorf("fixture %q: %w", f.ID, err)
	}
	switch source {
	case FixtureSourceCanary:
		if f.PrivacyPass != nil {
			return fmt.Errorf("fixture %q is a canary fixture and must not carry a privacy_pass block", f.ID)
		}
	case FixtureSourceHistory:
		if f.PrivacyPass == nil {
			return fmt.Errorf("fixture %q is a history fixture and requires a privacy_pass block", f.ID)
		}
		if err := f.PrivacyPass.Validate(); err != nil {
			return fmt.Errorf("fixture %q: %w", f.ID, err)
		}
	}
	return nil
}

// Validate checks the privacy pass fields.
func (p PrivacyPass) Validate() error {
	if strings.TrimSpace(p.ReviewedBy) == "" {
		return fmt.Errorf("privacy_pass.reviewed_by is required")
	}
	if _, err := time.Parse("2006-01-02", p.ReviewedAt); err != nil {
		return fmt.Errorf("privacy_pass.reviewed_at %q is not a YYYY-MM-DD date", p.ReviewedAt)
	}
	if strings.TrimSpace(p.RedactionVersion) == "" {
		return fmt.Errorf("privacy_pass.redaction_version is required")
	}
	if len(p.Substitutions) == 0 {
		return fmt.Errorf("privacy_pass.substitutions is required")
	}
	for _, sub := range p.Substitutions {
		if _, err := ParseSubstitutionCategory(string(sub.Category)); err != nil {
			return err
		}
		if strings.TrimSpace(sub.Detail) == "" {
			return fmt.Errorf("privacy_pass substitution %q has no detail", sub.Category)
		}
	}
	return nil
}

// ParseFixtureIndex parses and validates a fixture index against the fixture
// directories present in the harness corpus directory.
func ParseFixtureIndex(data []byte, harness string, fixtureDirs []string) (FixtureIndex, error) {
	var index FixtureIndex
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&index); err != nil {
		return FixtureIndex{}, fmt.Errorf("fixture index for %s: %w", harness, err)
	}
	if len(index.Fixtures) == 0 {
		return FixtureIndex{}, fmt.Errorf("fixture index for %s declares no fixtures", harness)
	}
	seen := make(map[string]bool, len(index.Fixtures))
	byName := make(map[string]bool, len(fixtureDirs))
	for _, dir := range fixtureDirs {
		byName[dir] = true
	}
	for _, fixture := range index.Fixtures {
		parts := strings.SplitN(fixture.ID, "/", 2)
		if len(parts) != 2 {
			return FixtureIndex{}, fmt.Errorf("fixture id %q is not <harness>/<name>", fixture.ID)
		}
		if seen[fixture.ID] {
			return FixtureIndex{}, fmt.Errorf("fixture id %q is duplicated; identity is one row per fixture", fixture.ID)
		}
		seen[fixture.ID] = true
		if err := fixture.Validate(harness, parts[1]); err != nil {
			return FixtureIndex{}, err
		}
		if !byName[parts[1]] {
			return FixtureIndex{}, fmt.Errorf("fixture %q has no directory under corpus/%s", fixture.ID, harness)
		}
	}
	for _, dir := range fixtureDirs {
		if !seen[harness+"/"+dir] {
			return FixtureIndex{}, fmt.Errorf("corpus/%s/%s has no fixture index row", harness, dir)
		}
	}
	return index, nil
}

// LoadCorpus reads the fixture index and files for one harness from a corpus
// filesystem rooted at the package directory (containing corpus/<harness>/...).
func LoadCorpus(corpusFS fs.FS, harness string) (FixtureIndex, error) {
	dir := path.Join("corpus", harness)
	entries, err := fs.ReadDir(corpusFS, dir)
	if err != nil {
		return FixtureIndex{}, fmt.Errorf("corpus %s: read directory: %w", harness, err)
	}
	var fixtureDirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			fixtureDirs = append(fixtureDirs, entry.Name())
		}
	}
	sort.Strings(fixtureDirs)
	data, err := fs.ReadFile(corpusFS, path.Join(dir, "fixture-index.yaml"))
	if err != nil {
		return FixtureIndex{}, fmt.Errorf("corpus %s: read fixture-index.yaml: %w", harness, err)
	}
	return ParseFixtureIndex(data, harness, fixtureDirs)
}

// FixtureFiles returns the committed file paths of one fixture relative to the
// corpus root, sorted. Files live under corpus/<id>/.
func FixtureFiles(corpusFS fs.FS, fixture Fixture) ([]string, error) {
	root := path.Join("corpus", fixture.ID)
	var files []string
	err := fs.WalkDir(corpusFS, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("fixture %q: walk files: %w", fixture.ID, err)
	}
	sort.Strings(files)
	return files, nil
}

// CorpusDigest is the content identity of one harness corpus: every fixture
// id, capture version and file path with its bytes, hashed in sorted order.
func CorpusDigest(corpusFS fs.FS, harness string) (string, error) {
	index, err := LoadCorpus(corpusFS, harness)
	if err != nil {
		return "", err
	}
	fixtures := slices.Clone(index.Fixtures)
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].ID < fixtures[j].ID })
	var buffer bytes.Buffer
	for _, fixture := range fixtures {
		files, err := FixtureFiles(corpusFS, fixture)
		if err != nil {
			return "", err
		}
		if len(files) == 0 {
			return "", fmt.Errorf("fixture %q has no committed files", fixture.ID)
		}
		fmt.Fprintf(&buffer, "%s\x00%s\x00", fixture.ID, fixture.CaptureVersion)
		for _, file := range files {
			data, err := fs.ReadFile(corpusFS, file)
			if err != nil {
				return "", fmt.Errorf("fixture %q: read %s: %w", fixture.ID, file, err)
			}
			fmt.Fprintf(&buffer, "%s\x00%d\x00", file, len(data))
			buffer.Write(data)
		}
	}
	return digestBytes(buffer.Bytes()), nil
}

// ExtractCaptureVersion reads the harness release version recorded in the
// fixture bytes. It is the general version home because not every harness
// writes one the same way; a missing version is an error, never a default.
func ExtractCaptureVersion(harness string, data []byte) (string, error) {
	switch harness {
	case harnessClaudeCode:
		return extractClaudeCaptureVersion(data)
	case harnessCodex:
		return extractCodexCaptureVersion(data)
	default:
		return "", fmt.Errorf("unsupported harness %q", harness)
	}
}

func extractClaudeCaptureVersion(data []byte) (string, error) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &record); err != nil {
			return "", fmt.Errorf("claude capture version: invalid JSON line: %w", err)
		}
		if raw, ok := record["version"]; ok {
			var version string
			if err := json.Unmarshal(raw, &version); err == nil && strings.TrimSpace(version) != "" {
				return version, nil
			}
		}
	}
	return "", fmt.Errorf("claude capture bytes name no version")
}

func extractCodexCaptureVersion(data []byte) (string, error) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				CLIVersion string `json:"cli_version"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(trimmed, &record); err != nil {
			return "", fmt.Errorf("codex capture version: invalid JSON line: %w", err)
		}
		if record.Type == "session_meta" {
			if strings.TrimSpace(record.Payload.CLIVersion) == "" {
				return "", fmt.Errorf("codex session_meta names no cli_version")
			}
			return record.Payload.CLIVersion, nil
		}
	}
	return "", fmt.Errorf("codex capture bytes carry no session_meta version")
}

func unmarshalFixtureIndex(raw []byte, index *FixtureIndex) error {
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	return decoder.Decode(index)
}

func marshalFixtureIndex(index FixtureIndex) ([]byte, error) {
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(index); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func unmarshalYAMLStrict(data []byte, target any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	return decoder.Decode(target)
}

// SessionIdentity reads the stable session identity recorded in transcript
// bytes for one harness. It returns empty when the bytes carry none.
func SessionIdentity(harness string, data []byte) string {
	switch harness {
	case harnessClaudeCode:
		for _, line := range bytes.Split(data, []byte("\n")) {
			var record struct {
				SessionID string `json:"sessionId"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(line), &record); err == nil && record.SessionID != "" {
				return record.SessionID
			}
		}
	case harnessCodex:
		for _, line := range bytes.Split(data, []byte("\n")) {
			var record struct {
				Type    string `json:"type"`
				Payload struct {
					ID string `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(line), &record); err == nil && record.Type == "session_meta" && record.Payload.ID != "" {
				return record.Payload.ID
			}
		}
	}
	return ""
}
