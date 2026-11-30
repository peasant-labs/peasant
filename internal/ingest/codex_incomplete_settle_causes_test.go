package ingest_test

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/codex_incomplete_settle_causes.yaml
var codexIncompleteSettleCausesYAML []byte

//go:embed testdata/codex_incomplete_settle_causes.manifest.yaml
var codexIncompleteSettleCausesManifestYAML []byte

type codexIncompleteSettleCauseCase struct {
	Name               string            `yaml:"name"`
	Files              map[string]string `yaml:"files"`
	SessionFile        string            `yaml:"sessionFile"`
	SessionID          string            `yaml:"sessionID"`
	ExpectedPolicy     string            `yaml:"expectedPolicy"`
	ExpectedDiagnostic string            `yaml:"expectedDiagnostic"`
}

func loadCodexIncompleteSettleCauseCases(t *testing.T) []codexIncompleteSettleCauseCase {
	t.Helper()
	var fixture struct {
		Cases []codexIncompleteSettleCauseCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(codexIncompleteSettleCausesYAML, &fixture); err != nil {
		t.Fatalf("decode codex incomplete settle causes fixture: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(codexIncompleteSettleCausesManifestYAML, "codex incomplete settle causes")
	if err != nil {
		t.Fatalf("decode codex incomplete settle causes manifest: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "codex incomplete settle causes"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

func codexIncompleteSettleCauseByName(t *testing.T, name string) codexIncompleteSettleCauseCase {
	t.Helper()
	for _, tc := range loadCodexIncompleteSettleCauseCases(t) {
		if tc.Name == name {
			return tc
		}
	}
	t.Fatalf("codex incomplete settle cause %q not found in fixture", name)
	return codexIncompleteSettleCauseCase{}
}

func TestCodexIncompleteSettleCauses(t *testing.T) {
	cases := loadCodexIncompleteSettleCauseCases(t)

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			wantPolicy, err := ingest.NewIncompleteSettlePolicy(tc.ExpectedPolicy)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			for relPath, content := range tc.Files {
				fullPath := filepath.Join(root, filepath.FromSlash(relPath))
				if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			sessionID, err := ingest.NewSessionID(tc.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			session := ingest.DiscoveredSession{
				SessionID:    sessionID,
				Harness:      ingest.HarnessCodex,
				SourcePath:   ingest.ResolvedPath(filepath.Join(root, filepath.FromSlash(tc.SessionFile))),
				SourceFormat: ingest.SourceFormatJSONL,
			}
			allocator := func(index int) schema.SourceEntryRef {
				return schema.SourceEntryRef(fmt.Sprintf("e_%d", index+1))
			}
			source := ingest.NewCodexFileSource(&ingest.OSFileSystem{})
			history, err := ingest.CaptureCodexHistory(t.Context(), source, session, ingest.NewCodexRefRegistry(allocator))
			if err != nil {
				t.Fatalf("CaptureCodexHistory: %v", err)
			}
			if history.Completeness != indexformat.GenerationCompletenessIncompleteNew {
				t.Fatalf("Completeness = %q, want %q", history.Completeness, indexformat.GenerationCompletenessIncompleteNew)
			}
			if history.IncompleteSettle != wantPolicy {
				t.Fatalf("IncompleteSettle = %s, want %s", history.IncompleteSettle, wantPolicy)
			}
			if tc.ExpectedDiagnostic != "" {
				found := false
				for _, diag := range history.Diagnostics {
					if diag.ErrorType == tc.ExpectedDiagnostic {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("Diagnostics = %+v, want errorType %q", history.Diagnostics, tc.ExpectedDiagnostic)
				}
			}
		})
	}
}

func TestCodexDerivationIncompleteCauseString(t *testing.T) {
	tests := []struct {
		cause ingest.CodexDerivationIncompleteCause
		want  string
	}{
		{ingest.CodexDerivationComplete, "complete"},
		{ingest.CodexDerivationIncompleteOwnFile, "own_file"},
		{ingest.CodexDerivationIncompleteCrossFile, "cross_file"},
		{ingest.CodexDerivationIncompleteCause(99), "unknown"},
	}
	for _, tc := range tests {
		if got := tc.cause.String(); got != tc.want {
			t.Fatalf("CodexDerivationIncompleteCause(%d).String() = %q, want %q", tc.cause, got, tc.want)
		}
	}
}
