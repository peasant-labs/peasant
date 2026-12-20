package harnesscheck

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Registry is the committed per-harness validation record. It is a text file
// read by the same binary that runs the lane; it is not a database and not a
// migration.
type Registry struct {
	Version   int                      `yaml:"version"`
	Harnesses map[string]HarnessRecord `yaml:"harnesses"`
}

// RegistryFormatVersion is the schema this build reads and writes.
const RegistryFormatVersion = 1

// ReleaseSource declares where one harness publishes its releases.
type ReleaseSource struct {
	Kind           ReleaseSourceKind `yaml:"kind"`
	Identifier     string            `yaml:"identifier"`
	UpstreamSignal UpstreamSignal    `yaml:"upstream_signal"`
}

// Evidence records what earned the validated_through value. Source is seed
// when a person read a release, and verdict when a lane run proved it.
type Evidence struct {
	Source           EvidenceSource `yaml:"source"`
	VerdictAt        string         `yaml:"verdict_at"`
	CorpusDigest     string         `yaml:"corpus_digest"`
	AdapterVersion   int            `yaml:"adapter_version"`
	IndexerVersion   int            `yaml:"indexer_version"`
	RedactionVersion string         `yaml:"redaction_version"`
	ImageDigest      string         `yaml:"image_digest,omitempty"`
	RunURL           string         `yaml:"run_url,omitempty"`
	PullRequest      int            `yaml:"pull_request,omitempty"`
}

// HarnessRecord is one registry entry. Identity is the harness key.
type HarnessRecord struct {
	MinimumSupported string        `yaml:"minimum_supported"`
	ValidatedThrough string        `yaml:"validated_through"`
	ReleaseSource    ReleaseSource `yaml:"release_source"`
	Evidence         Evidence      `yaml:"evidence"`
}

// SupportedHarnesses returns the registry's harness keys in sorted order.
func (r Registry) SupportedHarnesses() []string {
	names := make([]string, 0, len(r.Harnesses))
	for name := range r.Harnesses {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Record returns the registry record for one harness.
func (r Registry) Record(harness string) (HarnessRecord, bool) {
	record, ok := r.Harnesses[harness]
	return record, ok
}

// ParseRegistry loads and validates the committed registry. A duplicate
// harness key, an unknown harness, a missing evidence block or an incomplete
// release source is refused rather than defaulted.
func ParseRegistry(data []byte) (Registry, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return Registry{}, fmt.Errorf("registry: parse YAML: %w", err)
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 {
		return Registry{}, fmt.Errorf("registry: document must hold one mapping")
	}
	if err := checkUniqueHarnessKeys(root.Content[0]); err != nil {
		return Registry{}, err
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	var registry Registry
	if err := decoder.Decode(&registry); err != nil {
		return Registry{}, fmt.Errorf("registry: decode: %w", err)
	}
	if err := registry.Validate(); err != nil {
		return Registry{}, err
	}
	return registry, nil
}

func checkUniqueHarnessKeys(document *yaml.Node) error {
	if document.Kind != yaml.MappingNode {
		return fmt.Errorf("registry: top level must be a mapping")
	}
	for i := 0; i+1 < len(document.Content); i += 2 {
		if document.Content[i].Value != "harnesses" {
			continue
		}
		harnesses := document.Content[i+1]
		if harnesses.Kind != yaml.MappingNode {
			return fmt.Errorf("registry: harnesses must be a mapping")
		}
		seen := make(map[string]bool)
		for j := 0; j+1 < len(harnesses.Content); j += 2 {
			name := harnesses.Content[j].Value
			if seen[name] {
				return fmt.Errorf("registry: duplicate harness record %q; one record per harness", name)
			}
			seen[name] = true
		}
	}
	return nil
}

// Validate checks the whole registry.
func (r Registry) Validate() error {
	if r.Version != RegistryFormatVersion {
		return fmt.Errorf("registry: version %d is not the supported version %d", r.Version, RegistryFormatVersion)
	}
	if len(r.Harnesses) == 0 {
		return fmt.Errorf("registry: declares no harness record; list at least one supported harness")
	}
	for _, name := range r.SupportedHarnesses() {
		if err := r.Harnesses[name].Validate(name); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks one record.
func (rec HarnessRecord) Validate(harness string) error {
	if !slices.Contains(allSupportedHarnesses(), harness) {
		return fmt.Errorf("registry: harness %q is not a harness this check supports", harness)
	}
	if strings.TrimSpace(rec.MinimumSupported) == "" {
		return fmt.Errorf("registry: harness %q has no minimum_supported", harness)
	}
	if strings.TrimSpace(rec.ValidatedThrough) == "" {
		return fmt.Errorf("registry: harness %q has no validated_through", harness)
	}
	if rec.ReleaseSource.Kind == "" {
		return fmt.Errorf("registry: harness %q has no release_source.kind", harness)
	}
	if err := validateReleaseSource(rec.ReleaseSource); err != nil {
		return fmt.Errorf("registry: harness %q: %w", harness, err)
	}
	if err := rec.Evidence.Validate(); err != nil {
		return fmt.Errorf("registry: harness %q: %w", harness, err)
	}
	return nil
}

func validateReleaseSource(source ReleaseSource) error {
	if _, err := ParseReleaseSourceKind(string(source.Kind)); err != nil {
		return err
	}
	if strings.TrimSpace(source.Identifier) == "" {
		return fmt.Errorf("release_source.identifier is required")
	}
	if source.UpstreamSignal == "" {
		return fmt.Errorf("release_source.upstream_signal is required")
	}
	if _, err := ParseUpstreamSignal(string(source.UpstreamSignal)); err != nil {
		return err
	}
	return nil
}

// Validate checks the evidence block. The block is required for a seed too.
func (e Evidence) Validate() error {
	if e.Source == "" {
		return fmt.Errorf("evidence is required and must name source seed or verdict")
	}
	source, err := ParseEvidenceSource(string(e.Source))
	if err != nil {
		return err
	}
	if strings.TrimSpace(e.VerdictAt) == "" {
		return fmt.Errorf("evidence.verdict_at is required")
	}
	if strings.TrimSpace(e.CorpusDigest) == "" {
		return fmt.Errorf("evidence.corpus_digest is required")
	}
	if e.AdapterVersion < 1 || e.IndexerVersion < 1 {
		return fmt.Errorf("evidence adapter_version and indexer_version are required and positive")
	}
	if strings.TrimSpace(e.RedactionVersion) == "" {
		return fmt.Errorf("evidence.redaction_version is required")
	}
	if source == EvidenceSourceVerdict {
		if strings.TrimSpace(e.ImageDigest) == "" {
			return fmt.Errorf("evidence.image_digest is required for a verdict")
		}
		if strings.TrimSpace(e.RunURL) == "" {
			return fmt.Errorf("evidence.run_url is required for a verdict")
		}
		if e.PullRequest < 0 {
			return fmt.Errorf("evidence.pull_request cannot be negative")
		}
	}
	return nil
}

// UpdateValidated returns a copy of the registry with one harness record's
// validated_through and evidence replaced. Every other record is unchanged.
func (r Registry) UpdateValidated(harness, validatedThrough string, evidence Evidence) (Registry, error) {
	record, ok := r.Harnesses[harness]
	if !ok {
		return Registry{}, fmt.Errorf("registry: harness %q has no record to update", harness)
	}
	if strings.TrimSpace(validatedThrough) == "" {
		return Registry{}, fmt.Errorf("registry: refusing to record an empty validated_through for %q", harness)
	}
	if compareVersions(validatedThrough, record.ValidatedThrough) < 0 {
		return Registry{}, fmt.Errorf("registry: refusing to lower %q validated_through from %q to %q", harness, record.ValidatedThrough, validatedThrough)
	}
	if err := evidence.Validate(); err != nil {
		return Registry{}, fmt.Errorf("registry: harness %q: %w", harness, err)
	}
	updated := r.clone()
	record.ValidatedThrough = validatedThrough
	record.Evidence = evidence
	updated.Harnesses[harness] = record
	if err := updated.Validate(); err != nil {
		return Registry{}, err
	}
	return updated, nil
}

func (r Registry) clone() Registry {
	copied := Registry{Version: r.Version, Harnesses: make(map[string]HarnessRecord, len(r.Harnesses))}
	for key, value := range r.Harnesses {
		copied.Harnesses[key] = value
	}
	return copied
}

// Marshal renders the registry deterministically so the committed file and a
// reporter-written branch carry the same bytes for unchanged records.
func (r Registry) Marshal() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "version"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", r.Version)},
	)
	harnesses := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, name := range r.SupportedHarnesses() {
		record := r.Harnesses[name]
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
		valueNode := &yaml.Node{}
		if err := valueNode.Encode(record); err != nil {
			return nil, fmt.Errorf("registry: encode %q: %w", name, err)
		}
		harnesses.Content = append(harnesses.Content, keyNode, valueNode)
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "harnesses"},
		harnesses,
	)
	var out strings.Builder
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return nil, fmt.Errorf("registry: marshal: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("registry: marshal: %w", err)
	}
	return []byte(out.String()), nil
}

// LoadRegistryFile reads and validates a registry file from disk.
func LoadRegistryFile(path string) (Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Registry{}, fmt.Errorf("registry: read %s: %w", path, err)
	}
	return ParseRegistry(data)
}

// LoadRegistry reads the committed registry.yaml from an FS rooted at the
// package directory (embedded or a mounted read-only corpus directory).
func LoadRegistry(fsys fs.FS) (Registry, error) {
	data, err := fs.ReadFile(fsys, "registry.yaml")
	if err != nil {
		return Registry{}, fmt.Errorf("registry: read registry.yaml: %w", err)
	}
	return ParseRegistry(data)
}

// compareVersions orders two release versions by their numeric dot segments.
// It is used only for the reporter's no-downgrade guard, never as a
// compatibility oracle.
func compareVersions(a, b string) int {
	parse := func(version string) []string {
		return strings.Split(strings.TrimPrefix(strings.TrimSpace(version), "v"), ".")
	}
	left, right := parse(a), parse(b)
	for i := 0; i < len(left) || i < len(right); i++ {
		var x, y string
		if i < len(left) {
			x = left[i]
		}
		if i < len(right) {
			y = right[i]
		}
		xi, xerr := strconv.Atoi(x)
		yi, yerr := strconv.Atoi(y)
		if xerr == nil && yerr == nil {
			if xi < yi {
				return -1
			}
			if xi > yi {
				return 1
			}
			continue
		}
		if comparison := strings.Compare(x, y); comparison != 0 {
			return comparison
		}
	}
	return 0
}
