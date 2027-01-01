package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/added_messages.yaml
var addedMessagesYAML []byte

// lostEvidence is what a case takes away of what the count is made from.
type lostEvidence string

const (
	loseLastLog          lostEvidence = "log-of-the-last-harvest"
	loseSavedCopy        lostEvidence = "saved-copy"
	loseHarvestLog       lostEvidence = "harvest-log"
	losePublishedEntries lostEvidence = "entries-of-the-published-reading"
	gainPublishedEntries lostEvidence = "none-but-more-entries-of-the-published-reading"
)

// deletedWhere is how a case deletes the published transcript.
type deletedWhere string

const (
	deletedHere   deletedWhere = "with-peasant"
	deletedOnline deletedWhere = "on-the-site"
)

type addedMessagesFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name      string       `yaml:"name"`
		Published []string     `yaml:"published"`
		Now       []string     `yaml:"now"`
		Messages  int          `yaml:"messages"`
		Uploads   bool         `yaml:"uploads"`
		Lose      lostEvidence `yaml:"lose"`
		Subagent  bool         `yaml:"subagent"`
		Deleted   deletedWhere `yaml:"deleted"`
		Confirms  bool         `yaml:"confirms"`
	} `yaml:"cases"`
	Wording struct {
		Ask  map[int][]string `yaml:"ask"`
		Done map[int][]string `yaml:"done"`
	} `yaml:"wording"`
	Questions [][]string        `yaml:"questions"`
	Session   string            `yaml:"session"`
	Subagent  string            `yaml:"subagent"`
	Unread    string            `yaml:"unread"`
	Read      string            `yaml:"read"`
	Lines     map[string]string `yaml:"lines"`
	Envelope  string            `yaml:"envelope"`
}

// TestAnUpdateSaysWhichMessagesWereMissing runs the real harvest and push
// commands and asks the local server for the session's status.
func TestAnUpdateSaysWhichMessagesWereMissing(t *testing.T) {
	t.Parallel()
	var fixture addedMessagesFixture
	if err := testutil.DecodeNamedFixtureYAML(addedMessagesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			run := newAddedMessagesRun(t, fixture)
			first := "pushed 1 session(s)"
			if c.Subagent {
				run.write([]string{"question", "reply"}, "", time.Now().Add(-2*time.Hour))
				run.session, first = fixture.Subagent, "pushed 2 session(s)"
			}
			run.write(c.Published, fixture.Unread, time.Now().Add(-2*time.Hour))
			run.harvest()
			// The log of a build that didn't read typed prompts yet.
			run.sql("UPDATE index_log SET index_version = index_version - 1")
			if out := run.push(); !strings.Contains(out, first) || run.adds(out) {
				t.Fatalf("the first publish says:\n%s", out)
			}
			run.publishedNow()

			now := c.Now
			if now == nil {
				now = c.Published
			}
			switch c.Lose {
			case losePublishedEntries:
				run.sql("UPDATE index_log SET entries_count = 1")
			case gainPublishedEntries:
				run.sql("UPDATE index_log SET entries_count = 9")
			}
			run.write(now, fixture.Read, time.Now().Add(time.Minute))
			run.harvest("--include-active")
			switch c.Lose {
			case "", losePublishedEntries, gainPublishedEntries:
			case loseLastLog:
				run.sql("DELETE FROM index_log WHERE id = (SELECT MAX(id) FROM index_log)")
				run.push()
				run.publishedNow()
				run.write(append(slices.Clone(now), "after"), fixture.Read, time.Now().Add(2*time.Minute))
				run.harvest("--include-active")
			case loseSavedCopy:
				saved, err := filepath.Glob(filepath.Join(run.output, "*", fixture.Session, "*"+defaults.TranscriptPrefix+"*"))
				if err != nil || len(saved) != 1 {
					t.Fatalf("saved copies %v: %v", saved, err)
				}
				if err := os.Remove(saved[0]); err != nil {
					t.Fatal(err)
				}
			case loseHarvestLog:
				run.sql("DELETE FROM ingest_log")
			default:
				t.Fatalf("unknown lose %q", c.Lose)
			}

			switch c.Deleted {
			case "":
			case deletedHere:
				run.delete()
			case deletedOnline:
				run.village.DeleteTranscript(schema.TranscriptID(run.session))
				// Only the answer to the publish tells of this deletion.
				run.requireWording("the publish after a deletion", run.push("--session", run.session), nil)
				return
			default:
				t.Fatalf("unknown deleted %q", c.Deleted)
			}

			status := schema.SyncStatusSynced
			if c.Messages > 0 || c.Subagent {
				status = schema.SyncStatusUpdated
			}
			run.requireStatus(status)
			run.requireWording("the dry run", run.push("--dry-run", "--session", run.session), fixture.Wording.Ask[c.Messages])
			var document struct {
				Sessions []struct {
					AddedMessages int `json:"added_messages"`
				} `json:"sessions"`
			}
			if out := run.push("--dry-run", "--json", "--session", run.session); json.Unmarshal([]byte(out), &document) != nil || len(document.Sessions) != 1 || document.Sessions[0].AddedMessages != c.Messages {
				t.Errorf("the dry run as JSON says %d messages are added, want %d:\n%s", len(document.Sessions), c.Messages, out)
			}
			for _, question := range fixture.Questions {
				said := run.ask("n\n", question...)
				run.requireQuestion(said, fixture.Wording.Ask[c.Messages])
				if out := said.stdout + said.stderr; !strings.Contains(out, "nothing was published") && strings.Contains(out, "Pushing to") {
					t.Errorf("a refused question published:\n%s", out)
				}
			}
			if c.Confirms {
				said := run.ask("y\n", fixture.Questions[1]...)
				run.requireQuestion(said, fixture.Wording.Ask[c.Messages])
				if !strings.Contains(said.stdout, "1 updated") {
					t.Fatalf("the confirmed update says:\n%s%s", said.stdout, said.stderr)
				}
				return
			}
			out := run.push("--session", run.session)
			if strings.Contains(out, "pushed 1 session(s)") != c.Uploads {
				t.Errorf("the update uploads: want %v, and it says:\n%s", c.Uploads, out)
			}
			run.requireWording("the update", out, fixture.Wording.Done[c.Messages])
			run.publishedNow()

			run.requireStatus(schema.SyncStatusSynced)
			run.write(append(slices.Clone(now), "after", "after"), fixture.Read, time.Now().Add(3*time.Minute))
			run.harvest("--include-active")
			run.requireStatus(schema.SyncStatusSynced)
			run.requireWording("the update after that", run.push(), nil)
		})
	}
}

// addedMessagesRun is one computer with one Claude Code session.
type addedMessagesRun struct {
	t       *testing.T
	fixture addedMessagesFixture
	dir     string
	cfg     string
	source  string
	output  string
	session string
	village *testutil.CollectiveVillage
}

func newAddedMessagesRun(t *testing.T, fixture addedMessagesFixture) *addedMessagesRun {
	t.Helper()
	dir, source := t.TempDir(), t.TempDir()
	run := &addedMessagesRun{t: t, fixture: fixture, dir: dir, source: source, output: filepath.Join(dir, "output"), session: fixture.Session, village: testutil.NewCollectiveVillage(t, selectedPushCollectives...)}
	writeTestCredentialsFor(t, dir, run.village.URL())
	run.cfg = writeCfg(t, dir, "added.yaml", "version: 1\nsources:\n  claude-code:\n    enabled: true\n    paths: ["+source+"]\n  opencode: {enabled: false}\n  cursor: {enabled: false}\n  codex: {enabled: false}\n  strike: {enabled: false}\n  antigravity-cli: {enabled: false}\n  pi: {enabled: false}\noutput:\n  basePath: "+run.output+"\npush:\n  method: all\n  visibility: private\n")
	return run
}

// write writes the session with the named lines.
func (r *addedMessagesRun) write(names []string, origin string, at time.Time) {
	r.t.Helper()
	var text strings.Builder
	for _, name := range names {
		line, ok := r.fixture.Lines[name]
		if !ok {
			r.t.Fatalf("the fixture has no line %q", name)
		}
		text.WriteString(line + "\n")
	}
	path, envelope := filepath.Join(r.source, "-workspace", r.fixture.Session+".jsonl"), r.fixture.Envelope
	if r.session == r.fixture.Subagent {
		path = filepath.Join(r.source, "-workspace", r.fixture.Session, "subagents", r.session+".jsonl")
		envelope += `,"agentId":"` + strings.TrimPrefix(r.session, "agent-") + `","isSidechain":true`
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	filled := strings.NewReplacer("@origin@", origin, "@envelope@", envelope, "@later@", time.Now().UTC().Format(time.RFC3339Nano)).Replace(text.String())
	if err := os.WriteFile(path, []byte(filled), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		r.t.Fatal(err)
	}
}

func (r *addedMessagesRun) harvest(args ...string) {
	r.t.Helper()
	if out, err := executeHarvestCmd(r.t, r.dir, append([]string{"--config", r.cfg}, args...)); err != nil {
		r.t.Fatalf("harvest %v: %v\n%s", args, err, out)
	}
}

// push publishes the way a git hook does and returns what it prints.
func (r *addedMessagesRun) push(args ...string) string {
	r.t.Helper()
	out, stderr, err := executePushCmdSeparate(r.t, r.dir, append([]string{"--non-interactive", "--quiet", "--config=" + r.cfg}, args...))
	if err != nil {
		r.t.Fatalf("push %v: %v\n%s%s", args, err, out, stderr)
	}
	return out
}

// ask publishes the session in a terminal and answers the question.
func (r *addedMessagesRun) ask(answer string, args ...string) runOutcome {
	r.t.Helper()
	context, out := (&selectedWorld{dir: r.dir, cfgPath: r.cfg}).push(r.t, append([]string{"--session", r.session}, args...), answer, true)
	if out.err != nil {
		r.t.Fatalf("push %v: %v\n%s", args, out.err, context)
	}
	return out
}

// requireQuestion checks that the question comes after the wording, and that the
// result doesn't repeat it.
func (r *addedMessagesRun) requireQuestion(said runOutcome, want []string) {
	r.t.Helper()
	before, _, asked := strings.Cut(said.stderr, "[y/N]")
	if text := strings.Join(want, "\n") + "\n"; !asked || want != nil && strings.Count(before, text) != 1 || want == nil && strings.Contains(before, "typed") {
		r.t.Errorf("the question says:\n%s\nwant %q before it", said.stderr, want)
	}
	if strings.Contains(said.stdout, "typed") {
		r.t.Errorf("the result repeats what the question said:\n%s", said.stdout)
	}
}

// delete deletes the transcript with the command, the way a person confirms it.
func (r *addedMessagesRun) delete() {
	r.t.Helper()
	shown := runVillageCommand(r.t, r.dir, false, strings.NewReader(""), []string{"delete", r.session, "--json"})
	_, code, _ := strings.Cut(shown.stdout, "--"+deleteConfirmFlag+" ")
	code, _, _ = strings.Cut(code, `"`)
	if out := runVillageCommand(r.t, r.dir, false, strings.NewReader(""), []string{"delete", r.session, "--" + deleteConfirmFlag, code}); out.err != nil {
		r.t.Fatalf("delete: %v\n%s%s%s", out.err, shown.stdout, out.stdout, out.stderr)
	}
}

func (r *addedMessagesRun) sql(statement string) {
	r.t.Helper()
	conn, err := sqlite.OpenConn(string(defaults.ResolveDBFilePathWith(r.dir)))
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close()
	if err := sqlitex.ExecuteTransient(conn, statement, nil); err != nil {
		r.t.Fatal(err)
	}
}

// publishedNow gives the receipt a time after every reading, so only the missing
// messages can make the session one with an update.
func (r *addedMessagesRun) publishedNow() {
	r.t.Helper()
	r.sql("UPDATE sessions SET pushed_at = 9000000000000")
}

// adds reports whether a text says that messages are added, in any wording.
func (r *addedMessagesRun) adds(text string) bool {
	return strings.Contains(text, "message") || strings.Contains(text, "typed")
}

func (r *addedMessagesRun) requireWording(what, text string, want []string) {
	r.t.Helper()
	if want == nil {
		if r.adds(text) {
			r.t.Errorf("%s must not say that messages are added:\n%s", what, text)
		}
		return
	}
	if !strings.HasSuffix(text, "\n"+strings.Join(want, "\n")+"\n") || strings.Count(text, want[1]) != 1 {
		r.t.Errorf("%s says:\n%s\nwant it to end with %q", what, text, want)
	}
}

// requireStatus asks both lists of the dashboard for the session.
func (r *addedMessagesRun) requireStatus(want schema.SyncStatus) {
	r.t.Helper()
	cfg, err := loadConfig(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	options, err := generationStoreOptionsReadOnly(r.output)
	if err != nil {
		r.t.Fatal(err)
	}
	db, err := store.Open(string(defaults.ResolveDBFilePathWith(r.dir)), options...)
	if err != nil {
		r.t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(r.t.Context())
	server := api.NewServer(api.ServerConfig{Port: 0, Store: db, Config: cfg, ConfigHome: r.dir, DataHome: r.dir, StateHome: r.dir})
	if err := server.Listen(ctx); err != nil {
		cancel()
		r.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			r.t.Error(err)
		}
	}()
	for _, view := range []string{"", "?view=grouped"} {
		if view == "" && r.session == r.fixture.Subagent {
			continue // This list counts a subagent on the row of its parent.
		}
		response, err := http.Get("http://" + server.Addr().String() + defaults.RouteSyncSessions.String() + view)
		if err != nil {
			r.t.Fatal(err)
		}
		var body json.RawMessage
		err = json.NewDecoder(response.Body).Decode(&body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			r.t.Fatalf("list %q: status %d, %v\n%s", view, response.StatusCode, err, body)
		}
		if !strings.Contains(string(body), `"syncStatus":"`+string(want)+`"`) {
			r.t.Errorf("the list %q doesn't show the session as %s:\n%s", view, want, body)
		}
	}
}
