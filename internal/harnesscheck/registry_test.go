package harnesscheck

import (
	"bytes"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

const registryCasesPath = "testdata/registry_cases.yaml"

func TestRegistryCases(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(registryCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string `yaml:"name"`
			YAML  string `yaml:"yaml"`
			Error string `yaml:"error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			registry, err := ParseRegistry([]byte(row.YAML))
			if row.Error == "" {
				if err != nil {
					t.Fatalf("unexpected registry error: %v", err)
				}
				if len(registry.Harnesses) == 0 {
					t.Fatal("valid registry decoded no harnesses")
				}
				return
			}
			if err == nil {
				t.Fatal("invalid registry was accepted")
			}
			if !strings.Contains(err.Error(), row.Error) {
				t.Fatalf("error %q does not contain %q", err.Error(), row.Error)
			}
		})
	}
}

func TestEmbeddedRegistryAndCorpus(t *testing.T) {
	t.Parallel()
	registry, err := LoadRegistry(DefaultFS)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := registry.SupportedHarnesses(), []string{harnessClaudeCode, harnessCodex}; !reflect.DeepEqual(got, want) {
		t.Fatalf("supported harnesses = %v, want %v", got, want)
	}
	for _, harness := range registry.SupportedHarnesses() {
		record := registry.Harnesses[harness]
		digest, err := CorpusDigest(DefaultFS, harness)
		if err != nil {
			t.Fatalf("corpus digest %s: %v", harness, err)
		}
		if record.Evidence.CorpusDigest != digest {
			t.Fatalf("registry %s corpus_digest %s != committed corpus digest %s", harness, record.Evidence.CorpusDigest, digest)
		}
		index, err := LoadCorpus(DefaultFS, harness)
		if err != nil {
			t.Fatalf("load corpus %s: %v", harness, err)
		}
		if len(index.Fixtures) == 0 {
			t.Fatalf("corpus %s has no fixture rows", harness)
		}
	}
	raw, err := registry.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	committed, err := fs.ReadFile(DefaultFS, "registry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, committed) {
		t.Fatalf("committed registry.yaml differs from its canonical marshal output:\ncommitted:\n%s\nmarshal:\n%s", committed, raw)
	}
	parsed, err := ParseRegistry(raw)
	if err != nil {
		t.Fatalf("re-parse marshaled registry: %v", err)
	}
	if !reflect.DeepEqual(parsed, registry) {
		t.Fatalf("registry marshal round-trip changed the record\n%s", raw)
	}
}

func TestUpdateValidatedChangesOnlyOneRecord(t *testing.T) {
	t.Parallel()
	registry, err := LoadRegistry(DefaultFS)
	if err != nil {
		t.Fatal(err)
	}
	evidence := Evidence{
		Source:           EvidenceSourceVerdict,
		VerdictAt:        "2026-12-20T00:00:00Z",
		CorpusDigest:     "sha256:new",
		AdapterVersion:   6,
		IndexerVersion:   31,
		RedactionVersion: "3.2.1",
		ImageDigest:      "sha256:image",
		RunURL:           "https://example.test/run/1",
		PullRequest:      9,
	}
	updated, err := registry.UpdateValidated(harnessClaudeCode, "2.2.0", evidence)
	if err != nil {
		t.Fatal(err)
	}
	otherBefore := registry.Harnesses[harnessCodex]
	otherAfter := updated.Harnesses[harnessCodex]
	if !reflect.DeepEqual(otherBefore, otherAfter) {
		t.Fatalf("updating claude-code changed the codex record: %+v -> %+v", otherBefore, otherAfter)
	}
	got := updated.Harnesses["claude-code"]
	if got.ValidatedThrough != "2.2.0" || got.Evidence != evidence {
		t.Fatalf("updated record = %+v", got)
	}
	if updated.Harnesses[harnessClaudeCode].MinimumSupported != registry.Harnesses[harnessClaudeCode].MinimumSupported {
		t.Fatal("minimum_supported changed")
	}
}
