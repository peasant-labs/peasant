package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

//go:embed testdata/unchanged_session_upload.yaml
var unchangedSessionUploadYAML []byte

type unchangedSessionUploadFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name    string   `yaml:"name"`
		Force   bool     `yaml:"force"`
		Behind  bool     `yaml:"behind"`
		NoEmail bool     `yaml:"noEmail"`
		Touched bool     `yaml:"touched"`
		Grows   bool     `yaml:"grows"`
		Hook    bool     `yaml:"hook"`
		Uploads []string `yaml:"uploads"`
	} `yaml:"cases"`
	Sessions []struct {
		ID     string `yaml:"id"`
		File   string `yaml:"file"`
		Fields string `yaml:"fields"`
	} `yaml:"sessions"`
	Lines   []string `yaml:"lines"`
	NewTurn string   `yaml:"newTurn"`
}

// TestUnchangedSessionsAreNotUploadedAgain runs the real harvest and push
// commands. A session that is read again without a change must stay published
// as it is, and must stay publishable.
func TestUnchangedSessionsAreNotUploadedAgain(t *testing.T) {
	var fixture unchangedSessionUploadFixture
	if err := testutil.DecodeNamedFixtureYAML(unchangedSessionUploadYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv(defaults.EnvXDGConfigHome.String(), filepath.Join(root, "config"))
			t.Setenv(defaults.EnvXDGDataHome.String(), filepath.Join(root, "data"))
			t.Setenv(defaults.EnvXDGStateHome.String(), filepath.Join(root, "state"))
			dir, source, repo := filepath.Join(root, "config"), filepath.Join(root, "source"), filepath.Join(root, "repo")
			for _, folder := range []string{dir, source, repo} {
				if err := os.MkdirAll(folder, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/example/app.git"}} {
				if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			if !c.NoEmail {
				gitConfig := filepath.Join(root, "gitconfig")
				if err := os.WriteFile(gitConfig, []byte("[user]\n\temail = dev@example.com\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
			}
			fixture.write(t, source, repo, "", time.Now().Add(-2*time.Hour))
			village := newPublishingStandIn(t)
			writeTestCredentialsFor(t, dir, village.url)
			cfg := writeCfg(t, dir, "upload.yaml", "version: 1\nsources:\n  claude-code:\n    enabled: true\n    paths: ["+source+"]\n  opencode: {enabled: false}\n  cursor: {enabled: false}\n  codex: {enabled: false}\n  strike: {enabled: false}\n  antigravity-cli: {enabled: false}\n  pi: {enabled: false}\noutput:\n  basePath: "+filepath.Join(root, "output")+"\npush:\n  method: all\n  visibility: private\n")
			harvest := func(args ...string) {
				t.Helper()
				if out, err := executeHarvestCmd(t, dir, append([]string{"--config", cfg}, args...)); err != nil {
					t.Fatalf("harvest %v: %v\n%s", args, err, out)
				}
			}
			push := func(when string, want []string, args ...string) {
				t.Helper()
				out, stderr, err := executePushCmdSeparate(t, dir, append([]string{"--non-interactive", "--quiet", "--config=" + cfg}, args...))
				if err != nil {
					t.Fatalf("push %s: %v\n%s%s", when, err, out, stderr)
				}
				if sent := village.take(); !slices.Equal(sent, want) {
					t.Errorf("the push %s uploaded %q, want %q", when, sent, want)
				}
			}

			all := make([]string, len(fixture.Sessions))
			for i, session := range fixture.Sessions {
				all[i] = session.ID
			}
			slices.Sort(all)
			harvest()
			push("after the first harvest", all)

			if c.Behind {
				conn, err := sqlite.OpenConn(string(defaults.ResolveDBFilePathWith(dir)))
				if err != nil {
					t.Fatal(err)
				}
				if err := sqlitex.ExecuteTransient(conn, "UPDATE sessions SET adapter_version = adapter_version - 1, index_version = index_version - 1", nil); err != nil {
					t.Fatal(err)
				}
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			}
			switch {
			case c.Grows:
				fixture.write(t, source, repo, all[1], time.Now().Add(time.Minute))
			case c.Touched:
				fixture.write(t, source, repo, "", time.Now().Add(time.Minute))
			}
			second := []string{"--include-active"}
			if c.Force {
				second = append(second, "--force")
			}
			harvest(second...)
			var flags []string
			if c.Hook {
				flags = []string{"--timeout=1m", "--repository=" + repo, "--started-since=" + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
			}
			push("after reading them again", c.Uploads, flags...)
			push("after that one", nil, flags...)
		})
	}
}

// write writes the session files with a time. With grown it writes only that
// session, with one more turn.
func (f unchangedSessionUploadFixture) write(t *testing.T, source, repo, grown string, at time.Time) {
	t.Helper()
	cwd, err := json.Marshal(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range f.Sessions {
		lines := f.Lines
		if grown != "" {
			if session.ID != grown {
				continue
			}
			lines = append(slices.Clone(lines), f.NewTurn)
		}
		text := strings.NewReplacer("@fields@", session.Fields, "@cwd@", string(cwd)).Replace(strings.Join(lines, "\n") + "\n")
		path := filepath.Join(source, filepath.FromSlash(session.File))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// publishingStandIn is a server that accepts every transcript and remembers
// which sessions it got.
type publishingStandIn struct {
	url  string
	mu   sync.Mutex
	sent []string
	ids  map[string]schema.TranscriptID
}

func newPublishingStandIn(t *testing.T) *publishingStandIn {
	t.Helper()
	standIn := &publishingStandIn{ids: map[string]schema.TranscriptID{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if testutil.AnswerHeldTranscripts(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == schemaroute.VillageGetAuthenticatedVillageUser.Pattern() {
			_ = json.NewEncoder(w).Encode(schema.VillageUser{ID: testutil.VillageFixtureAccountID})
			return
		}
		if !strings.Contains(r.URL.Path, "/transcripts/publish") {
			_ = json.NewEncoder(w).Encode(schema.SchemaVersionResponse{MinPushContractVersion: "0.1.0", PushContractVersion: defaults.PublishSchemaVersion, ContentCapabilities: []schema.ContentCapability{schema.ContentCapabilityObservedModelV1, schema.ContentCapabilitySessionGraphProvenanceV1}})
			return
		}
		captured := &capturedPublish{parts: map[string]string{}}
		captured.record(t, r)
		receipt, created, err := standIn.accept([]byte(captured.snapshot()["metadata"]))
		if err != nil {
			t.Error(err)
			http.Error(w, "invalid publish", http.StatusInternalServerError)
			return
		}
		if created {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(receipt)
	}))
	t.Cleanup(server.Close)
	standIn.url = server.URL
	return standIn
}

// accept returns the receipt of an upload. Every session has a transcript of its
// own.
func (s *publishingStandIn) accept(metadata []byte) (receipt schema.AuthoritativePublishResponse, created bool, err error) {
	request, err := schema.DecodeAuthoritativePublishRequest(metadata)
	if err != nil {
		return receipt, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := string(request.Identity.SessionID)
	id, known := s.ids[session]
	if !known {
		if id, err = schema.NewTranscriptID("33333333-3333-4333-8333-33333333333" + string(rune('0'+len(s.ids)))); err != nil {
			return receipt, false, err
		}
		s.ids[session] = id
	}
	raw, err := testutil.AuthoritativePublishReceiptFromRequest(request, !known)
	if err != nil {
		return receipt, false, err
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return receipt, false, err
	}
	receipt.TranscriptID, receipt.TranscriptURL = id, "https://village.example/transcripts/"+id.String()
	receipt.PublishedAt = time.Now().UnixMilli()
	receipt.UpdatedAt = receipt.PublishedAt
	s.sent = append(s.sent, session)
	return receipt, !known, nil
}

// take returns the sessions that were uploaded since the last call, in order.
func (s *publishingStandIn) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	slices.Sort(sent)
	return sent
}
