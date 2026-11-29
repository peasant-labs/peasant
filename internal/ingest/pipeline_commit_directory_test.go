package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/commit_directory_attribution.yaml
var commitDirectoryAttributionYAML []byte

// commitDirectoryRoot is the Claude source path every fixture tree is written
// under.
const commitDirectoryRoot = "/claude"

// commitDirectoryFixtures is the per-directory commit attribution family. See
// the YAML header for the shape.
type commitDirectoryFixtures struct {
	RequiredNames []string              `yaml:"required_names"`
	Cases         []commitDirectoryCase `yaml:"cases"`
}

type commitDirectoryCase struct {
	Name                          string                       `yaml:"name"`
	Repositories                  []commitDirectoryRepository  `yaml:"repositories"`
	Files                         []commitDirectoryFile        `yaml:"files"`
	ClearStoredRemote             bool                         `yaml:"clear_stored_remote"`
	RefreshSession                string                       `yaml:"refresh_session"`
	DowngradeAdapterVersion       bool                         `yaml:"downgrade_adapter_version"`
	RoutineHarvest                bool                         `yaml:"routine_harvest"`
	ExpectRefreshProjectionWrites *int                         `yaml:"expect_refresh_projection_writes"`
	Expect                        []commitDirectoryExpectation `yaml:"expect"`
}

type commitDirectoryRepository struct {
	Name          string `yaml:"name"`
	Remote        string `yaml:"remote"`
	CommitMessage string `yaml:"commit_message"`
}

type commitDirectoryFile struct {
	Path  string   `yaml:"path"`
	Lines []string `yaml:"lines"`
}

type commitDirectoryCommitExpectation struct {
	Message    string `yaml:"message"`
	Repository string `yaml:"repository"`
}

type commitDirectoryExpectation struct {
	ID                    string                             `yaml:"id"`
	Remote                string                             `yaml:"remote"`
	Commits               []commitDirectoryCommitExpectation `yaml:"commits"`
	Associations          []string                           `yaml:"associations"`
	CheckArtifactIdentity bool                               `yaml:"check_artifact_identity"`
}

func loadCommitDirectoryFixtures(t *testing.T) []commitDirectoryCase {
	t.Helper()
	var fixtures commitDirectoryFixtures
	if err := testutil.DecodeFixtureYAML(commitDirectoryAttributionYAML, &fixtures); err != nil {
		t.Fatalf("decode commit directory attribution fixtures: %v", err)
	}
	present := make(map[string]bool, len(fixtures.Cases))
	for _, fixture := range fixtures.Cases {
		if present[fixture.Name] {
			t.Fatalf("duplicate commit directory attribution case %q", fixture.Name)
		}
		present[fixture.Name] = true
		if len(fixture.Expect) == 0 {
			t.Fatalf("commit directory attribution case %q has no expectations", fixture.Name)
		}
	}
	if err := testutil.RequireFixtureNames("commit directory attribution", "case", fixtures.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
	return fixtures.Cases
}

// buildCommitDirectoryWorkspace creates the case's workspace directory and one
// real git repository per fixture repository, each with its origin remote and
// one commit, and returns the commit hash of each repository by message.
func buildCommitDirectoryWorkspace(t *testing.T, fixture commitDirectoryCase) (string, map[string]string, map[string]string) {
	t.Helper()
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := make(map[string]string, len(fixture.Repositories))
	hashes := make(map[string]string, len(fixture.Repositories))
	for _, repository := range fixture.Repositories {
		repoPath := filepath.Join(base, repository.Name)
		if err := os.MkdirAll(repoPath, 0o755); err != nil {
			t.Fatal(err)
		}
		mustGitCmd(t, repoPath, "git", "init", "-q", "-b", "main")
		mustGitCmd(t, repoPath, "git", "config", "user.email", testutil.TestEmail)
		mustGitCmd(t, repoPath, "git", "config", "user.name", "Test User")
		mustGitCmd(t, repoPath, "git", "config", "commit.gpgsign", "false")
		mustGitCmd(t, repoPath, "git", "remote", "add", "origin", repository.Remote)
		work := filepath.Join(repoPath, "work.txt")
		if err := os.WriteFile(work, []byte("initial\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustGitCmd(t, repoPath, "git", "add", "work.txt")
		mustGitCmd(t, repoPath, "git", "commit", "-q", "-m", "initial")
		// Commit detection reads modified files (--diff-filter=M), so the
		// fixture commit modifies a tracked file instead of adding one.
		if err := os.WriteFile(work, []byte(repository.CommitMessage+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustGitCmd(t, repoPath, "git", "add", "work.txt")
		mustGitCmd(t, repoPath, "git", "commit", "-q", "-m", repository.CommitMessage)
		out, err := exec.Command("git", "-C", repoPath, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		paths[repository.Name] = repoPath
		hashes[repository.CommitMessage] = strings.TrimSpace(string(out))
	}
	return workspace, paths, hashes
}

// expandCommitDirectoryLines substitutes the workspace directory, the named
// repositories, and the session timestamp into the fixture's transcript lines.
func expandCommitDirectoryLines(t *testing.T, lines []string, workspace string, repos map[string]string, timestamp string) []string {
	t.Helper()
	expanded := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.ReplaceAll(line, "@workspace@", workspace)
		line = strings.ReplaceAll(line, "@ts@", timestamp)
		for name, path := range repos {
			line = strings.ReplaceAll(line, "@"+name+"@", path)
		}
		if strings.Contains(line, "@") {
			t.Fatalf("transcript line still holds an unsubstituted placeholder: %s", line)
		}
		expanded = append(expanded, line)
	}
	return expanded
}

// TestPipeline_CommitDirectoryAttribution runs the production Claude adapter
// memFSTranscriptReader serves the fixture transcripts the pipeline discovers
// in the MemFS, standing in for the bounded reader production points at real
// transcript files. Without it the commit detector cannot read a MemFS path
// and falls back to timestamp-only detection, never reaching the per-directory
// evidence this test exercises.
type memFSTranscriptReader struct {
	fs *testutil.MemFS
}

func (r memFSTranscriptReader) ReadTranscript(_ context.Context, path string) ([]byte, error) {
	return r.fs.ReadFile(path)
}

type commitDirectoryGitResolver struct {
	ingest.ExecGitResolver
}

func (commitDirectoryGitResolver) UserEmail(context.Context) (string, error) {
	return testutil.TestEmail, nil
}

type countingCommitProjectionStore struct {
	*store.Store
	writes int
}

func (s *countingCommitProjectionStore) WriteSessionCommitProjection(ctx context.Context, id ingest.SessionID, commits []ingest.CommitInfo, preserveExisting bool) error {
	s.writes++
	return s.Store.WriteSessionCommitProjection(ctx, id, commits, preserveExisting)
}

// through the pipeline into a real store for each fixture case: a session run
// from a workspace root whose git-commit evidence lives in another directory,
// a subagent session whose commit must roll up to its parent, and a workspace
// session with no commit evidence at all. After the harvest every expected
// session holds exactly the expected remote, commit projection, and durable
// associations.
func TestPipeline_CommitDirectoryAttribution(t *testing.T) {
	t.Parallel()
	for _, fixture := range loadCommitDirectoryFixtures(t) {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			workspace, repos, hashes := buildCommitDirectoryWorkspace(t, fixture)
			timestamp := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)

			fs := testutil.NewMemFS()
			for _, file := range fixture.Files {
				path := commitDirectoryRoot + "/" + file.Path
				lines := expandCommitDirectoryLines(t, file.Lines, workspace, repos, timestamp)
				if err := fs.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
					t.Fatalf("write fixture transcript %q: %v", file.Path, err)
				}
				fs.ModTimes[path] = time.Now().Add(-2 * time.Hour)
			}

			dir := t.TempDir()
			dbPath := filepath.Join(dir, "peasant.db")
			database := openEvidenceStore(t, dbPath)
			outputDir := filepath.Join(dir, "peasant-sync")
			cfg := ingest.PipelineConfig{
				Sources: map[ingest.Harness]ingest.SourceConfig{
					ingest.HarnessClaudeCode: {Paths: []ingest.ResolvedPath{commitDirectoryRoot}, Enabled: true},
				},
				OutputDir:          ingest.ResolvedPath(outputDir),
				StalenessThreshold: time.Minute,
				Force:              true,
			}
			adapters := map[ingest.Harness]ingest.AdapterFactory{
				ingest.HarnessClaudeCode: ingest.DefaultAdapterRegistry[ingest.HarnessClaudeCode],
			}
			// The resolver and the diff analyzer are the real ones, so every
			// git answer (the session remote, the working directory of a
			// git-commit command, the commit log) is read from the real
			// repositories this test built.
			pipeline, err := newTestPipeline(fs, &commitDirectoryGitResolver{}, adapters, cfg,
				ingest.WithStore(database), ingest.WithMetricsStore(database),
				ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()),
				ingest.WithCommitTranscriptReader(memFSTranscriptReader{fs: fs}),
				ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})))
			if err != nil {
				t.Fatalf("NewPipeline: %v", err)
			}
			result, err := pipeline.Run(ctx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if result.Summary.StoreError != nil {
				t.Fatalf("store error: %v", result.Summary.StoreError)
			}
			for _, session := range result.Sessions {
				if session.Error != nil {
					t.Errorf("session %s failed: %v", session.SessionID, session.Error)
				}
			}
			for _, diag := range result.Diagnostics {
				t.Errorf("unexpected diagnostic %s (%s): %s", diag.ErrorType, diag.Location, diag.Message)
			}

			if fixture.ClearStoredRemote {
				if err := database.Close(); err != nil {
					t.Fatalf("close store before clearing remote: %v", err)
				}
				conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
				if err != nil {
					t.Fatalf("open sqlite conn: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `UPDATE host_slugs SET git_remote = NULL`, nil); err != nil {
					_ = conn.Close()
					t.Fatalf("clear stored remote: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `DELETE FROM session_commits`, nil); err != nil {
					_ = conn.Close()
					t.Fatalf("clear stored commits: %v", err)
				}
				if err := conn.Close(); err != nil {
					t.Fatalf("close sqlite conn: %v", err)
				}
				database = openEvidenceStore(t, dbPath)
			}

			if fixture.DowngradeAdapterVersion {
				prevAdapter := ingest.HarvesterVersionRegistry[ingest.HarnessClaudeCode].AdapterVersion - 1
				if err := database.Close(); err != nil {
					t.Fatalf("close store before downgrading adapter version: %v", err)
				}
				conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
				if err != nil {
					t.Fatalf("open sqlite conn: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET adapter_version = ?`, &sqlitex.ExecOptions{Args: []any{prevAdapter}}); err != nil {
					_ = conn.Close()
					t.Fatalf("downgrade sessions.adapter_version: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `INSERT OR IGNORE INTO host_slugs(opaque_id, host_slug, git_remote) VALUES ('pre-pr-host', 'pre-pr-host', NULL)`, nil); err != nil {
					_ = conn.Close()
					t.Fatalf("insert pre-pr host slug: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET opaque_host_id = 'pre-pr-host'`, nil); err != nil {
					_ = conn.Close()
					t.Fatalf("point sessions at pre-pr host slug: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `DELETE FROM session_commits`, nil); err != nil {
					_ = conn.Close()
					t.Fatalf("clear stored commits: %v", err)
				}
				if err := sqlitex.ExecuteTransient(conn, `DELETE FROM session_commit_associations`, nil); err != nil {
					_ = conn.Close()
					t.Fatalf("clear stored associations: %v", err)
				}
				if err := conn.Close(); err != nil {
					t.Fatalf("close sqlite conn: %v", err)
				}
				for path, raw := range fs.Files {
					if !strings.HasPrefix(path, outputDir) || !strings.HasSuffix(path, "--metadata.json") {
						continue
					}
					var meta ingest.UnifiedMetadata
					if unmarshalErr := json.Unmarshal(raw, &meta); unmarshalErr != nil {
						t.Fatalf("unmarshal stored metadata %s: %v", path, unmarshalErr)
					}
					meta.AdapterVersion = &prevAdapter
					meta.Git.Remote = nil
					meta.Git.Commits = nil
					meta.MetadataHash = schema.ComputeMetadataHash(&meta)
					updated, marshalErr := json.Marshal(&meta)
					if marshalErr != nil {
						t.Fatalf("marshal stored metadata %s: %v", path, marshalErr)
					}
					if err := fs.WriteFile(path, updated, 0o600); err != nil {
						t.Fatalf("write downgraded metadata %s: %v", path, err)
					}
				}
				database = openEvidenceStore(t, dbPath)
			}

			if fixture.RoutineHarvest {
				routineCfg := cfg
				routineCfg.Force = false
				routinePipeline, err := newTestPipeline(fs, &commitDirectoryGitResolver{}, adapters, routineCfg,
					ingest.WithStore(database), ingest.WithMetricsStore(database),
					ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()),
					ingest.WithCommitTranscriptReader(memFSTranscriptReader{fs: fs}),
					ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})))
				if err != nil {
					t.Fatalf("NewPipeline (routine): %v", err)
				}
				routineResult, err := routinePipeline.Run(ctx)
				if err != nil {
					t.Fatalf("Run (routine): %v", err)
				}
				if routineResult.Summary.StoreError != nil {
					t.Fatalf("routine store error: %v", routineResult.Summary.StoreError)
				}
				for _, session := range routineResult.Sessions {
					if session.Error != nil {
						t.Errorf("routine session %s failed: %v", session.SessionID, session.Error)
					}
				}
			}

			if fixture.RefreshSession != "" {
				scope, err := ingest.NewSessionScope([]ingest.SessionID{ingest.SessionID(fixture.RefreshSession)}, ingest.RelatedInclude)
				if err != nil {
					t.Fatalf("NewSessionScope(%q): %v", fixture.RefreshSession, err)
				}
				refreshCfg := cfg
				refreshCfg.Force = false
				refreshCfg.Scope = &scope
				refreshCfg.RefreshCommits = true
				refreshStore := &countingCommitProjectionStore{Store: database}
				refreshPipeline, err := newTestPipeline(fs, &commitDirectoryGitResolver{}, adapters, refreshCfg,
					ingest.WithStore(refreshStore), ingest.WithMetricsStore(database),
					ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()),
					ingest.WithCommitTranscriptReader(memFSTranscriptReader{fs: fs}),
					ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})))
				if err != nil {
					t.Fatalf("NewPipeline (refresh): %v", err)
				}
				refreshResult, err := refreshPipeline.Run(ctx)
				if err != nil {
					t.Fatalf("Run (refresh): %v", err)
				}
				if refreshResult.Summary.StoreError != nil {
					t.Fatalf("refresh store error: %v", refreshResult.Summary.StoreError)
				}
				for _, session := range refreshResult.Sessions {
					if session.Error != nil {
						t.Errorf("refresh session %s failed: %v", session.SessionID, session.Error)
					}
				}
				if fixture.ExpectRefreshProjectionWrites != nil && refreshStore.writes != *fixture.ExpectRefreshProjectionWrites {
					t.Errorf("refresh WriteSessionCommitProjection calls = %d, want %d", refreshStore.writes, *fixture.ExpectRefreshProjectionWrites)
				}
			}

			for _, want := range fixture.Expect {
				t.Run(want.ID, func(t *testing.T) {
					sessionID := ingest.SessionID(want.ID)

					// The stored metadata's remote: the session's own git
					// remote, including the single-repository adoption.
					var meta ingest.UnifiedMetadata
					data, err := database.ReadStoredMetadata(ctx, sessionID)
					if err != nil || len(data) == 0 {
						t.Fatalf("read stored metadata for session %s: %v", want.ID, err)
					}
					if err := json.Unmarshal(data, &meta); err != nil {
						t.Fatal(err)
					}
					gotRemote := ""
					if meta.Git.Remote != nil {
						gotRemote = *meta.Git.Remote
					}
					if gotRemote != want.Remote {
						t.Errorf("stored git remote = %q, want %q", gotRemote, want.Remote)
					}
					if want.CheckArtifactIdentity {
						conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadOnly)
						if err != nil {
							t.Fatalf("open sqlite conn for artifact_hash check: %v", err)
						}
						var artifactHash string
						err = sqlitex.ExecuteTransient(conn, `SELECT COALESCE(artifact_hash, '') FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
							Args: []any{want.ID},
							ResultFunc: func(stmt *sqlite.Stmt) error {
								artifactHash = stmt.ColumnText(0)
								return nil
							},
						})
						_ = conn.Close()
						if err != nil {
							t.Fatalf("read artifact_hash for %s: %v", want.ID, err)
						}
						if artifactHash == "" {
							t.Errorf("session %s artifact_hash was cleared, want non-empty", want.ID)
						}
					}

					// The stored commit projection, per commit: subject and
					// the repository it was recorded against.
					commits, err := database.ListSessionCommits(ctx, sessionID)
					if err != nil {
						t.Fatalf("list stored commits for session %s: %v", want.ID, err)
					}
					gotCommits := make([]commitDirectoryCommitExpectation, 0, len(commits))
					for _, commit := range commits {
						gotCommits = append(gotCommits, commitDirectoryCommitExpectation{
							Message:    commit.Message,
							Repository: commit.Repository,
						})
					}
					cmpCommit := func(a, b commitDirectoryCommitExpectation) int {
						if a.Message != b.Message {
							return strings.Compare(a.Message, b.Message)
						}
						return strings.Compare(a.Repository, b.Repository)
					}
					slices.SortFunc(gotCommits, cmpCommit)
					wantCommits := slices.Clone(want.Commits)
					slices.SortFunc(wantCommits, cmpCommit)
					if !slices.Equal(gotCommits, wantCommits) {
						t.Errorf("stored commits = %+v, want %+v", gotCommits, wantCommits)
					}

					// The durable associations, named by commit message.
					associations, err := database.ListCurrentSessionCommitAssociations(ctx, sessionID)
					if err != nil {
						t.Fatalf("list associations for session %s: %v", want.ID, err)
					}
					gotAssociations := make([]string, 0, len(associations))
					for _, association := range associations {
						if err := association.ID.Validate(); err != nil {
							t.Fatal(err)
						}
						message := ""
						for subject, hash := range hashes {
							if hash == association.ObservedCommitHash {
								message = subject
							}
						}
						gotAssociations = append(gotAssociations, message)
					}
					slices.Sort(gotAssociations)
					wantAssociations := slices.Clone(want.Associations)
					slices.Sort(wantAssociations)
					if !slices.Equal(gotAssociations, wantAssociations) {
						t.Errorf("stored associations = %v, want %v", gotAssociations, wantAssociations)
					}

					// The hashes the projection holds are the ones the
					// fixture's repositories produced.
					for _, commit := range commits {
						wantHash, ok := hashes[commit.Message]
						if !ok {
							t.Errorf("stored commit %q is not one the fixture committed", commit.Message)
							continue
						}
						if commit.Hash != wantHash {
							t.Errorf("commit %q hash = %s, want %s", commit.Message, commit.Hash, wantHash)
						}
					}
				})
			}
		})
	}
}
