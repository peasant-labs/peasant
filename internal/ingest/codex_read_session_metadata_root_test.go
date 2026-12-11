package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/schema"
)

func TestCodexReadSessionMetadataMatchesConfiguredRoot(t *testing.T) {
	tmp := t.TempDir()
	root1 := filepath.Join(tmp, "codex-root-1", "sessions")
	root2 := filepath.Join(tmp, "codex-root-2", "sessions")
	sid := SessionID("99999999-9999-4999-8999-999999999999")
	parsedID, err := schema.NewSessionID(string(sid))
	if err != nil {
		t.Fatal(err)
	}
	parsedProject, err := schema.NewProjectHash(strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}

	hostDir := filepath.Join(tmp, "managed", "host")
	sessionDir := filepath.Join(hostDir, string(sid))
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(root2, "2026", "11", "29", "rollout-2026-11-29T00-00-00-"+string(sid)+".jsonl")
	adapterVer := 4
	meta := UnifiedMetadata{
		SchemaVersion:  CurrentSchemaVersion,
		AdapterVersion: &adapterVer,
		SessionID:      parsedID,
		ModelHarness:   HarnessCodex,
		Model:          "synthetic-model",
		HostSlug:       "host",
		Timestamp:      TimestampInfo{Start: 1000, End: 2000},
		Project:        ProjectInfo{Name: "repo", Hash: parsedProject, FilePath: "/tmp/repo"},
		Source:         SourceInfo{Format: SourceFormatJSONL, FilePath: sourcePath},
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, string(sid)+"--metadata.json"), metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, string(sid)+"--transcript.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &Pipeline{
		fs: &OSFileSystem{},
		config: PipelineConfig{
			DryRun: true,
			Sources: map[Harness]SourceConfig{
				HarnessCodex: {
					Enabled: true,
					Paths:   []ResolvedPath{ResolvedPath(root1), ResolvedPath(root2)},
				},
			},
		},
	}
	got, err := p.readSessionMetadata(hostDir, sid, "test")
	if err != nil {
		t.Fatalf("readSessionMetadata: %v", err)
	}
	if got == nil {
		t.Fatal("readSessionMetadata returned nil")
	}
	if got.session.OriginalRoot != ResolvedPath(root2) {
		t.Fatalf("OriginalRoot = %q, want %q", got.session.OriginalRoot, root2)
	}
}
