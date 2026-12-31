package store

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/redact"
)

const (
	redactionPolicyDigestDomain = "peasant/redaction-policy/v1"

	// RedactModuleVersion is the version of the redaction module this build
	// uses. The rule-set version is not enough: the module can change what a
	// rule matches, or how matches that overlap are settled, and keep it. A
	// test holds this value equal to go.mod.
	RedactModuleVersion = "v0.2.1"

	// GoRE2ModuleVersion is the version of the regular expression engine that
	// matches the rules. go.mod sets it apart from the redact module, so it can
	// change what a rule matches while RedactModuleVersion stays the same. The
	// same test holds it equal to go.mod.
	GoRE2ModuleVersion = "v1.13.0"

	// RedactionStepsVersion is the version of what Peasant does around the
	// engine: which strings of an entry it reads, how it reads the provider's
	// extra document, and what it puts back after the rules ran. Raise it when
	// push.RedactEntries gives another result for the same entry and policy.
	RedactionStepsVersion = 1

	// NoRedactionChoices is the choices digest of a result that no person's
	// choice to hide or keep a specific finding shaped.
	NoRedactionChoices = "none"
)

// RedactionPolicy is everything that decides which findings redaction makes
// in a given text.
//
// Every field is part of the digest. A field that is not in the digest would let
// stale findings be used after that input changed. A person's choices about
// single findings are not here: they are applied on top of the findings, so
// they shape the output and not the findings (see
// RedactedProjection.ChoicesDigest).
type RedactionPolicy struct {
	Level          redact.RedactionLevel
	RuleSetVersion string
	// CustomPatterns are the configured patterns as the engine takes them, from
	// config.CustomPatternsToUserPatterns, in their configured order. The order
	// is part of the policy: of two patterns that match the same text, the
	// first one gives the replacement.
	CustomPatterns []redact.UserPattern
	XDG            redact.XDGPaths
	EngineIdentity string
}

// CurrentRedactionPolicy returns the policy of the engine in this build with
// the given configuration.
func CurrentRedactionPolicy(level redact.RedactionLevel, patterns []redact.UserPattern, xdg redact.XDGPaths) RedactionPolicy {
	return RedactionPolicy{Level: level, RuleSetVersion: redact.Version(), CustomPatterns: patterns, XDG: xdg, EngineIdentity: string(redact.EngineIdentity())}
}

// redactionCode is the versions of the code that makes and stores findings.
// They come from the build, so a caller cannot leave them out of a policy.
type redactionCode struct {
	Module string
	GoRE2  string
	Steps  int
	Format int
}

// Digest returns the policy digest, as a 64-character lowercase hex string.
//
// The digest is a SHA-256 over every field and the versions of the code that
// makes the findings, in a fixed order, with an explicit length prefix per
// value. A field that is empty encodes as empty and not as absent, so "no
// custom patterns" is one value and not two.
func (p RedactionPolicy) Digest() (string, error) {
	return p.digest(redactionCode{Module: RedactModuleVersion, GoRE2: GoRE2ModuleVersion, Steps: RedactionStepsVersion, Format: findings.FormatVersion})
}

func (p RedactionPolicy) digest(code redactionCode) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	values := []string{
		code.Module, code.GoRE2, strconv.Itoa(code.Steps), strconv.Itoa(code.Format),
		string(p.Level), p.RuleSetVersion,
		p.XDG.DataHome, p.XDG.ConfigHome, p.XDG.StateHome,
		p.EngineIdentity,
		strconv.Itoa(len(p.CustomPatterns)),
	}
	for _, pattern := range p.CustomPatterns {
		values = append(values, pattern.ID, string(pattern.Category), pattern.Pattern, pattern.Replacement)
	}
	return findings.DigestOf(redactionPolicyDigestDomain, values...).String(), nil
}

// Validate refuses a policy that cannot name its own result.
func (p RedactionPolicy) Validate() error {
	return validatePolicyColumns(p.Level, p.RuleSetVersion, p.EngineIdentity)
}

// validatePolicyColumns checks the policy inputs a stored projection also
// records in its own columns.
func validatePolicyColumns(level redact.RedactionLevel, ruleSetVersion, engineIdentity string) error {
	if !level.IsValid() {
		return fmt.Errorf("store: redaction level %q is not one of %v; a redaction cannot be named without its level; pass the level the redactor was built with", level, redact.AllRedactionLevels())
	}
	if ruleSetVersion == "" {
		return fmt.Errorf("store: the redaction rule-set version is empty; a redaction cannot be named without the rules that made it; pass redact.Version()")
	}
	if _, err := redact.NewEngineName(engineIdentity); err != nil {
		return fmt.Errorf("store: a redaction cannot be named without the engine that made it; pass redact.EngineIdentity(): %w", err)
	}
	return nil
}

// isLowerHexDigest reports whether value is a 64-character lowercase hex
// digest. Lowercase is required because two spellings of one digest would name
// two results.
func isLowerHexDigest(value string) bool {
	return validHexDigest(value) && strings.ToLower(value) == value
}
