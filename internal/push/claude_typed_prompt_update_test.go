package push_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/claude_typed_prompt_update.yaml
var claudeTypedPromptUpdateYAML []byte

type claudeTypedPromptUpdate struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name    string           `yaml:"name"`
		Session ingest.SessionID `yaml:"session"`
		Managed bool             `yaml:"managed"`
	} `yaml:"cases"`
	Before  string   `yaml:"before"`
	After   string   `yaml:"after"`
	Prompt  int      `yaml:"prompt"`
	Text    string   `yaml:"text"`
	Secret  string   `yaml:"secret"`
	Harness string   `yaml:"harness"`
	Lines   []string `yaml:"lines"`
}

// TestATypedPromptBecomesAMessageAtItsPlace harvests and publishes a session
// again after its prompt is read as a message. The entry numbers that links and
// notes name must not move.
func TestATypedPromptBecomesAMessageAtItsPlace(t *testing.T) {
	t.Parallel()
	var fixture claudeTypedPromptUpdate
	if err := testutil.DecodeNamedFixtureYAML(claudeTypedPromptUpdateYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			source, output := t.TempDir(), t.TempDir()
			db := storetest.Open(t)
			if c.Managed {
				db = ppeOpenStore(t)
			}

			fixture.harvest(t, db, source, output, fixture.Before, 2*time.Hour)
			before := publishTypedPrompt(t, db, c.Session)
			if before.Turns[fixture.Prompt].Role != schema.RoleSystem || strings.Contains(before.Turns[fixture.Prompt].Content, fixture.Text) {
				t.Fatalf("the first harvest already reads the prompt as a message: %+v", before.Turns[fixture.Prompt])
			}
			notes := noteEveryEntry(t, db, c.Session, len(fixture.Lines))

			fixture.harvest(t, db, source, output, fixture.After, -time.Minute)
			noted := notedEntries(t, db, c.Session)
			for index, id := range notes {
				if at := noted[id]; !slices.Equal(at, []int{index}) {
					t.Errorf("the note on entry %d is on %v now", index, at)
				}
			}
			after := publishTypedPrompt(t, db, c.Session)
			if len(after.Turns) != len(before.Turns) {
				t.Fatalf("the published transcript has %d turns, want the %d it had", len(after.Turns), len(before.Turns))
			}
			for i, turn := range after.Turns {
				if turn.Index != before.Turns[i].Index {
					t.Errorf("turn %d is number %d now, and was %d", i, turn.Index, before.Turns[i].Index)
				}
				if i != fixture.Prompt && (turn.Role != before.Turns[i].Role || turn.Content != before.Turns[i].Content) {
					t.Errorf("turn %d changed from %+v to %+v", i, before.Turns[i], turn)
				}
			}
			if turn := after.Turns[fixture.Prompt]; turn.Role != schema.RoleUser || !strings.Contains(turn.Content, fixture.Text) || strings.Contains(turn.Content, fixture.Secret) {
				t.Errorf("the published prompt is %+v, want a user message without its secret", turn)
			}
			if got, want := *after.ConversationTurnCount, *before.ConversationTurnCount+1; got != want {
				t.Errorf("the published transcript counts %d messages, want %d", got, want)
			}

			local, err := export.ExportSession(t.Context(), db, nil, c.Session.String())
			if err != nil {
				t.Fatal(err)
			}
			if *local.ConversationTurnCount != *after.ConversationTurnCount {
				t.Errorf("the session counts %d messages here and %d where it is published", *local.ConversationTurnCount, *after.ConversationTurnCount)
			}
			shown, err := json.Marshal(local)
			if err != nil {
				t.Fatal(err)
			}
			requireCopies(t, "the export", shown, fixture.Text, 1)
			requireCopies(t, "the export", shown, fixture.Secret, 0)
			requireCopies(t, "the export", shown, fixture.Harness, 0)
		})
	}
}

// harvest writes both transcripts with an origin, gives them an age, and runs a
// harvest over them. A negative age makes them newer than the harvest before.
func (f claudeTypedPromptUpdate) harvest(t *testing.T, db *store.Store, source, output, origin string, age time.Duration) {
	t.Helper()
	const parent = "11111111-1111-4111-8111-111111111111"
	envelope := `"sessionId":"` + parent + `","timestamp":"2026-01-01T00:00:00Z","cwd":"/workspace"`
	for path, replace := range map[string]*strings.Replacer{
		filepath.Join(source, "-workspace", parent+".jsonl"):                           strings.NewReplacer("@id@", "main", "@origin@", origin, "@envelope@", envelope),
		filepath.Join(source, "-workspace", parent, "subagents", "agent-abc123.jsonl"): strings.NewReplacer("@id@", "agent", "@origin@", origin, "@envelope@", envelope+`,"agentId":"abc123","isSidechain":true`),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(replace.Replace(strings.Join(f.Lines, "\n"))+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	files := &ingest.OSFileSystem{}
	pipeline, err := ingest.NewPipeline(files, testutil.NoGitResolver(), ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources: map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(source)}},
		},
		OutputDir: ingest.ResolvedPath(output), Parallelism: 1,
	}, ingest.WithArenaSizeBytes(64<<20), ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(t.Context())
	if err != nil || result.Summary.New+result.Summary.Updated != 2 || result.Summary.Errors != 0 {
		t.Fatalf("harvest: error=%v result=%+v", err, result)
	}
}

func publishTypedPrompt(t *testing.T, db *store.Store, session ingest.SessionID) *schema.SessionDetailPayload {
	t.Helper()
	engine, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	publisher := ppePublisher(publishedProvenanceEnvelopeCase{Advertisement: "graph"})
	pipeline, err := push.NewPipeline(db, publisher, baseCreds(), baseTestConfig(), nil, push.PipelineConfig{Force: true, Concurrency: 1, FilterSessionIDs: []string{session.String()}}, engine, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	published, err := pipeline.Run(t.Context())
	if err != nil || len(published.Sessions) != 1 || published.Sessions[0].Error != nil || len(publisher.Calls) != 1 {
		t.Fatalf("publish: error=%v result=%+v", err, published)
	}
	var envelope schema.TranscriptContent
	if err := json.Unmarshal(publisher.Calls[0].TranscriptBody, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.SessionDetail
}

// noteEveryEntry writes a note on each entry of a session and returns their ids.
func noteEveryEntry(t *testing.T, db *store.Store, session ingest.SessionID, entries int) []string {
	t.Helper()
	annotator, err := db.GetAnnotatorIDByName(t.Context(), "human-web")
	if err != nil || annotator == "" {
		t.Fatalf("annotator: %q, %v", annotator, err)
	}
	kind, err := db.GetAnnotationTypeID(t.Context(), "user.custom_label")
	if err != nil || kind == "" {
		t.Fatalf("annotation type: %q, %v", kind, err)
	}
	notes := make([]string, entries)
	for index := range notes {
		notes[index], err = db.CreateEntryAnnotation(t.Context(), ingest.EntryAnnotationParams{
			SessionID: session.String(), EntryIndex: index, AnnotatorID: annotator, AnnotationTypeID: kind, Value: "synthetic note",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return notes
}

// notedEntries returns the entries each note of a session is on.
func notedEntries(t *testing.T, db *store.Store, session ingest.SessionID) map[string][]int {
	t.Helper()
	notes, err := db.GetEntryAnnotationsForSession(t.Context(), session.String())
	if err != nil {
		t.Fatal(err)
	}
	entries := make(map[string][]int, len(notes))
	for _, note := range notes {
		if note.TargetEntryIndex != nil {
			entries[note.ID] = append(entries[note.ID], *note.TargetEntryIndex)
		}
	}
	return entries
}
