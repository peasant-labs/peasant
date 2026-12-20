package harnesscheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peasant-labs/redact"
)

// AddOptions are the explicit inputs of the corpus re-record path.
type AddOptions struct {
	CorpusDir      string
	Harness        string
	SessionPath    string
	CaptureVersion string
	Substitute     []string
	Source         FixtureSource
	ReviewedBy     string
	ReviewedAt     time.Time
	RedactionVer   string
}

// AddResult reports the committed fixture identity and its privacy pass.
type AddResult struct {
	ID             string
	Files          []string
	PrivacyPass    *PrivacyPass
	IndexWrittenAt string
}

// AddFixture redacts one offered session through the pinned redaction engine,
// applies the declared name list, writes the fixture files and its index row,
// and refuses a version mismatch, a missing version, or a history fixture
// without a recorded privacy pass.
func AddFixture(opts AddOptions) (AddResult, error) {
	if !slices.Contains(allSupportedHarnesses(), opts.Harness) {
		return AddResult{}, fmt.Errorf("corpus add: harness %q is not supported by this check", opts.Harness)
	}
	if strings.TrimSpace(opts.CaptureVersion) == "" {
		return AddResult{}, fmt.Errorf("corpus add: --capture-version is required; a fixture with no version is refused")
	}
	if strings.TrimSpace(opts.SessionPath) == "" {
		return AddResult{}, fmt.Errorf("corpus add: --session is required")
	}
	if opts.Source == "" {
		opts.Source = FixtureSourceHistory
	}
	source, err := ParseFixtureSource(string(opts.Source))
	if err != nil {
		return AddResult{}, fmt.Errorf("corpus add: %w", err)
	}
	if opts.RedactionVer == "" {
		opts.RedactionVer = redact.Version()
	}
	data, err := os.ReadFile(opts.SessionPath)
	if err != nil {
		return AddResult{}, fmt.Errorf("corpus add: read session: %w", err)
	}
	version, err := ExtractCaptureVersion(opts.Harness, data)
	if err != nil {
		return AddResult{}, fmt.Errorf("corpus add: %w", err)
	}
	if version != opts.CaptureVersion {
		return AddResult{}, fmt.Errorf("corpus add: offered capture version %q contradicts the bytes, which name %q", opts.CaptureVersion, version)
	}

	var privacy *PrivacyPass
	if source == FixtureSourceHistory {
		if strings.TrimSpace(opts.ReviewedBy) == "" {
			return AddResult{}, fmt.Errorf("corpus add: a history fixture requires --reviewed-by to record its privacy pass")
		}
		reviewedAt := opts.ReviewedAt
		if reviewedAt.IsZero() {
			reviewedAt = time.Now().UTC()
		}
		privacy = &PrivacyPass{
			ReviewedBy:       strings.TrimSpace(opts.ReviewedBy),
			ReviewedAt:       reviewedAt.UTC().Format("2006-01-02"),
			RedactionVersion: opts.RedactionVer,
		}
	}

	namePatterns, err := namePatterns(opts.Substitute)
	if err != nil {
		return AddResult{}, err
	}
	// Corpus re-recording runs the full pinned rule set so project remotes are
	// substituted too; the product's ingest policy stays standard.
	redactor, err := redact.NewRedactor(redact.Maximum, namePatterns, redact.XDGPaths{})
	if err != nil {
		return AddResult{}, fmt.Errorf("corpus add: build redactor: %w", err)
	}
	redacted, err := redactJSONLLines(data, redactor)
	if err != nil {
		return AddResult{}, fmt.Errorf("corpus add: redact: %w", err)
	}

	if privacy != nil {
		categories := engineSubstitutionCategories(redactor.Report().Categories)
		if len(namePatterns) > 0 {
			categories = append(categories, SubstitutionNames)
		}
		privacy.Substitutions = substitutionRows(categories)
		if err := privacy.Validate(); err != nil {
			return AddResult{}, fmt.Errorf("corpus add: %w", err)
		}
	}

	// The fixture name is derived from the session's own stable identity and
	// capture version so re-recording the same session is idempotent.
	name := fixtureNameFor(opts.Harness, data, opts.CaptureVersion)
	id := opts.Harness + "/" + name
	fixtureDir := filepath.Join(opts.CorpusDir, opts.Harness, name)
	relative := relativeFixturePath(opts.Harness, opts.SessionPath, data)
	target := filepath.Join(fixtureDir, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return AddResult{}, fmt.Errorf("corpus add: create fixture directory: %w", err)
	}
	if err := os.WriteFile(target, redacted, 0o644); err != nil {
		return AddResult{}, fmt.Errorf("corpus add: write fixture: %w", err)
	}
	row := Fixture{
		ID:             id,
		Harness:        opts.Harness,
		CaptureVersion: opts.CaptureVersion,
		Source:         source,
		PrivacyPass:    privacy,
	}
	if err := upsertIndexRow(opts.CorpusDir, opts.Harness, row); err != nil {
		return AddResult{}, err
	}
	return AddResult{ID: id, Files: []string{target}, PrivacyPass: privacy}, nil
}

func namePatterns(names []string) ([]redact.UserPattern, error) {
	seen := make(map[string]bool)
	var patterns []redact.UserPattern
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("corpus add: an empty --substitute name is refused")
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		patterns = append(patterns, redact.UserPattern{
			ID:          "corpus_name",
			Category:    redact.CategoryPII,
			Pattern:     regexp.QuoteMeta(name),
			Replacement: "<NAME>",
		})
	}
	return patterns, nil
}

func redactJSONLLines(data []byte, redactor redact.Redactor) ([]byte, error) {
	lines := bytes.Split(data, []byte("\n"))
	var out bytes.Buffer
	for i, line := range lines {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var value any
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return nil, fmt.Errorf("line %d is not JSON: %w", i+1, err)
		}
		redacted := redactor.RedactJSON(value)
		encoded, err := json.Marshal(redacted)
		if err != nil {
			return nil, fmt.Errorf("line %d: re-encode: %w", i+1, err)
		}
		out.Write(encoded)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

func engineSubstitutionCategories(categories []string) []SubstitutionCategory {
	var out []SubstitutionCategory
	for _, category := range categories {
		switch category {
		case string(redact.CategoryPaths):
			out = append(out, SubstitutionPaths)
		case string(redact.CategorySecrets):
			out = append(out, SubstitutionSecrets)
		case string(redact.CategoryPII):
			out = append(out, SubstitutionPII)
		case string(redact.CategoryProject):
			out = append(out, SubstitutionRemotes)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var substitutionDetails = map[SubstitutionCategory]string{
	SubstitutionPaths:   "home and work directories",
	SubstitutionRemotes: "git remote URLs, branch names, import paths and hostnames",
	SubstitutionSecrets: "credentials and environment values",
	SubstitutionPII:     "emails, phone numbers, cards and addresses",
	SubstitutionProject: "project identifiers",
	SubstitutionNames:   "covered by the declared name list that ran",
}

func substitutionRows(categories []SubstitutionCategory) []Substitution {
	rows := make([]Substitution, 0, len(categories))
	for _, category := range categories {
		rows = append(rows, Substitution{Category: category, Detail: substitutionDetails[category]})
	}
	return rows
}

func fixtureNameFor(harness string, data []byte, captureVersion string) string {
	// A Codex rollout file carries its stable identity in the filename; a
	// Claude session carries its uuid inside the first record. The name stays
	// path-free apart from the harness prefix: a version plus a short hash of
	// the session identity.
	identity := ""
	if harness == "claude-code" {
		for _, line := range bytes.Split(data, []byte("\n")) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var record struct {
				SessionID string `json:"sessionId"`
			}
			if err := json.Unmarshal(trimmed, &record); err == nil && record.SessionID != "" {
				identity = record.SessionID
				break
			}
		}
	} else {
		for _, line := range bytes.Split(data, []byte("\n")) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var record struct {
				Type    string `json:"type"`
				Payload struct {
					ID string `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(trimmed, &record); err == nil && record.Type == "session_meta" && record.Payload.ID != "" {
				identity = record.Payload.ID
				break
			}
		}
	}
	sum := digestBytes([]byte(identity + "\x00" + captureVersion))
	return "v" + sanitizeVersionToken(captureVersion) + "-" + strings.TrimPrefix(sum, "sha256:")[:12]
}

func sanitizeVersionToken(version string) string {
	var out strings.Builder
	for _, r := range version {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			out.WriteRune(r)
		default:
			out.WriteByte('-')
		}
	}
	return out.String()
}

func relativeFixturePath(harness, sessionPath string, data []byte) string {
	switch harness {
	case harnessCodex:
		// Codex adapters walk {root}/sessions/YYYY/MM/DD/rollout-*.jsonl and
		// read session_index.jsonl from the parent of sessions/.
		base := filepath.Base(sessionPath)
		if strings.HasPrefix(base, "rollout-") {
			return filepath.ToSlash(filepath.Join("sessions", "2026", "01", "01", base))
		}
		return filepath.ToSlash(filepath.Join("sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+fixtureNameFor(harness, data, "0")+".jsonl"))
	default:
		// Claude discovers {slug}/{uuid}.jsonl beneath its source root.
		var record struct {
			SessionID string `json:"sessionId"`
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			if err := json.Unmarshal(bytes.TrimSpace(line), &record); err == nil && record.SessionID != "" {
				break
			}
		}
		id := record.SessionID
		if id == "" {
			id = fixtureNameFor(harness, data, "0")
		}
		return filepath.ToSlash(filepath.Join("-home-user-projects-harness-corpus", id+".jsonl"))
	}
}

func upsertIndexRow(corpusDir, harness string, row Fixture) error {
	harnessDir := filepath.Join(corpusDir, harness)
	if err := os.MkdirAll(harnessDir, 0o755); err != nil {
		return fmt.Errorf("corpus add: create harness directory: %w", err)
	}
	indexPath := filepath.Join(harnessDir, "fixture-index.yaml")
	var index FixtureIndex
	raw, err := os.ReadFile(indexPath)
	if err == nil {
		if err := unmarshalFixtureIndex(raw, &index); err != nil {
			return fmt.Errorf("corpus add: read existing fixture index: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("corpus add: read existing fixture index: %w", err)
	}
	replaced := false
	for i := range index.Fixtures {
		if index.Fixtures[i].ID == row.ID {
			index.Fixtures[i] = row
			replaced = true
		}
	}
	if !replaced {
		index.Fixtures = append(index.Fixtures, row)
	}
	slices.SortFunc(index.Fixtures, func(a, b Fixture) int { return strings.Compare(a.ID, b.ID) })
	encoded, err := marshalFixtureIndex(index)
	if err != nil {
		return fmt.Errorf("corpus add: encode fixture index: %w", err)
	}
	if err := os.WriteFile(indexPath, encoded, 0o644); err != nil {
		return fmt.Errorf("corpus add: write fixture index: %w", err)
	}
	return nil
}
