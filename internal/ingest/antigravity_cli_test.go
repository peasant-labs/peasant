package ingest_test

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/antigravity_cli.yaml
var antigravityCLICasesYAML []byte

//go:embed testdata/antigravity_cli.manifest.yaml
var antigravityCLIManifestYAML []byte

type antigravityCLIFixtureSession struct {
	ID             string `yaml:"id"`
	TranscriptFull string `yaml:"transcriptFull"`
	Transcript     string `yaml:"transcript"`
}

type antigravityCLICase struct {
	Name                    string                         `yaml:"name"`
	Sessions                []antigravityCLIFixtureSession `yaml:"sessions"`
	ExtraFiles              map[string]string              `yaml:"extraFiles"`
	DBSetupSQL              string                         `yaml:"dbSetupSQL"`
	WantSessionIDs          []string                       `yaml:"wantSessionIDs"`
	WantSourceSuffix        string                         `yaml:"wantSourceSuffix"`
	WantTitle               string                         `yaml:"wantTitle"`
	WantTitlePrefix         string                         `yaml:"wantTitlePrefix"`
	WantTitleLenMax         int                            `yaml:"wantTitleLenMax"`
	WantSessionCWD          *string                        `yaml:"wantSessionCWD"`
	WantProjectName         string                         `yaml:"wantProjectName"`
	WantMetaCWD             *string                        `yaml:"wantMetaCWD"`
	WantZeroGitCalls        bool                           `yaml:"wantZeroGitCalls"`
	WantChildID             string                         `yaml:"wantChildID"`
	WantChildParent         string                         `yaml:"wantChildParent"`
	WantChildAgent          string                         `yaml:"wantChildAgent"`
	WantChildCWD            string                         `yaml:"wantChildCWD"`
	WantParentSubagentCount int                            `yaml:"wantParentSubagentCount"`
	WantTokensIn            *int                           `yaml:"wantTokensIn"`
	WantTokensOut           *int                           `yaml:"wantTokensOut"`
	WantModel               string                         `yaml:"wantModel"`
	WantWarningLocation     string                         `yaml:"wantWarningLocation"`
	WantTimestampEndMs      *int64                         `yaml:"wantTimestampEndMs"`
}

func TestAntigravityCLIAdapterCases(t *testing.T) {
	t.Parallel()
	var doc struct {
		Cases            []antigravityCLICase `yaml:"cases"`
		DeniedSQLQueries []struct {
			Name string `yaml:"name"`
			SQL  string `yaml:"sql"`
		} `yaml:"deniedSQLQueries"`
	}
	if err := testutil.DecodeFixtureYAML(antigravityCLICasesYAML, &doc); err != nil {
		t.Fatalf("decode antigravity_cli.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(antigravityCLIManifestYAML, "antigravity cli adapter")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	seen := make(map[string]bool, len(doc.Cases))
	for _, tc := range doc.Cases {
		if tc.Name == "" || seen[tc.Name] {
			t.Fatalf("empty or duplicate case %q", tc.Name)
		}
		seen[tc.Name] = true
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "antigravity cli adapter"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for _, ses := range tc.Sessions {
				logsDir := filepath.Join(root, "brain", ses.ID, ".system_generated", "logs")
				if err := os.MkdirAll(logsDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if ses.TranscriptFull != "" {
					if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(ses.TranscriptFull), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if ses.Transcript != "" {
					if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(ses.Transcript), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for rel, body := range tc.ExtraFiles {
				abs := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.DBSetupSQL != "" {
				conn, err := sqlite.OpenConn(filepath.Join(root, "conversation_summaries.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
				if err != nil {
					t.Fatal(err)
				}
				for _, stmt := range strings.Split(tc.DBSetupSQL, ";") {
					stmt = strings.TrimSpace(stmt)
					if stmt == "" {
						continue
					}
					if err := sqlitex.ExecuteTransient(conn, stmt, nil); err != nil {
						_ = conn.Close()
						t.Fatalf("seed DB (%s): %v", stmt, err)
					}
				}
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			}

			git := &checkoutCountingGit{StubGitResolver: testutil.DefaultGitResolver()}
			adapter := ingest.NewAntigravityCLIAdapter(&ingest.OSFileSystem{}, git, salt.Salt{})
			if _, ok := any(adapter).(ingest.TranscriptMetadataExtractor); ok {
				t.Fatal("AntigravityCLIAdapter must NOT implement TranscriptMetadataExtractor")
			}

			sessions, err := adapter.Discover(ctx, ingest.SourceConfig{
				Enabled: true,
				Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(root)},
			})
			if err != nil {
				t.Fatalf("Discover: %v", err)
			}
			var gotIDs []string
			byID := make(map[string]ingest.DiscoveredSession, len(sessions))
			for _, s := range sessions {
				gotIDs = append(gotIDs, s.SessionID.String())
				byID[s.SessionID.String()] = s
			}
			slices.Sort(gotIDs)
			wantIDs := slices.Clone(tc.WantSessionIDs)
			slices.Sort(wantIDs)
			if !slices.Equal(gotIDs, wantIDs) {
				t.Fatalf("discovered IDs = %v, want %v", gotIDs, wantIDs)
			}

			first := sessions[0]
			if tc.WantSourceSuffix != "" && !strings.HasSuffix(first.SourcePath.String(), tc.WantSourceSuffix) {
				t.Errorf("SourcePath = %q, want suffix %q", first.SourcePath, tc.WantSourceSuffix)
			}
			if tc.WantTitle != "" && first.Title != tc.WantTitle {
				t.Errorf("Title = %q, want %q", first.Title, tc.WantTitle)
			}
			if tc.WantTitlePrefix != "" && !strings.HasPrefix(first.Title, tc.WantTitlePrefix) {
				t.Errorf("Title = %q, want prefix %q", first.Title, tc.WantTitlePrefix)
			}
			if tc.WantTitleLenMax > 0 && utf8.RuneCountInString(first.Title) > tc.WantTitleLenMax {
				t.Errorf("Title rune len = %d, want <= %d (%q)", utf8.RuneCountInString(first.Title), tc.WantTitleLenMax, first.Title)
			}
			if tc.WantSessionCWD != nil && first.CWD != *tc.WantSessionCWD {
				t.Errorf("session.CWD = %q, want %q", first.CWD, *tc.WantSessionCWD)
			}
			if tc.WantProjectName != "" && first.ProjectName != tc.WantProjectName {
				t.Errorf("session.ProjectName = %q, want %q", first.ProjectName, tc.WantProjectName)
			}

			meta, err := adapter.ExtractMetadata(ctx, first)
			if err != nil {
				t.Fatalf("ExtractMetadata: %v", err)
			}
			if tc.WantMetaCWD != nil && meta.CWD != *tc.WantMetaCWD {
				t.Errorf("meta.CWD = %q, want %q", meta.CWD, *tc.WantMetaCWD)
			}
			if tc.WantZeroGitCalls && git.all != 0 {
				t.Errorf("expected zero git calls for absent workspace, got %d", git.all)
			}
			if tc.WantTokensIn != nil && meta.Stats.TokensIn != *tc.WantTokensIn {
				t.Errorf("meta.Stats.TokensIn = %d, want %d", meta.Stats.TokensIn, *tc.WantTokensIn)
			}
			if tc.WantTokensOut != nil && meta.Stats.TokensOut != *tc.WantTokensOut {
				t.Errorf("meta.Stats.TokensOut = %d, want %d", meta.Stats.TokensOut, *tc.WantTokensOut)
			}
			if tc.WantModel != "" && string(meta.Model) != tc.WantModel {
				t.Errorf("meta.Model = %q, want %q", meta.Model, tc.WantModel)
			}
			if tc.WantTimestampEndMs != nil && meta.Timestamp.End != *tc.WantTimestampEndMs {
				t.Errorf("meta.Timestamp.End = %d, want %d", meta.Timestamp.End, *tc.WantTimestampEndMs)
			}
			if tc.WantWarningLocation != "" {
				matched := false
				for _, w := range meta.Diagnostics.Warnings {
					if w.Location == tc.WantWarningLocation {
						matched = true
						break
					}
				}
				if !matched {
					t.Errorf("expected warning at %q, got warnings=%+v", tc.WantWarningLocation, meta.Diagnostics.Warnings)
				}
			}
			if tc.WantParentSubagentCount > 0 {
				if meta.Stats.SubagentCount != tc.WantParentSubagentCount {
					t.Errorf("meta.Stats.SubagentCount = %d, want %d", meta.Stats.SubagentCount, tc.WantParentSubagentCount)
				}
				if len(first.SubagentPaths) != tc.WantParentSubagentCount {
					t.Errorf("first.SubagentPaths = %v, want len %d", first.SubagentPaths, tc.WantParentSubagentCount)
				}
				if first.ParentUUID != nil {
					t.Errorf("root ParentUUID = %v, want nil (self-link must be ignored)", first.ParentUUID)
				}
			}
			if tc.WantChildID != "" {
				child := byID[tc.WantChildID]
				if child.ParentUUID == nil || child.ParentUUID.String() != tc.WantChildParent {
					t.Errorf("child ParentUUID = %v, want %q", child.ParentUUID, tc.WantChildParent)
				}
				if child.Agent != tc.WantChildAgent {
					t.Errorf("child Agent = %q, want %q", child.Agent, tc.WantChildAgent)
				}
				if child.CWD != tc.WantChildCWD {
					t.Errorf("child CWD = %q, want %q", child.CWD, tc.WantChildCWD)
				}
			}
		})
	}
}

type fileSnapshotEntry struct {
	size    int64
	modTime time.Time
	sha256  string
}

func snapshotDirTree(t *testing.T, root string) map[string]fileSnapshotEntry {
	t.Helper()
	out := make(map[string]fileSnapshotEntry)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out[rel] = fileSnapshotEntry{
			size:    info.Size(),
			modTime: info.ModTime(),
			sha256:  hex.EncodeToString(sum[:]),
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func TestAntigravityCLIReadOnlyWALStoreAndPipeline(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		childID  = "22222222-2222-4222-8222-222222222222"
	)

	var allDirs []string
	var allFiles []string
	t.Cleanup(func() {
		for _, d := range allDirs {
			_ = os.Chmod(d, 0o755)
		}
		for _, f := range allFiles {
			_ = os.Chmod(f, 0o600)
		}
	})

	mkdirTracked := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		// Walk parents inside root so bottom-up chmod restoration covers everything.
		for cur := p; strings.HasPrefix(cur, root); cur = filepath.Dir(cur) {
			if !slices.Contains(allDirs, cur) {
				allDirs = append(allDirs, cur)
			}
			if cur == root {
				break
			}
		}
	}
	writeTracked := func(p string, body []byte) {
		t.Helper()
		mkdirTracked(filepath.Dir(p))
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		allFiles = append(allFiles, p)
	}

	writeTracked(filepath.Join(root, "brain", parentID, ".system_generated", "logs", "transcript_full.jsonl"), []byte(
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","step_index":0,"created_at":"2026-01-02T03:04:00Z","content":"Inspect WAL store"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","step_index":1,"created_at":"2026-01-02T03:04:01Z","model":"gemini-2.5-pro","content":"Ready.","input_tokens":100,"output_tokens":20}`+"\n",
	))
	writeTracked(filepath.Join(root, "brain", childID, ".system_generated", "logs", "transcript.jsonl"), []byte(
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","step_index":0,"created_at":"2026-01-02T03:04:02Z","content":"Subagent probe"}`+"\n",
	))
	writeTracked(filepath.Join(root, "brain", parentID, ".system_generated", "subagents", childID+".json"), []byte(
		fmt.Sprintf(`{"conversationId":%q,"spawnStepIndex":1,"workspaceUris":["file:///synthetic/wal-workspace"],"subagentDescriptor":{"role":"explorer"}}`, childID),
	))

	// Create WAL-mode conversation_summaries.db without leaving -shm.
	dbPath := filepath.Join(root, "conversation_summaries.db")
	rwConn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatal(err)
	}
	var walMode string
	if err := sqlitex.ExecuteTransient(rwConn, `PRAGMA journal_mode = WAL`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			walMode = stmt.ColumnText(0)
			return nil
		},
	}); err != nil {
		_ = rwConn.Close()
		t.Fatal(err)
	}
	if !strings.EqualFold(walMode, "wal") {
		_ = rwConn.Close()
		t.Fatalf("journal_mode = %q, want wal", walMode)
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{
			sql: `CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, title text NOT NULL DEFAULT '', preview text NOT NULL DEFAULT '', workspace_uris text NOT NULL DEFAULT '[]', parent_conversation_id text NOT NULL DEFAULT '', agent_name text NOT NULL DEFAULT '', last_modified_time text NOT NULL DEFAULT '', raw_summary blob)`,
		},
		{
			sql: `CREATE VIRTUAL TABLE conversations_fts USING fts5(conversation_id UNINDEXED, title, user_body)`,
		},
		{
			sql:  `INSERT INTO conversation_summaries VALUES (?, 'SENTINEL-TITLE', 'SENTINEL-PREVIEW', '["file:///synthetic/wal-workspace"]', '', 'lead', '2026-01-02 03:04:05.000000000+00:00', X'BEEF')`,
			args: []any{parentID},
		},
		{
			sql:  `INSERT INTO conversation_summaries VALUES (?, 'SENTINEL-CHILD', 'SENTINEL-CHILD', '["file:///synthetic/wal-workspace"]', ?, 'explorer', '2026-01-02 03:04:06.000000000+00:00', X'CAFE')`,
			args: []any{childID, parentID},
		},
		{
			sql:  `INSERT INTO conversations_fts VALUES (?, 'SENTINEL-FTS', 'SENTINEL-BODY')`,
			args: []any{parentID},
		},
	} {
		if err := sqlitex.ExecuteTransient(rwConn, stmt.sql, &sqlitex.ExecOptions{Args: stmt.args}); err != nil {
			_ = rwConn.Close()
			t.Fatal(err)
		}
	}
	if err := rwConn.Close(); err != nil {
		t.Fatal(err)
	}
	allFiles = append(allFiles, dbPath)

	// Remove any -wal/-shm sidecars cleanly; DB header retains WAL format bytes (0x02, 0x02).
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	headerBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(headerBytes) < 20 || headerBytes[18] != 2 || headerBytes[19] != 2 {
		t.Fatalf("expected WAL header format bytes [2,2], got %v", headerBytes[:min(20, len(headerBytes))])
	}

	// Lock store strictly read-only at kernel permissions (0444 files, 0555 dirs).
	for _, f := range allFiles {
		if err := os.Chmod(f, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	// Sort dirs deepest-first so chmod 0555 locks children before parents.
	slices.SortFunc(allDirs, func(a, b string) int {
		return len(b) - len(a)
	})
	for _, d := range allDirs {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}

	// Mandatory fail-closed TESTING.md:65-73 DAC verification (never t.Skip).
	probeFile, probeErr := os.OpenFile(filepath.Join(root, "dac-write-probe"), os.O_RDWR|os.O_CREATE, 0o600)
	if probeErr == nil {
		_ = probeFile.Close()
		_ = os.Remove(filepath.Join(root, "dac-write-probe"))
		t.Fatalf("kernel DAC check failed: OpenFile succeeded in chmod 0555 directory (UID 0 / CAP_DAC_OVERRIDE bypass); see TESTING.md:65-73")
	}
	if !errors.Is(probeErr, os.ErrPermission) {
		t.Fatalf("unexpected DAC probe error: %v", probeErr)
	}

	// Confirm that opening the locked WAL database WITHOUT immutable=1 fails.
	plainURI := url.URL{Scheme: "file", Path: dbPath}
	plainQ := plainURI.Query()
	plainQ.Set("mode", "ro")
	plainURI.RawQuery = plainQ.Encode()
	if plainConn, plainOpenErr := sqlite.OpenConn(plainURI.String(), sqlite.OpenReadOnly|sqlite.OpenURI|sqlite.OpenPrivateCache); plainOpenErr == nil {
		var tmpCount int
		queryErr := sqlitex.ExecuteTransient(plainConn, `SELECT count(*) FROM conversation_summaries`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				tmpCount = stmt.ColumnInt(0)
				return nil
			},
		})
		_ = plainConn.Close()
		if queryErr == nil {
			t.Fatalf("WAL database query without immutable=1 unexpectedly succeeded in 0555 dir (count=%d)", tmpCount)
		}
	}

	before := snapshotDirTree(t, root)

	ctx := context.Background()
	fsys := &ingest.OSFileSystem{}
	git := testutil.DefaultGitResolver()
	adapter := ingest.NewAntigravityCLIAdapter(fsys, git, salt.Salt{})
	cfg := ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(root)}}

	sessions, err := adapter.Discover(ctx, cfg)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("Discover = %d sessions, err=%v", len(sessions), err)
	}
	for _, ses := range sessions {
		if ses.CWD != "/synthetic/wal-workspace" {
			t.Errorf("session %s CWD = %q, want /synthetic/wal-workspace", ses.SessionID, ses.CWD)
		}
		meta, metaErr := adapter.ExtractMetadata(ctx, ses)
		if metaErr != nil {
			t.Fatalf("ExtractMetadata(%s): %v", ses.SessionID, metaErr)
		}
		if meta.Timestamp.End == 0 {
			t.Errorf("session %s Timestamp.End = 0", ses.SessionID)
		}
		capRes, capErr := ingest.NewAntigravityCLIIndexer(fsys).IndexTranscriptForCapture(ctx, ses)
		if capErr != nil || len(capRes.Entries) == 0 {
			t.Fatalf("IndexTranscriptForCapture(%s): entries=%d err=%v", ses.SessionID, len(capRes.Entries), capErr)
		}
	}

	outDir := t.TempDir()
	dbFile := storetest.CopyGoldenDB(t)
	st, err := store.Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	pipeline, err := newTestPipeline(
		fsys,
		git,
		ingest.DefaultAdapterRegistry,
		ingest.PipelineConfig{
			Sources:     map[ingest.Harness]ingest.SourceConfig{ingest.HarnessAntigravityCLI: cfg},
			OutputDir:   ingest.ResolvedPath(outDir),
			Parallelism: 1,
		},
		ingest.WithSalt(st.InstallationSalt()),
		ingest.WithStore(st),
		ingest.WithMetricsStore(st),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fsys, ingest.IndexerRegistryOptions{})),
	)
	if err != nil {
		t.Fatal(err)
	}
	res, err := pipeline.Run(ctx)
	if err != nil || res.Summary.Errors != 0 || res.Summary.Indexed != 2 {
		t.Fatalf("Pipeline.Run: summary=%+v err=%v", res.Summary, err)
	}

	after := snapshotDirTree(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("read-only source store mutated or gained sidecars:\nbefore=%+v\nafter=%+v", before, after)
	}
}
