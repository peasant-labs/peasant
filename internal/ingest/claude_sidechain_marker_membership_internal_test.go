package ingest

import (
	_ "embed"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/claude_identity.yaml
var claudeIdentityMembershipYAML []byte

// TestClaudeSidechainMarkerMembership pins which record kinds must carry
// isSidechain before a subagent transcript can prove its owner. Every kind of
// the production census is listed as marked or unmarked, so a conversation kind
// cannot lose its marker requirement unseen. Every listed unmarked kind
// must be admitted without the marker and appear in at least one fixture case.
func TestClaudeSidechainMarkerMembership(t *testing.T) {
	var corpus struct {
		Marked   []string `yaml:"required_marked_record_kinds"`
		Unmarked []string `yaml:"required_unmarked_record_kinds"`
		Cases    []struct {
			Files []struct {
				Lines []string `yaml:"lines"`
			} `yaml:"files"`
		} `yaml:"cases"`
	}
	if err := yaml.Unmarshal(claudeIdentityMembershipYAML, &corpus); err != nil {
		t.Fatal(err)
	}
	if len(corpus.Marked) == 0 || len(corpus.Unmarked) == 0 {
		t.Fatal("the fixture names no marked or no unmarked record kinds")
	}
	marked := make(map[string]bool, len(corpus.Marked))
	for _, kind := range corpus.Marked {
		if marked[kind] {
			t.Fatalf("duplicate marked record kind %q", kind)
		}
		marked[kind] = true
		if !claudeRecordNeedsSidechainMarker(kind) {
			t.Fatalf("record kind %q no longer needs the sidechain marker", kind)
		}
	}
	for _, kind := range claudeStrictRecordKinds() {
		if !marked[kind] && !slices.Contains(corpus.Unmarked, kind) {
			t.Fatalf("record kind %q is in neither the fixture's marked nor its unmarked kinds", kind)
		}
	}
	var lines []string
	for _, fixture := range corpus.Cases {
		for _, file := range fixture.Files {
			lines = append(lines, file.Lines...)
		}
	}
	all := strings.Join(lines, "\n")
	seen := make(map[string]bool, len(corpus.Unmarked))
	for _, kind := range corpus.Unmarked {
		if seen[kind] {
			t.Fatalf("duplicate unmarked record kind %q", kind)
		}
		seen[kind] = true
		if claudeRecordNeedsSidechainMarker(kind) {
			t.Fatalf("record kind %q is refused without the sidechain marker", kind)
		}
		if !strings.Contains(all, `"type":"`+kind+`"`) {
			t.Fatalf("unmarked record kind %q has no fixture case line", kind)
		}
	}
	if !claudeRecordNeedsSidechainMarker("") {
		t.Fatal("a record without a kind no longer needs the sidechain marker")
	}
}

// TestClaudeNativeAgentProofNeedsAMarkedLine proves that lines allowed to omit
// isSidechain cannot supply the native proof on their own.
func TestClaudeNativeAgentProofNeedsAMarkedLine(t *testing.T) {
	var corpus struct {
		Required []string `yaml:"required_native_proof_names"`
		Proofs   []struct {
			Name   string   `yaml:"name"`
			Proved bool     `yaml:"proved"`
			Lines  []string `yaml:"lines"`
		} `yaml:"native_proofs"`
	}
	if err := yaml.Unmarshal(claudeIdentityMembershipYAML, &corpus); err != nil {
		t.Fatal(err)
	}
	present := make(map[string]bool, len(corpus.Proofs))
	for _, proof := range corpus.Proofs {
		present[proof.Name] = true
		t.Run(proof.Name, func(t *testing.T) {
			var evidence ClaudeTranscriptEvidence
			mineClaudeIdentity([]byte(strings.Join(proof.Lines, "\n")+"\n"), &evidence)
			if evidence.NativeAgentValid != proof.Proved {
				t.Fatalf("native agent proof = %t, want %t", evidence.NativeAgentValid, proof.Proved)
			}
		})
	}
	for _, name := range corpus.Required {
		if !present[name] {
			t.Fatalf("native proof case %q is missing", name)
		}
	}
}
