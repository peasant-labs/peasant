package push_test

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/loaded_files.yaml
var loadedFilesYAML []byte

type loadedFilesCase struct {
	Name         string            `yaml:"name"`
	Like         string            `yaml:"like"`
	Managed      bool              `yaml:"managed"`
	Harness      ingest.Harness    `yaml:"harness"`
	Session      string            `yaml:"session"`
	Files        map[string]string `yaml:"files"`
	Instructions int               `yaml:"instructions"`
	Memory       int               `yaml:"memory"`
	Unknown      []string          `yaml:"unknown"`
	Line         string            `yaml:"line"`
	Stays        []string          `yaml:"stays"`
	Title        string            `yaml:"title"`
}

func loadLoadedFilesCases(t *testing.T) []loadedFilesCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Cases         []loadedFilesCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(loadedFilesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	byName := map[string]loadedFilesCase{}
	for i, c := range fixture.Cases {
		if c.Like != "" {
			like := byName[c.Like]
			like.Name, like.Managed, like.Line = c.Name, c.Managed, cmp.Or(c.Line, like.Line)
			fixture.Cases[i] = like
		}
		byName[fixture.Cases[i].Name] = fixture.Cases[i]
	}
	return fixture.Cases
}

// harvestLoadedFiles writes the session a harness would write and harvests it
// with the real pipeline.
func harvestLoadedFiles(t *testing.T, c loadedFilesCase) *store.Store {
	t.Helper()
	source, output := t.TempDir(), t.TempDir()
	for name, text := range c.Files {
		path := filepath.Join(source, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db := storetest.Open(t)
	if c.Managed {
		db = ppeOpenStore(t)
	}
	files := &ingest.OSFileSystem{}
	pipeline, err := ingest.NewPipeline(files, testutil.NoGitResolver(), ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources: map[ingest.Harness]ingest.SourceConfig{
			c.Harness: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(source)}},
		},
		OutputDir: ingest.ResolvedPath(output), Parallelism: 1,
	}, ingest.WithArenaSizeBytes(64<<20), ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithAnalyzer(metrics.NewEngine(db)), ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(t.Context())
	if err != nil || result.Summary.New != 1 || result.Summary.Errors != 0 {
		t.Fatalf("harvest: error=%v result=%+v", err, result)
	}
	return db
}

func loadedFilesRedactor(t *testing.T) redact.Redactor {
	t.Helper()
	engine, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

var loadedFilesPrivate = []string{"secret-instruction", "secret-memory", "secret-name"}

// publishLoadedFiles runs one push of the session and returns its result and what
// the stand-in server got.
func publishLoadedFiles(t *testing.T, db *store.Store, session string, runCfg push.PipelineConfig, policy push.LoadedFilePolicy) (push.SessionPushResult, *testutil.StubPublisher) {
	t.Helper()
	publisher := ppePublisher(publishedProvenanceEnvelopeCase{Advertisement: "graph"})
	runCfg.Concurrency, runCfg.FilterSessionIDs = 1, []string{session}
	pipeline, err := push.NewPipeline(db, publisher, baseCreds(), baseTestConfig(), nil, runCfg, loadedFilesRedactor(t), &bytes.Buffer{}, push.WithLoadedFiles(policy, db))
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(t.Context())
	if err != nil || result.LoadedFileChoicesError != nil || len(result.Sessions) != 1 || result.Sessions[0].Error != nil {
		t.Fatalf("publish: error=%v result=%+v", err, result)
	}
	return result.Sessions[0], publisher
}

// forgetFileChoices takes back the choice to include the files of a session.
func forgetFileChoices(t *testing.T, db *store.Store, session string) {
	t.Helper()
	taken := []store.RedactionChoice{{Kind: store.ChoiceInstructions, Decision: store.DecisionLeaveIn}, {Kind: store.ChoiceMemory, Decision: store.DecisionLeaveIn}}
	if err := db.SaveRedactionChoices(t.Context(), []store.SessionChoices{{SessionID: ingest.SessionID(session), Withdrawn: taken}}, 1); err != nil {
		t.Fatal(err)
	}
}

func requireNoPrivateText(t *testing.T, where string, text []byte) {
	t.Helper()
	for _, private := range loadedFilesPrivate {
		if n := bytes.Count(text, []byte(private)); n > 0 {
			t.Errorf("%s holds %q %d times", where, private, n)
		}
	}
}

// TestFilesTheHarnessLoadedAreLeftOut harvests what each harness writes and
// looks for the text of the files in everything a publish, its review, the
// preview and an export hold. The same session with the files included holds
// them again, at the same places.
func TestFilesTheHarnessLoadedAreLeftOut(t *testing.T) {
	t.Parallel()
	for _, c := range loadLoadedFilesCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			db := harvestLoadedFiles(t, c)
			session, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{})
			body := publisher.Calls[0].TranscriptBody
			requireNoPrivateText(t, "the uploaded transcript", body)
			requireNoPrivateText(t, "the uploaded metadata", publisher.Calls[0].MetadataJSON)
			exported, err := export.ExportSession(t.Context(), db, nil, c.Session)
			if err != nil {
				t.Fatal(err)
			}
			local, err := json.Marshal(exported)
			if err != nil {
				t.Fatal(err)
			}
			requireNoPrivateText(t, "the export", local)
			for _, text := range c.Stays {
				encoded, _ := json.Marshal(text)
				if !bytes.Contains(body, bytes.Trim(encoded, `"`)) {
					t.Errorf("the uploaded transcript lost %q", text)
				}
			}
			if !strings.Contains(string(body), c.Line) {
				t.Errorf("the uploaded transcript does not say %q", c.Line)
			}
			if title := `"titleGenerated":"` + c.Title + `"`; c.Title != "" && !bytes.Contains(publisher.Calls[0].MetadataJSON, []byte(title)) {
				t.Errorf("the uploaded metadata does not hold %s", title)
			}
			found := session.LoadedFiles.Found
			if got := [2]int{found.Count(loadedfiles.Instructions), found.Count(loadedfiles.Memory)}; got != [2]int{c.Instructions, c.Memory} || !slices.Equal(found.UnknownKinds, c.Unknown) || found.Unplaced {
				t.Errorf("the publish found %v and unknown %v (unplaced %t), want %d, %d and %v", got, found.UnknownKinds, found.Unplaced, c.Instructions, c.Memory, c.Unknown)
			}

			// The dry run says what the publish did.
			forecast, silent := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{DryRun: true, Force: true}, push.LoadedFilePolicy{})
			if len(silent.Calls) != 0 || !reflect.DeepEqual(forecast.LoadedFiles, session.LoadedFiles) {
				t.Errorf("the dry run says %+v, and the publish did %+v", forecast.LoadedFiles, session.LoadedFiles)
			}

			// The preview and the terminal review read the entries another way.
			entries, _, err := transcript.LoadEntriesForDetail(t.Context(), db, ingest.SessionID(c.Session), transcript.DetailLoadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			entries, _, err = ingest.LeaveOutUnreadParts(entries)
			if err != nil {
				t.Fatal(err)
			}
			reviewed, err := json.Marshal(push.LoadedFilePolicy{}.LeaveOut(t.Context(), db)(c.Session, entries))
			if err != nil {
				t.Fatal(err)
			}
			requireNoPrivateText(t, "the review", reviewed)
			for _, text := range c.Stays {
				encoded, _ := json.Marshal(text)
				if !bytes.Contains(reviewed, bytes.Trim(encoded, `"`)) {
					t.Errorf("the review lost %q", text)
				}
			}

			included, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{Force: true}, push.LoadedFilePolicy{Now: push.FileChoices{Instructions: config.LoadedFileInclude, Memory: config.LoadedFileInclude}})
			sent := append(slices.Clone(publisher.Calls[0].TranscriptBody), publisher.Calls[0].MetadataJSON...)
			for private, count := range map[string]int{"secret-instruction": c.Instructions + len(c.Unknown), "secret-memory": c.Memory} {
				if bytes.Contains(sent, []byte(private)) != (count > 0) {
					t.Errorf("with the files included, the upload holds %q: %t, want %t", private, count == 0, count > 0)
				}
			}
			if len(included.LoadedFiles.Found.UnknownKinds) > 0 {
				t.Errorf("the publish says it left out %v, and it kept everything", included.LoadedFiles.Found.UnknownKinds)
			}
			for _, kind := range included.LoadedFiles.Kinds {
				if !kind.Included || kind.Decided != push.DecidedNow {
					t.Errorf("the publish says %+v, want the files included by this run", kind)
				}
			}
			forgetFileChoices(t, db, c.Session)
			var without, with schema.TranscriptContent
			if err := errors.Join(json.Unmarshal(body, &without), json.Unmarshal(publisher.Calls[0].TranscriptBody, &with)); err != nil {
				t.Fatal(err)
			}
			requireSameNumbers(t, with.SessionDetail.Turns, without.SessionDetail.Turns)
		})
	}
}

// TestFileContentsAreShown holds the texts a person sees of the files to what
// LeaveOut finds: each kind that is found has a text, and nothing of the session
// beside the files is among them.
func TestFileContentsAreShown(t *testing.T) {
	t.Parallel()
	for _, c := range loadLoadedFilesCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			db := harvestLoadedFiles(t, c)
			entries, _, err := transcript.LoadEntriesForDetail(t.Context(), db, ingest.SessionID(c.Session), transcript.DetailLoadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, found := loadedfiles.LeaveOut(entries, loadedfiles.Keep{})
			texts := map[loadedfiles.Kind]string{}
			for _, content := range loadedfiles.Contents(entries) {
				texts[content.Kind] += content.Text + "\n"
				if strings.Contains(content.Name, "secret-name") || content.Kind == loadedfiles.Memory && content.Name != "" {
					t.Errorf("the name %q is shown", content.Name)
				}
			}
			for _, want := range []struct {
				kind    loadedfiles.Kind
				private string
				count   int
			}{{loadedfiles.Instructions, "secret-instruction", c.Instructions}, {loadedfiles.Memory, "secret-memory", c.Memory}} {
				if count := found.Count(want.kind); count > 0 != (texts[want.kind] != "") || want.count > 0 && !strings.Contains(texts[want.kind], want.private) {
					t.Errorf("%d files of the kind %s are found, and their text is %q", count, want.kind, texts[want.kind])
				}
			}
			if names := found.Names(); len(names) > found.Count(loadedfiles.Instructions) || slices.Contains(names, "") {
				t.Errorf("the names %q are more than the %d files", names, found.Count(loadedfiles.Instructions))
			}
		})
	}
}

// requireSameNumbers fails when a turn has another number or source, which links
// to a turn and notes use.
func requireSameNumbers(t *testing.T, before, after []schema.TurnDetail) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("the transcript has %d turns, want the %d it had", len(after), len(before))
	}
	beforeNumbers, afterNumbers := displayNumbers(t, before), displayNumbers(t, after)
	if !slices.Equal(beforeNumbers, afterNumbers) {
		t.Errorf("the turns have the numbers %v, want %v", afterNumbers, beforeNumbers)
	}
	for i := range after {
		if after[i].Index != before[i].Index || after[i].SourceEntryRef != before[i].SourceEntryRef || after[i].Role != before[i].Role {
			t.Errorf("turn %d is %d (%s) now, and was %d (%s)", i, after[i].Index, after[i].Role, before[i].Index, before[i].Role)
		}
	}
}

// displayNumbers are the numbers a reader sees beside the turns.
func displayNumbers(t *testing.T, turns []schema.TurnDetail) []string {
	t.Helper()
	raw, err := json.Marshal(schema.SessionDetailPayload{Turns: turns})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := schema.NewTranscriptCookTurns(raw)
	if err != nil {
		t.Fatal(err)
	}
	cooked, err := schema.CookTranscriptRows(rows, schema.HarnessClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	numbers := make([]string, len(cooked))
	for i, row := range cooked {
		numbers[i] = row.DisplayNumber
	}
	return numbers
}

// TestInstructionsAndMemoryAreSeparateChoices includes one kind of the files of
// a line that holds both.
func TestInstructionsAndMemoryAreSeparateChoices(t *testing.T) {
	t.Parallel()
	cases := loadLoadedFilesCases(t)
	db := harvestLoadedFiles(t, cases[0])
	for kept, choice := range map[string]push.FileChoices{
		"secret-instruction": {Instructions: config.LoadedFileInclude, Memory: config.LoadedFileLeaveOut},
		"secret-memory":      {Instructions: config.LoadedFileLeaveOut, Memory: config.LoadedFileInclude},
	} {
		_, publisher := publishLoadedFiles(t, db, cases[0].Session, push.PipelineConfig{Force: true}, push.LoadedFilePolicy{Now: choice})
		sent := append(slices.Clone(publisher.Calls[0].TranscriptBody), publisher.Calls[0].MetadataJSON...)
		for _, private := range []string{"secret-instruction", "secret-memory"} {
			if bytes.Contains(sent, []byte(private)) != (private == kept) {
				t.Errorf("with only %s included, the upload holds %q: %t", kept, private, private != kept)
			}
		}
	}
}

//go:embed testdata/loaded_file_saves.yaml
var loadedFileSavesYAML []byte

//go:embed testdata/loaded_file_policy.yaml
var loadedFilePolicyYAML []byte

func TestWhoDecidesAboutLoadedFiles(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string                  `yaml:"name"`
			Now     config.LoadedFileChoice `yaml:"now"`
			Answer  config.LoadedFileChoice `yaml:"answer"`
			Saved   config.LoadedFileChoice `yaml:"saved"`
			Setting config.LoadedFileChoice `yaml:"setting"`
			Include bool                    `yaml:"include"`
			By      push.FileDecider        `yaml:"by"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(loadedFilePolicyYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	_, found := loadedfiles.LeaveOut([]schema.SessionEntry{{
		Harness: schema.HarnessClaudeCode, PartType: new("attachment"), Extra: new(`{"attachment":{"type":"instructions","files":[{"path":"/w/CLAUDE.md","type":"Project"}]}}`),
	}}, loadedfiles.Keep{})
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			saved := push.FileChoices{Instructions: c.Saved}
			policy := push.LoadedFilePolicy{Now: push.FileChoices{Instructions: c.Now}, Answer: push.FileChoices{Instructions: c.Answer}, Setting: push.FileChoices{Instructions: c.Setting}}
			if keep := policy.Keep(saved); keep.Instructions != c.Include || keep.Memory {
				t.Errorf("keeps %+v, want instructions %t and no memory", keep, c.Include)
			}
			result := policy.Result(saved, found)
			if len(result.Kinds) != 1 || result.Kinds[0].Included != c.Include || result.Kinds[0].Decided != c.By {
				t.Errorf("the run says %+v, want included %t by %s", result.Kinds, c.Include, c.By)
			}
		})
	}
}

// TestTheChoiceIsKeptForUpdates publishes a session with a choice and then again
// without one, as a hook does.
func TestTheChoiceIsKeptForUpdates(t *testing.T) {
	t.Parallel()
	c := loadLoadedFilesCases(t)[0]
	db := harvestLoadedFiles(t, c)
	publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{Now: push.FileChoices{Instructions: config.LoadedFileInclude}})
	again, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{Force: true}, push.LoadedFilePolicy{})
	sent := append(slices.Clone(publisher.Calls[0].TranscriptBody), publisher.Calls[0].MetadataJSON...)
	if !bytes.Contains(sent, []byte("secret-instruction")) || bytes.Contains(sent, []byte("secret-memory")) {
		t.Error("the update did not keep the choice")
	}
	if len(again.LoadedFiles.Kinds) != 2 || again.LoadedFiles.Kinds[0].Decided != push.DecidedBefore || again.LoadedFiles.Kinds[1].Decided != push.DecidedByNobody {
		t.Errorf("the update says %+v", again.LoadedFiles.Kinds)
	}
	unchanged, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{})
	if unchanged.Status != push.PushStatusSkipped || unchanged.LoadedFiles.StillPublished || len(publisher.Calls) != 0 {
		t.Errorf("an unchanged session was sent again: %+v", unchanged)
	}
}

// TestAPersonUpdatesAPublishedTranscript publishes a session with its files and
// forgets the choice. A person who then publishes it by hand takes the files out,
// although nothing else changed.
func TestAPersonUpdatesAPublishedTranscript(t *testing.T) {
	t.Parallel()
	c := loadLoadedFilesCases(t)[0]
	for name, by := range map[string]struct {
		run   push.PipelineConfig
		files push.LoadedFilePolicy
	}{
		"in the browser":      {files: push.LoadedFilePolicy{ByPerson: true}},
		"with a new audience": {run: push.PipelineConfig{ChangeVisibility: true, Visibility: schema.VisibilityPrivate}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := harvestLoadedFiles(t, c)
			include := push.FileChoicesFor(loadedfiles.Keep{Instructions: true, Memory: true})
			publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{Now: include})
			forgetFileChoices(t, db, c.Session)
			updated, publisher := publishLoadedFiles(t, db, c.Session, by.run, by.files)
			if updated.Status == push.PushStatusSkipped || len(publisher.Calls) != 1 {
				t.Fatalf("the update was not sent: %+v", updated)
			}
			requireNoPrivateText(t, "the updated transcript", publisher.Calls[0].TranscriptBody)
			requireNoPrivateText(t, "the updated metadata", publisher.Calls[0].MetadataJSON)
		})
	}
}

// TestAPublishedTranscriptChangesOnlyWhenAPersonUpdatesIt publishes a session
// with its files, as earlier versions did, and forgets the choice. A run nobody
// was asked in leaves the transcript as it is. An update that takes the files
// out keeps every number, and every note on its entry.
func TestAPublishedTranscriptChangesOnlyWhenAPersonUpdatesIt(t *testing.T) {
	t.Parallel()
	for _, c := range loadLoadedFilesCases(t) {
		if c.Name != "codex agents file in a managed store" && c.Name != "claude instructions line" {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			db := harvestLoadedFiles(t, c)
			include := push.FileChoices{Instructions: config.LoadedFileInclude, Memory: config.LoadedFileInclude}
			_, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{Now: include})
			var before, after schema.TranscriptContent
			if err := json.Unmarshal(publisher.Calls[0].TranscriptBody, &before); err != nil {
				t.Fatal(err)
			}
			forgetFileChoices(t, db, c.Session)
			for _, dryRun := range []bool{true, false} {
				silent, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{DryRun: dryRun}, push.LoadedFilePolicy{})
				if silent.Status != push.PushStatusSkipped || !silent.LoadedFiles.StillPublished || len(publisher.Calls) != 0 {
					t.Errorf("dry run %t: a run nobody was asked in changed the transcript: %+v", dryRun, silent)
				}
			}
			updated, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{Now: push.FileChoices{Instructions: config.LoadedFileLeaveOut, Memory: config.LoadedFileLeaveOut}})
			if updated.Status == push.PushStatusSkipped || len(publisher.Calls) != 1 {
				t.Fatalf("the person's update was not sent: %+v", updated)
			}
			if err := json.Unmarshal(publisher.Calls[0].TranscriptBody, &after); err != nil {
				t.Fatal(err)
			}
			requireNoPrivateText(t, "the updated transcript", publisher.Calls[0].TranscriptBody)
			requireSameNumbers(t, before.SessionDetail.Turns, after.SessionDetail.Turns)
			var metadata struct {
				Entries []schema.SessionEntry `json:"entries"`
			}
			if err := json.Unmarshal(publisher.Calls[0].MetadataJSON, &metadata); err != nil {
				t.Fatal(err)
			}
			stored, err := db.ListEntries(t.Context(), ingest.SessionID(c.Session))
			if err != nil {
				t.Fatal(err)
			}
			for i, entry := range metadata.Entries {
				if entry.EntryIndex != stored[i].EntryIndex {
					t.Errorf("entry %d is number %d in the update, and %d here", i, entry.EntryIndex, stored[i].EntryIndex)
				}
			}
			kept, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(kept, []byte("secret-instruction")) {
				t.Error("the session on this computer lost its files")
			}
		})
	}
}

// TestFilesInEarlierHistoryAreLeftOut publishes a session whose earlier history
// holds the files, and nothing else does.
func TestFilesInEarlierHistoryAreLeftOut(t *testing.T) {
	t.Parallel()
	for _, c := range loadLoadedFilesCases(t) {
		if c.Name != "claude older reminder before the words of a person" {
			continue
		}
		message := claudeUserMessage(t, c)
		db := ppeOpenStore(t)
		built := ppeBuild(t, publishedProvenanceEnvelopeCase{Name: "earlier", Path: "snapshot", Stats: "positive", CaptureCount: "mirrored", Entries: "provenance", Earlier: "one"})
		partition := &built.generation.Generation.Earlier[0].Content
		partition.NativeMetadata = nil // it is the metadata of another harness
		earlier := &partition.Entries[0]
		earlier.ContentPreview = &message
		built.blobs[earlier.SourceEntryRef] = []byte(message)
		storetest.SeedGenerationPublication(t, db, built.meta, built.generation, built.blobs)

		session, publisher := publishLoadedFiles(t, db, string(ppeSessionID), push.PipelineConfig{}, push.LoadedFilePolicy{})
		body := publisher.Calls[0].TranscriptBody
		requireNoPrivateText(t, "the uploaded transcript", body)
		requireNoPrivateText(t, "the uploaded metadata", publisher.Calls[0].MetadataJSON)
		if !bytes.Contains(body, []byte(c.Line)) || !bytes.Contains(body, []byte("tidy the desk")) {
			t.Errorf("the earlier history does not say %q beside the words of the person:\n%s", c.Line, body)
		}
		if found := session.LoadedFiles.Found.Count(loadedfiles.Instructions); found != 1 {
			t.Errorf("the publish found %d instruction files, want 1", found)
		}
	}
}

// claudeUserMessage is the first message of a case, as one text.
func claudeUserMessage(t *testing.T, c loadedFilesCase) string {
	t.Helper()
	for _, text := range c.Files {
		var line struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		first, _, _ := strings.Cut(text, "\n")
		if err := json.Unmarshal([]byte(first), &line); err != nil {
			t.Fatal(err)
		}
		var blocks []string
		for _, block := range line.Message.Content {
			blocks = append(blocks, block.Text)
		}
		return strings.Join(blocks, "\n")
	}
	t.Fatal("the case has no file")
	return ""
}

// TestFilesInOneTextAreLeftOutTogether includes the instructions of sessions in
// which the agent wrote both kinds into one text. Both go, and the run says so
// about both.
func TestFilesInOneTextAreLeftOutTogether(t *testing.T) {
	t.Parallel()
	names := []string{"claude older reminder as its own message", "claude context that holds the files", "claude system prompt that holds the files"}
	for _, c := range loadLoadedFilesCases(t) {
		if !slices.Contains(names, c.Name) {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			db := harvestLoadedFiles(t, c)
			session, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{Answer: push.FileChoices{Instructions: config.LoadedFileInclude, Memory: config.LoadedFileLeaveOut}})
			requireNoPrivateText(t, "the uploaded transcript", publisher.Calls[0].TranscriptBody)
			requireNoPrivateText(t, "the uploaded metadata", publisher.Calls[0].MetadataJSON)
			reasons := map[loadedfiles.Kind]push.FileReason{}
			for _, kind := range session.LoadedFiles.Kinds {
				if kind.Included {
					t.Errorf("the run says that it included %s", kind.Files.List())
				}
				reasons[kind.Kind] = kind.Reason
			}
			want := map[loadedfiles.Kind]push.FileReason{loadedfiles.Instructions: push.ReasonSameText, loadedfiles.Memory: ""}
			if !maps.Equal(reasons, want) {
				t.Errorf("the run gives the reasons %v, want %v", reasons, want)
			}
			requireSavedFileChoices(t, db, c.Session, push.FileChoices{Instructions: config.LoadedFileInclude, Memory: config.LoadedFileLeaveOut})
		})
	}
}

// TestARedactionDoesNotBringAFileIntoTheTitle redacts a text that stands in a
// message and in a left out file. A title is made again without what was
// redacted, and must not be made from the file.
func TestARedactionDoesNotBringAFileIntoTheTitle(t *testing.T) {
	t.Parallel()
	for _, c := range loadLoadedFilesCases(t) {
		if c.Name != "codex older agents file that repeats the title" {
			continue
		}
		db := harvestLoadedFiles(t, c)
		redacted := store.RedactionChoice{Kind: store.ChoiceText, Decision: store.DecisionRedact, Text: db.RedactionKey().Text("Rosa Example", false)}
		if err := db.SaveRedactionChoices(t.Context(), []store.SessionChoices{{SessionID: ingest.SessionID(c.Session), Chosen: []store.RedactionChoice{redacted}}}, 1); err != nil {
			t.Fatal(err)
		}
		_, publisher := publishLoadedFiles(t, db, c.Session, push.PipelineConfig{}, push.LoadedFilePolicy{})
		sent := append(slices.Clone(publisher.Calls[0].TranscriptBody), publisher.Calls[0].MetadataJSON...)
		requireNoPrivateText(t, "the upload", sent)
		if !bytes.Contains(sent, []byte(`"titleGenerated":"tidy the desk"`)) {
			t.Error("the title is not made from the message of the person")
		}
		if bytes.Contains(sent, []byte("Rosa Example")) || !bytes.Contains(sent, []byte("the desk is tidy")) {
			t.Error("the upload holds the redacted text, or lost the rest of its message")
		}
	}
}

func requireSavedFileChoices(t *testing.T, db *store.Store, session string, want push.FileChoices) {
	t.Helper()
	choices, err := db.RedactionChoices(t.Context(), ingest.SessionID(session))
	if err != nil {
		t.Fatal(err)
	}
	if got := push.SavedFileChoices(choices.Set(db.RedactionKey())); got != want {
		t.Errorf("the choices saved are %+v, want %+v", got, want)
	}
}

// TestAChoiceIsSavedForFilesThatComeLater publishes a session without memory
// files.
func TestAChoiceIsSavedForFilesThatComeLater(t *testing.T) {
	t.Parallel()
	type choices struct {
		Instructions config.LoadedFileChoice `yaml:"instructions"`
		Memory       config.LoadedFileChoice `yaml:"memory"`
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string  `yaml:"name"`
			Now     choices `yaml:"now"`
			Answer  choices `yaml:"answer"`
			Setting choices `yaml:"setting"`
			Saves   choices `yaml:"saves"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(loadedFileSavesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	sessions := loadLoadedFilesCases(t)
	at := slices.IndexFunc(sessions, func(c loadedFilesCase) bool { return c.Name == "codex older agents file" })
	if at < 0 {
		t.Fatal("no session with an instruction file only")
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			db := harvestLoadedFiles(t, sessions[at])
			policy := push.LoadedFilePolicy{Now: push.FileChoices(c.Now), Answer: push.FileChoices(c.Answer), Setting: push.FileChoices(c.Setting)}
			publishLoadedFiles(t, db, sessions[at].Session, push.PipelineConfig{}, policy)
			requireSavedFileChoices(t, db, sessions[at].Session, push.FileChoices(c.Saves))
		})
	}
}

// TestATitleThatOnlyStartsLikeTheFileIsMadeAgain has a title that an earlier
// version made, which cleaned the text another way.
func TestATitleThatOnlyStartsLikeTheFileIsMadeAgain(t *testing.T) {
	t.Parallel()
	entry := func(text string) schema.SessionEntry {
		return schema.SessionEntry{Harness: schema.HarnessCodex, Role: schema.RoleUser, ContentPreview: &text}
	}
	stored := "# AGENTS.md instructions for the folder work: secret-instruction"
	input := ingest.PublicationInputBundle{
		Quality: &schema.QualityMetrics{TitleGenerated: &stored},
		Entries: []schema.SessionEntry{entry("# AGENTS.md instructions for /home/secret-name/work\n\n<INSTRUCTIONS>\nsecret-instruction one\n</INSTRUCTIONS>"), entry("tidy the desk")},
	}
	input.Metadata.ModelHarness, input.Metadata.Project.FilePath = schema.HarnessCodex, "/workspace"
	left, _ := loadedfiles.LeaveOut(input.Entries, loadedfiles.Keep{})
	if title := push.TitleWithoutFiles(input.Choices, input, left); title != "tidy the desk" {
		t.Errorf("the title is %q, want it made from the words of the person", title)
	}
}
