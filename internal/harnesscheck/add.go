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

	"github.com/peasant-labs/peasant/internal/defaults"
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
	ID          string
	Files       []string
	PrivacyPass *PrivacyPass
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
	if err := ValidateReleaseVersion(opts.CaptureVersion); err != nil {
		return AddResult{}, fmt.Errorf("corpus add: capture version: %w", err)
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
	// Corpus re-recording runs the product's standard rule set; remote URL
	// shapes are substituted through the engine's user-pattern facility so a
	// CGO_ENABLED=0 build can still produce a privacy-safe fixture.
	redactor, err := redact.NewRedactor(redact.Standard, append(namePatterns, remotePatterns()...), redact.XDGPaths{})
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
	relative, err := relativeFixturePath(opts.Harness, opts.SessionPath, data, opts.CaptureVersion)
	if err != nil {
		return AddResult{}, fmt.Errorf("corpus add: %w", err)
	}
	target := filepath.Join(fixtureDir, filepath.FromSlash(relative))
	contained, err := filepath.Rel(fixtureDir, target)
	if err != nil || filepath.IsAbs(contained) || strings.HasPrefix(contained, "..") {
		return AddResult{}, fmt.Errorf("corpus add: fixture path %q escapes its fixture directory", relative)
	}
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

func remotePatterns() []redact.UserPattern {
	return []redact.UserPattern{
		{ID: "corpus_remote_url", Category: redact.CategoryProject, Pattern: `(?:https?|ssh)://[^\s"'<>]+`, Replacement: "<PROJECT_URL>"},
		{ID: "corpus_remote_scp", Category: redact.CategoryProject, Pattern: `git@[A-Za-z0-9._-]+:[^\s"'<>]+`, Replacement: "<PROJECT_URL>"},
		{ID: "corpus_branch_head", Category: redact.CategoryProject, Pattern: `(?m)^\* [^\s]+`, Replacement: "<BRANCH>"},
		{ID: "corpus_branch_remote", Category: redact.CategoryProject, Pattern: `\b(?:origin|upstream)/[A-Za-z0-9._/-]+`, Replacement: "<BRANCH>"},
	}
}

func redactJSONLLines(data []byte, redactor redact.Redactor) ([]byte, error) {
	for i, line := range bytes.Split(data, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		if trimmed[0] != '{' || !json.Valid(trimmed) {
			return nil, fmt.Errorf("line %d is not a valid JSON object; refusing to pass unredacted bytes into the corpus", i+1)
		}
	}
	return redact.RedactJSONLBytes(redactor, data, redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, defaults.RedactScannerMaxLineBytes))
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
			out = append(out, SubstitutionProject)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var substitutionDetails = map[SubstitutionCategory]string{
	SubstitutionPaths:   "home and work directories",
	SubstitutionSecrets: "credentials and environment values",
	SubstitutionPII:     "emails, phone numbers, cards, addresses and declared names",
	SubstitutionProject: "project identifiers, git remote URLs, branch names and hostnames",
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
	identity := SessionIdentity(harness, data)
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

func relativeFixturePath(harness, sessionPath string, data []byte, captureVersion string) (string, error) {
	identity := SessionIdentity(harness, data)
	if identity == "" {
		return "", fmt.Errorf("session bytes name no session identity; a fixture needs a stable identity")
	}
	if !safeFixtureToken(identity) {
		return "", fmt.Errorf("session identity %q is not a safe fixture token", identity)
	}
	switch harness {
	case harnessCodex:
		// Codex adapters walk {root}/sessions/YYYY/MM/DD/rollout-*.jsonl and
		// read session_index.jsonl from the parent of sessions/.
		return filepath.ToSlash(filepath.Join("sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+identity+".jsonl")), nil
	default:
		// Claude discovers {slug}/{uuid}.jsonl beneath its source root.
		return filepath.ToSlash(filepath.Join("-home-user-projects-harness-corpus", identity+".jsonl")), nil
	}
}

func safeFixtureToken(token string) bool {
	if token == "" || token == "." || token == ".." || strings.Contains(token, "..") {
		return false
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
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
