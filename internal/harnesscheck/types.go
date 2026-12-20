package harnesscheck

import (
	"fmt"
	"strings"

	"github.com/peasant-labs/schema"
)

// Closed sets. Each is a named string type parsed at the boundary and
// compared by typed constant downstream, never by a bare literal.

// ReleaseSourceKind identifies where a harness publishes its releases.
type ReleaseSourceKind string

const (
	ReleaseSourceNPM           ReleaseSourceKind = "npm"
	ReleaseSourceGitHubRelease ReleaseSourceKind = "github-release"
)

// ParseReleaseSourceKind validates one release source kind.
func ParseReleaseSourceKind(raw string) (ReleaseSourceKind, error) {
	switch kind := ReleaseSourceKind(raw); kind {
	case ReleaseSourceNPM, ReleaseSourceGitHubRelease:
		return kind, nil
	default:
		return "", fmt.Errorf("harness release source kind %q is not npm or github-release", raw)
	}
}

// UpstreamSignal identifies the optional upstream change summary source.
type UpstreamSignal string

const (
	UpstreamSignalNone       = "none"
	UpstreamSignalChangelog  = "changelog"
	UpstreamSignalSourceTags = "source-tags"
)

// ParseUpstreamSignal validates one upstream signal value.
func ParseUpstreamSignal(raw string) (UpstreamSignal, error) {
	switch signal := UpstreamSignal(raw); signal {
	case UpstreamSignalNone, UpstreamSignalChangelog, UpstreamSignalSourceTags:
		return signal, nil
	default:
		return "", fmt.Errorf("harness upstream_signal %q is not none, changelog or source-tags", raw)
	}
}

// EvidenceSource distinguishes a seeded record from a proven verdict.
type EvidenceSource string

const (
	EvidenceSourceSeed    EvidenceSource = "seed"
	EvidenceSourceVerdict EvidenceSource = "verdict"
)

// ParseEvidenceSource validates one evidence source.
func ParseEvidenceSource(raw string) (EvidenceSource, error) {
	switch source := EvidenceSource(raw); source {
	case EvidenceSourceSeed, EvidenceSourceVerdict:
		return source, nil
	default:
		return "", fmt.Errorf("evidence source %q is not seed or verdict", raw)
	}
}

// FixtureSource identifies where a corpus fixture came from.
type FixtureSource string

const (
	FixtureSourceCanary  FixtureSource = "canary"
	FixtureSourceHistory FixtureSource = "history"
)

// ParseFixtureSource validates one fixture source.
func ParseFixtureSource(raw string) (FixtureSource, error) {
	switch source := FixtureSource(raw); source {
	case FixtureSourceCanary, FixtureSourceHistory:
		return source, nil
	default:
		return "", fmt.Errorf("fixture source %q is not canary or history", raw)
	}
}

// SubstitutionCategory is the closed set of substitutions a history fixture's
// privacy pass records. Engine categories keep the engine's own names; names
// is the explicit personal-name list substitution the engine never performs.
type SubstitutionCategory string

const (
	SubstitutionPaths   SubstitutionCategory = "paths"
	SubstitutionSecrets SubstitutionCategory = "secrets"
	SubstitutionPII     SubstitutionCategory = "pii"
	SubstitutionProject SubstitutionCategory = "project"
	SubstitutionNames   SubstitutionCategory = "names"
)

// ParseSubstitutionCategory validates one substitution category.
func ParseSubstitutionCategory(raw string) (SubstitutionCategory, error) {
	switch category := SubstitutionCategory(raw); category {
	case SubstitutionPaths, SubstitutionSecrets, SubstitutionPII, SubstitutionProject, SubstitutionNames:
		return category, nil
	default:
		return "", fmt.Errorf("substitution category %q is not one of paths, secrets, pii, project or names", raw)
	}
}

// AssertionID is the closed set of named assertions in a verdict.
type AssertionID string

const (
	AssertionCorpusIngest             AssertionID = "corpus.ingest"
	AssertionCorpusNoUnclassifiedKind AssertionID = "corpus.no-unclassified-kind"
	AssertionCorpusCoverage           AssertionID = "corpus.coverage"
	AssertionCanaryIngest             AssertionID = "canary.ingest"
	AssertionCanaryNoUnclassifiedKind AssertionID = "canary.no-unclassified-kind"
)

// AssertionIDs is the canonical assertion order. Primary assertions and
// deterministic reports follow it.
var AssertionIDs = []AssertionID{
	AssertionCorpusIngest,
	AssertionCorpusNoUnclassifiedKind,
	AssertionCorpusCoverage,
	AssertionCanaryIngest,
	AssertionCanaryNoUnclassifiedKind,
}

// IsCorpus reports whether this assertion belongs to the single corpus job.
func (id AssertionID) IsCorpus() bool {
	return id == AssertionCorpusIngest || id == AssertionCorpusNoUnclassifiedKind || id == AssertionCorpusCoverage
}

// IsCanary reports whether this assertion belongs to the paired canary jobs.
func (id AssertionID) IsCanary() bool {
	return id == AssertionCanaryIngest || id == AssertionCanaryNoUnclassifiedKind
}

// JobName is the closed set of lane jobs.
type JobName string

const (
	JobCorpus    = "corpus"
	JobControl   = "A"
	JobUnderTest = "B"
)

// JobStatus is the closed set for a job's completion state.
type JobStatus string

const (
	JobStatusComplete JobStatus = "complete"
	JobStatusNoResult JobStatus = "no_result"
)

// ParseJobStatus validates one job status.
func ParseJobStatus(raw string) (JobStatus, error) {
	switch status := JobStatus(raw); status {
	case JobStatusComplete, JobStatusNoResult:
		return status, nil
	default:
		return "", fmt.Errorf("job status %q is not complete or no_result", raw)
	}
}

// AssertionResult is the closed set of one assertion result for one job.
type AssertionResult string

const (
	ResultPass   = "pass"
	ResultFail   = "fail"
	ResultNotRun = "not_run"
)

// ParseAssertionResult validates one assertion result.
func ParseAssertionResult(raw string) (AssertionResult, error) {
	switch result := AssertionResult(raw); result {
	case ResultPass, ResultFail, ResultNotRun:
		return result, nil
	default:
		return "", fmt.Errorf("assertion result %q is not pass, fail or not_run", raw)
	}
}

// RunName is the closed set of derived run names.
type RunName string

const (
	RunPassed         RunName = "passed"
	RunDrift          RunName = "drift"
	RunDefect         RunName = "defect"
	RunInfrastructure RunName = "infrastructure"
)

// IssueClass is the closed set of finding classes.
type IssueClass string

const (
	ClassDrift  IssueClass = "drift"
	ClassDefect IssueClass = "defect"
)

// Issue labels. The two finding classes map to the existing repository
// labels; a harness label is added beside them.
const (
	LabelDrift  = "harness-drift"
	LabelDefect = "harness-defect"
)

// Supported harness keys come from the schema contract's closed set.
var (
	harnessClaudeCode = string(schema.HarnessClaudeCode)
	harnessCodex      = string(schema.HarnessCodex)
)

// HarnessLabel returns the per-harness label such as harness:claude-code.
func HarnessLabel(harness string) string {
	return "harness:" + strings.TrimSpace(harness)
}

// validReleaseVersion accepts only the characters release versions use, so a
// version can never carry shell syntax into a printed reproduce command.
func validReleaseVersion(version string) bool {
	if version == "" {
		return false
	}
	for _, r := range version {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_', r == '+':
		default:
			return false
		}
	}
	return true
}

// ValidateReleaseVersion checks one release version at a trust boundary.
func ValidateReleaseVersion(version string) error {
	if !validReleaseVersion(version) {
		return fmt.Errorf("release version %q contains characters outside letters, digits, dot, dash, underscore and plus", version)
	}
	return nil
}
