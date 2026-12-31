package push_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/testutil/testimage"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	regexp "github.com/wasilibs/go-re2"
)

//go:embed testdata/image_metadata.yaml
var imageMetadataYAML []byte

type imageMetadataCase struct {
	Name    string         `yaml:"name"`
	Harness schema.Harness `yaml:"harness"`
	Field   string         `yaml:"field"`
	Text    string         `yaml:"text"`
	// Before is what a tool prints in front of each line of the image. Without
	// it the image is one line.
	Before string `yaml:"before"`
}

func (c imageMetadataCase) with(picture []byte) string {
	encoded := base64.StdEncoding.EncodeToString(picture)
	if c.Before != "" {
		var lines strings.Builder
		for line := range slices.Chunk([]byte(encoded), 76) {
			lines.WriteString(c.Before + string(line) + "\n")
		}
		encoded = lines.String()
	}
	return strings.NewReplacer("IMAGE", encoded, "MEDIA", testimage.JPEG.MediaType()).Replace(c.Text)
}

// publishText publishes one session whose entry holds text and returns the
// two documents Village receives.
func (c imageMetadataCase) publish(t *testing.T, text string) map[string]string {
	t.Helper()
	fs := testutil.NewMemFS()
	id := testutil.TestSessionUUID
	seedMemFS(t, fs, testutil.TestHostSlug, id, defaults.HarnessClaudeCode)
	said := "done"
	callID := "call-1"
	reply := schema.SessionEntry{SessionID: schema.SessionID(id), EntryIndex: 1, Role: schema.RoleAssistant, ContentPreview: &said,
		Harness: c.Harness, EntryType: schema.EntryTypeText}
	parent, tool, input, kind := 1, "Read", `{"file_path":"photo"}`, schema.ToolCallKindRead
	call := schema.SessionEntry{SessionID: schema.SessionID(id), EntryIndex: 2, Role: schema.RoleAssistant, Depth: 1, ParentIndex: &parent,
		Harness: c.Harness, EntryType: schema.EntryTypeToolUse, HasToolUse: true, ToolNamesCSV: &tool, ToolKind: &kind, ToolCallID: &callID, ToolInput: &input}
	entry := schema.SessionEntry{SessionID: schema.SessionID(id), EntryIndex: 3, Role: schema.RoleTool, Depth: 1, ParentIndex: &parent,
		Harness: c.Harness, EntryType: schema.EntryTypeToolResult, ToolCallID: &callID}
	switch c.Field {
	case "toolOutput":
		entry.ToolOutput = &text
	case "toolInput":
		call.ToolInput, entry.ToolOutput = &text, &said
	case "contentPreview":
		reply.ContentPreview, entry.ToolOutput = &text, &said
	case "extra":
		entry.ToolOutput, entry.Extra = &said, &text
	default:
		t.Fatalf("unknown field %q", c.Field)
	}
	store := &testutil.StubPushStore{
		Sessions: []ingest.PushSessionRow{makeSession(id, testutil.TestHostSlug, string(defaults.HarnessClaudeCode), nil)},
		Entries:  map[ingest.SessionID][]schema.SessionEntry{ingest.SessionID(id): {reply, call, entry}},
	}
	publisher := &testutil.StubPublisher{StatusCode: 201}
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	testutil.SeedPublicationInputs(store, fs, baseTestConfig().Output.BasePath)
	pipeline, err := push.NewPipeline(store, publisher, baseCreds(), baseTestConfig(), fs, push.PipelineConfig{}, redactor, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(context.Background())
	if err != nil || len(publisher.Calls) != 1 {
		t.Fatalf("publish: %v, %d calls, %+v (%s)", err, len(publisher.Calls), result, stderr.String())
	}
	return publishedParts(publisher.Calls[0])
}

var base64Run = regexp.MustCompile(`[A-Za-z0-9+/]{64,}`)

// TestPipeline_PublishedImagesHaveNoMetadata publishes a photo the way each
// agent stores it and reads what was sent.
func TestPipeline_PublishedImagesHaveNoMetadata(t *testing.T) {
	t.Parallel()
	var doc struct {
		RequiredNames []string            `yaml:"requiredNames"`
		Cases         []imageMetadataCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(imageMetadataYAML, &doc); err != nil {
		t.Fatal(err)
	}
	build := func(details ...testimage.Detail) []byte {
		picture, err := testimage.Build(testimage.Picture{Format: testimage.JPEG, Details: details})
		if err != nil {
			t.Fatal(err)
		}
		return picture
	}
	photo := build(testimage.Place, testimage.Camera, testimage.Author, testimage.Thumbnail, testimage.Trailing)
	plain := build()
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			sent := map[string]int{}
			for name, part := range c.publish(t, c.with(photo)) {
				for _, run := range base64Run.FindAllString(part, -1) {
					decoded, _ := base64.RawStdEncoding.DecodeString(run[:len(run)/4*4])
					for _, mark := range testimage.Marks() {
						if bytes.Contains(decoded, []byte(mark)) {
							t.Errorf("the %s part publishes an image with %q in it", name, mark)
						}
					}
				}
				sent[name] = strings.Count(part, base64.StdEncoding.EncodeToString(plain))
			}
			// Only the readable parts of an entry are drawn from; its Extra
			// travels beside them.
			if sent["MetadataJSON"] == 0 || sent["TranscriptBody"] == 0 && c.Field != "extra" {
				t.Errorf("the picture itself was not published: %v", sent)
			}
			if c.Before != "" {
				return // the picture without metadata stays in its lines
			}
			for name, part := range c.publish(t, c.with(plain)) {
				if got := strings.Count(part, base64.StdEncoding.EncodeToString(plain)); got != sent[name] {
					t.Errorf("the %s part holds a picture without metadata %d times, want %d", name, got, sent[name])
				}
			}
		})
	}
}

// TestRedactEntries_PiMetadataImagesAreCleaned covers the one agent whose
// entries carry a typed document beside their text. Its image blocks are left
// out already; an image in any other text of the document is cleaned.
func TestRedactEntries_PiMetadataImagesAreCleaned(t *testing.T) {
	t.Parallel()
	photo, err := testimage.Build(testimage.Picture{Format: testimage.JPEG, Details: []testimage.Detail{testimage.Place}})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := testimage.Build(testimage.Picture{Format: testimage.JPEG})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := piOutboundEntries(`{"details":"data:image/jpeg;base64,` + base64.StdEncoding.EncodeToString(photo) + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	const carrier = 2
	stored := *entries[carrier].Extra
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	redacted, err := push.RedactEntries(redactor, entries)
	if err != nil {
		t.Fatal(err)
	}
	if got := *redacted[carrier].Extra; !strings.Contains(got, base64.StdEncoding.EncodeToString(plain)) {
		t.Errorf("the picture is not the one without its place:\n%.400s", got)
	}
	if *entries[carrier].Extra != stored {
		t.Error("the stored entry changed")
	}
}
