package perf_test

import (
	regexp "github.com/wasilibs/go-re2"
	"os"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/perf"
)

// This file pins the shared benchmark spec document (the Local Profile JSON v1
// contract at docs/benchmarks/local-profile-json-v1.md) to the perf catalogs.
// The doc names stage identifiers and counter names in backticks; each one must
// validate against the closed StageID / CounterName sets, so a typo in the spec
// (for example pull.skip_gate instead of the emitted pull.skip-gate) fails here
// instead of silently sending jq queries after spans the profiles never contain.
// The check is one-directional by design: the doc intentionally names only the
// subset of the catalog it documents.

// specTokenRE matches a backticked perf-namespaced identifier in the spec doc:
// the push, pull, and redaction namespaces are the ones the perf package owns.
// Other dotted tokens in the doc (server-side `village.publish.*` spans, the
// `private.*` redaction rule namespace) belong to other components' catalogs.
var specTokenRE = regexp.MustCompile("^(push|pull|redaction)\\.[a-z0-9_.-]+$")

// TestProfileSpecDocTokensMatchCatalog validates every backticked
// push.*/pull.*/redaction.* token in the shared spec against the closed perf
// catalogs: each must be a known StageID or a known CounterName. A token that
// validates as neither is a spec drift — an identifier no profile can emit.
func TestProfileSpecDocTokensMatchCatalog(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../docs/benchmarks/local-profile-json-v1.md")
	if err != nil {
		t.Fatal(err)
	}

	tokens := 0
	for lineNum, line := range strings.Split(string(raw), "\n") {
		for _, token := range extractBackticked(line) {
			if !specTokenRE.MatchString(token) {
				continue
			}
			tokens++
			if err := perf.StageID(token).Validate(); err == nil {
				continue
			}
			if err := perf.CounterName(token).Validate(); err == nil {
				continue
			}
			t.Errorf("docs/benchmarks/local-profile-json-v1.md:%d: %q matches no perf.StageID and no perf.CounterName; fix the typo in the doc or add the identifier to the perf catalog", lineNum+1, token)
		}
	}
	if tokens == 0 {
		t.Fatal("spec doc yielded no perf-namespaced tokens; the scanner or the doc is broken")
	}
}

// extractBackticked returns the backtick-delimited tokens of one line. Simple
// scanning, no markdown parsing: the spec uses backticks only for code spans.
func extractBackticked(line string) []string {
	var tokens []string
	rest := line
	for {
		open := strings.IndexByte(rest, '`')
		if open < 0 {
			return tokens
		}
		rest = rest[open+1:]
		end := strings.IndexByte(rest, '`')
		if end < 0 {
			return tokens
		}
		tokens = append(tokens, rest[:end])
		rest = rest[end+1:]
	}
}
