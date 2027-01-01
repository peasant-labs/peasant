package push_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/claude_bookkeeping_publication.yaml
var claudeBookkeepingYAML []byte

// TestClaudeBookkeepingLinePublication harvests a subagent transcript with the
// real pipeline, stores it, and publishes it to a stand-in server.
func TestClaudeBookkeepingLinePublication(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Parent        []string `yaml:"parent"`
		Opening       string   `yaml:"opening"`
		Closing       string   `yaml:"closing"`
		Marker        string   `yaml:"marker"`
		Private       string   `yaml:"private"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Managed  bool   `yaml:"managed"`
			Line     string `yaml:"line"`
			Delivery string `yaml:"delivery"`
			Shown    int    `yaml:"shown"`
			Partial  bool   `yaml:"partial"`
			Turns    int    `yaml:"turns"`
			Uploaded int    `yaml:"uploaded"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(claudeBookkeepingYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	const parentID, agentID = "11111111-1111-4111-8111-111111111111", "agent-abc123"
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(c.Line, fixture.Marker) {
				t.Fatalf("the line lacks the marker %q", fixture.Marker)
			}
			lines := []string{fixture.Opening, c.Line, fixture.Closing}
			if c.Delivery != "" {
				lines = slices.Insert(lines, 2, c.Delivery)
			}
			root := t.TempDir()
			source, output := filepath.Join(root, "source"), filepath.Join(root, "output")
			for path, lines := range map[string][]string{
				filepath.Join(source, "-workspace", parentID+".jsonl"):                       fixture.Parent,
				filepath.Join(source, "-workspace", parentID, "subagents", agentID+".jsonl"): lines,
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			db := storetest.Open(t)
			if c.Managed {
				db = ppeOpenStore(t)
			}
			files := &ingest.OSFileSystem{}
			harvest, err := ingest.NewPipeline(files, testutil.NoGitResolver(), ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
				Sources: map[ingest.Harness]ingest.SourceConfig{
					ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(source)}},
				},
				OutputDir: ingest.ResolvedPath(output), Parallelism: 1,
			}, ingest.WithArenaSizeBytes(64<<20), ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
			if err != nil {
				t.Fatal(err)
			}
			harvested, err := harvest.Run(t.Context())
			if err != nil || harvested.Summary.New != 2 || harvested.Summary.Errors != 0 {
				t.Fatalf("harvest: error=%v result=%+v", err, harvested)
			}

			capture, found, err := db.GetSessionContentCapture(t.Context(), agentID)
			if err != nil || !found {
				t.Fatalf("stored capture: found=%t error=%v", found, err)
			}
			wantStatus, wantParts := ingest.ContentCaptureComplete, 0
			if c.Partial {
				wantStatus, wantParts = ingest.ContentCaptureIncomplete, 1
			}
			if capture.Status != wantStatus {
				t.Errorf("stored capture = %+v, want %s", capture, wantStatus)
			}
			if !savedTranscriptHolds(t, output, agentID, fixture.Marker) {
				t.Error("the saved transcript lost the line")
			}

			local, err := export.ExportSession(t.Context(), db, nil, agentID)
			if err != nil {
				t.Fatal(err)
			}
			shown, err := json.Marshal(local)
			if err != nil {
				t.Fatal(err)
			}
			requireLeftOut(t, "the session as it is shown on this computer", shown, []string{fixture.Private})
			if want := c.Partial || c.Shown > 0; want != bytes.Contains(shown, []byte(fixture.Marker)) {
				t.Errorf("the session as it is shown on this computer holds %q: %t, want %t", fixture.Marker, !want, want)
			}

			engine, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
			if err != nil {
				t.Fatal(err)
			}
			publisher := ppePublisher(publishedProvenanceEnvelopeCase{Advertisement: "graph"})
			pipeline, err := push.NewPipeline(db, publisher, baseCreds(), baseTestConfig(), nil, push.PipelineConfig{Force: true, Concurrency: 1, FilterSessionIDs: []string{agentID}}, engine, &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			published, err := pipeline.Run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(published.Sessions) != 1 || published.Sessions[0].Error != nil || len(publisher.Calls) != 1 || len(publisher.AuthoritativeCalls) != 1 {
				t.Fatalf("publish: %+v", published)
			}
			if parts := published.Sessions[0].UnreadParts; parts != wantParts {
				t.Errorf("the publish names %d unread parts, want %d", parts, wantParts)
			}
			if partial := publisher.AuthoritativeCalls[0].Diagnostics.Partial; (partial != nil && *partial) != c.Partial {
				t.Errorf("the published metadata says partial=%v, want %t", partial, c.Partial)
			}
			body := publisher.Calls[0].TranscriptBody
			var envelope schema.TranscriptContent
			if err := json.Unmarshal(body, &envelope); err != nil {
				t.Fatal(err)
			}
			detail := envelope.SessionDetail
			if (detail.Diagnostics != nil && detail.Diagnostics.Partial) != c.Partial {
				t.Errorf("the published transcript says %+v, want partial=%t", detail.Diagnostics, c.Partial)
			}
			turns := len(lines) - 1 + c.Turns
			if len(detail.Turns) != turns {
				t.Errorf("the published transcript has %d turns, want %d: %+v", len(detail.Turns), turns, detail.Turns)
			}
			request, err := json.Marshal(publisher.AuthoritativeCalls[0])
			if err != nil {
				t.Fatal(err)
			}
			// The bookkeeping lines alone have this time.
			at := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
			leftOut := []string{fixture.Private, at.Format(time.DateOnly), strconv.FormatInt(at.UnixMilli(), 10)}
			sent := c.Uploaded
			if c.Delivery != "" {
				sent = 1
			}
			requireCopies(t, "the uploaded transcript", body, fixture.Marker, c.Shown)
			requireCopies(t, "the uploaded metadata", publisher.Calls[0].MetadataJSON, fixture.Marker, sent)
			requireCopies(t, "the publish request", request, fixture.Marker, sent)
			requireLeftOut(t, "the uploaded transcript", body, leftOut)
			requireLeftOut(t, "the uploaded metadata", publisher.Calls[0].MetadataJSON, leftOut)
			requireLeftOut(t, "the publish request", request, leftOut)
			if warnings := publisher.AuthoritativeCalls[0].Diagnostics.Warnings; len(warnings) != 0 {
				t.Errorf("the published metadata warns about the line: %+v", warnings)
			}
		})
	}
}

func requireCopies(t *testing.T, where string, text []byte, value string, want int) {
	t.Helper()
	if copies := bytes.Count(text, []byte(value)); copies != want {
		t.Errorf("%s holds %q %d times, want %d", where, value, copies, want)
	}
}

// savedTranscriptHolds reports whether the session's saved transcript has text.
func savedTranscriptHolds(t *testing.T, output, sessionID, text string) bool {
	t.Helper()
	holds := false
	err := filepath.WalkDir(output, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasPrefix(entry.Name(), sessionID+"--transcript") {
			return err
		}
		data, err := os.ReadFile(path)
		holds = holds || bytes.Contains(data, []byte(text))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return holds
}
