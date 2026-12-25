package push_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/retained_unknown_publication.yaml
var retainedPublicationYAML []byte

//go:embed testdata/retained_unknown_publication.manifest.yaml
var retainedPublicationManifest []byte

type retainedPublicationCase struct {
	Kind               string `yaml:"kind"`
	Namespace          string `yaml:"namespace"`
	ExpectedReason     string `yaml:"expectedReason"`
	Managed            bool   `yaml:"managed"`
	Earlier            bool   `yaml:"earlier"`
	Attached           bool   `yaml:"attached"`
	Name               string `yaml:"name"`
	Payload            string `yaml:"payload"`
	Pointer            string `yaml:"pointer"`
	Repeat             int    `yaml:"repeat"`
	Advertised         bool   `yaml:"advertised"`
	MissingCoordinates bool   `yaml:"missingCoordinates"`
	Duplicate          bool   `yaml:"duplicate"`
	WriteError         bool   `yaml:"writeError"`
}

func loadRetainedPublicationCases(t *testing.T) ([]retainedPublicationCase, []string) {
	t.Helper()
	var fixture struct {
		LeftOut []string                  `yaml:"leftOut"`
		Cases   []retainedPublicationCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(retainedPublicationYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(retainedPublicationManifest, "retained publication")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "retained publication"); err != nil {
		t.Fatal(err)
	}
	if len(fixture.LeftOut) == 0 {
		t.Fatal("the fixture names no text that must be left out")
	}
	return fixture.Cases, fixture.LeftOut
}

// requireLeftOut fails when any text of an unread part is in what is sent or
// shown for review.
func requireLeftOut(t *testing.T, where string, text []byte, leftOut []string) {
	t.Helper()
	for _, value := range leftOut {
		if bytes.Contains(text, []byte(value)) {
			t.Errorf("%s still holds %q from a part peasant can't read", where, value)
		}
	}
}

func TestRetainedUnknownPublication(t *testing.T) {
	t.Parallel()
	cases, leftOut := loadRetainedPublicationCases(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			if c.Managed {
				db = ppeOpenStore(t)
			}
			built := ppeBuild(t, publishedProvenanceEnvelopeCase{Name: c.Name, Harness: "claude-code", Path: "legacy", Entries: "plain", Stats: "zero"})
			entries := built.legacyEntries
			// The capture warning quotes the type name the part gave itself.
			built.meta.Diagnostics.Warnings = append(built.meta.Diagnostics.Warnings, schema.DiagnosticEntry{
				Location: "source line 2", ErrorType: string(ingest.ContentCaptureUnknownDataRetained), Message: "kept unread-marker-kind",
			})
			// A prior good capture must survive any evidence/write refusal.
			testutil.SeedReadyPublication(t, db, built.meta, entries)
			before, err := export.ExportSession(ctx, db, nil, string(ppeSessionID))
			if err != nil {
				t.Fatal(err)
			}
			payload := strings.ReplaceAll(c.Payload, "BODY", strings.Repeat("x", c.Repeat))
			position := ingest.UnknownSourcePosition{Line: 2, JSONPointer: c.Pointer}
			if !c.MissingCoordinates {
				position.Public = &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: 1, Position: 3}
			}
			kind, namespace := c.Kind, c.Namespace
			if kind == "" {
				kind = "unread-marker-kind"
			}
			if namespace == "" {
				namespace = "record"
			}
			record, err := ingest.NewRetainedUnknown(schema.HarnessClaudeCode, namespace, kind, position, json.RawMessage(payload))
			if err != nil {
				t.Fatal(err)
			}
			carrier, err := ingest.RetainedUnknownEntry(ppeSessionID, 1, record)
			if err != nil {
				t.Fatal(err)
			}
			if c.Attached {
				if err := ingest.AttachRetainedUnknown(&entries[0], []ingest.RetainedUnknown{record}); err != nil {
					t.Fatal(err)
				}
			} else {
				entries = append(entries, carrier)
			}
			if c.Duplicate {
				duplicate, err := ingest.RetainedUnknownEntry(ppeSessionID, 2, record)
				if err != nil {
					t.Fatal(err)
				}
				entries = append(entries, duplicate)
			}
			closing := "known closing text"
			entries = append(entries, schema.SessionEntry{SessionID: ppeSessionID, EntryIndex: len(entries), Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, ContentPreview: &closing})
			input, _, err := push.LoadPublicationInput(ctx, db, string(ppeSessionID))
			if err != nil {
				t.Fatal(err)
			}
			versions := testutil.HarvesterVersionsForSeed(t, schema.HarnessClaudeCode)
			capture := ingest.SessionContentCaptureWrite{Status: ingest.ContentCaptureIncomplete, FailureCode: ingest.ContentCaptureUnknownDataRetained, CaptureFormat: ingest.ContentCaptureFormatFull, SourceAuthority: ingest.ContentSourceNewIngest}
			wantRecords := 1
			var writeErr error
			if c.Managed {
				generation := built.generation
				entries[0].SourceEntryRef = ""
				entries[0].Provenance = nil
				generation.Generation.Main.Entries = entries
				generation.Generation.Metadata.Stats.TurnCount = 2
				if c.Earlier {
					priorRecord := record
					priorRecord.Position = ingest.UnknownSourcePosition{Line: 1, Public: &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: 0, Position: 0}}
					priorEntry, err := ingest.RetainedUnknownEntry(ppeSessionID, 0, priorRecord)
					if err != nil {
						t.Fatal(err)
					}
					generation.Generation.Earlier = []indexformat.EarlierPartition{{State: schema.EarlierHistoryUncertainMigrated, Content: indexformat.Partition{Entries: []schema.SessionEntry{priorEntry}}}}
					wantRecords++
				}
				if err := generation.Validate(); err != nil {
					t.Fatal(err)
				}
				_, writeErr = db.ActivateGeneration(ctx, store.GenerationActivation{Generation: generation, Blobs: built.blobs, IndexerVersion: versions.IndexerVersion, IndexedAtMs: 1, CaptureRevision: input.CaptureRevision, ContentCapture: capture})
			} else {
				written := db.IndexSessionEntryBatch(ctx, []ingest.SessionEntryWrite{{
					SessionID: ppeSessionID, Result: indexformat.V1{Entries: entries}, IndexVersion: versions.IndexVersion,
					IndexerVersion: versions.IndexerVersion, CaptureRevision: input.CaptureRevision, RequireFullContent: true,
					ContentCapture: capture,
				}})
				if len(written) != 1 {
					t.Fatalf("missing write result: %+v", written)
				}
				writeErr = written[0].Err
			}
			if (writeErr != nil) != c.WriteError {
				t.Fatalf("write error=%v, want refusal=%v", writeErr, c.WriteError)
			}
			detail, err := export.ExportSession(ctx, db, nil, string(ppeSessionID))
			if err != nil {
				t.Fatal(err)
			}
			if c.WriteError {
				old, _ := json.Marshal(before)
				current, _ := json.Marshal(detail)
				if !bytes.Equal(old, current) {
					t.Fatal("failed write changed prior export")
				}
				return
			}
			// The copy on this machine keeps every part.
			if detail.Diagnostics == nil || !detail.Diagnostics.Partial || len(detail.RetainedUnknown) != wantRecords || !strings.Contains(detail.RetainedUnknown[0].Payload, "unread-marker") {
				t.Fatalf("the local export lost a part peasant can't read: %+v", detail.RetainedUnknown)
			}
			if len(detail.Turns) != 2 || detail.Turns[1].Content != closing {
				t.Fatal("evidence invented a turn or lost known siblings")
			}
			opening := detail.Turns[0].Content
			engine, err := redact.NewRedactor(redact.Standard, []redact.UserPattern{{ID: "unknown-secret", Category: redact.CategorySecrets, Pattern: "custom-secret", Replacement: "[CUSTOM]"}}, redact.XDGPaths{})
			if err != nil {
				t.Fatal(err)
			}
			publisher := ppePublisher(publishedProvenanceEnvelopeCase{Advertisement: "graph"})
			selected, selectedDetail, err := push.LoadPublicationInput(ctx, db, string(ppeSessionID))
			if err != nil {
				t.Fatal(err)
			}
			if selected.UnreadParts != wantRecords {
				t.Fatalf("unread parts = %d, want %d", selected.UnreadParts, wantRecords)
			}
			if counted, err := push.CountUnreadParts(ctx, db, []string{string(ppeSessionID)}); err != nil || counted != wantRecords {
				t.Fatalf("the review counts %d unread parts (err=%v), want %d", counted, err, wantRecords)
			}
			content, err := push.BuildPublishTranscriptContent(selectedDetail, &selected.Metadata, selected.Entries, publisher.SchemaVersionResp.PushContractVersion, baseTestConfig().Push.Fields, selected.SessionOrigin, selected.UnreadParts)
			if err != nil {
				t.Fatal(err)
			}
			review, err := push.PublicationReviewText(content, engine)
			if err != nil {
				t.Fatal(err)
			}
			requireLeftOut(t, "the review", []byte(review), leftOut)
			metadata, err := json.Marshal(selected.Metadata)
			if err != nil {
				t.Fatal(err)
			}
			requireLeftOut(t, "the published metadata", metadata, leftOut)
			if !c.Advertised {
				var capabilities []schema.ContentCapability
				for _, capability := range schema.AllContentCapabilities {
					if capability != schema.ContentCapabilityRetainedUnknownV1 {
						capabilities = append(capabilities, capability)
					}
				}
				publisher.SchemaVersionResp.ContentCapabilities = capabilities
			}
			run := func(dryRun bool) push.SessionPushResult {
				t.Helper()
				pipeline, err := push.NewPipeline(db, publisher, baseCreds(), baseTestConfig(), nil, push.PipelineConfig{Force: true, DryRun: dryRun, Concurrency: 1, FilterSessionIDs: []string{string(ppeSessionID)}}, engine, &bytes.Buffer{})
				if err != nil {
					t.Fatal(err)
				}
				result, err := pipeline.Run(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Sessions) != 1 {
					t.Fatalf("one session gave %d results: %+v", len(result.Sessions), result)
				}
				return result.Sessions[0]
			}
			if !c.Advertised {
				refused := run(false)
				if len(publisher.Calls) != 0 || refused.Error == nil {
					t.Fatalf("receiver silently downgraded: %+v", refused)
				}
				if c.ExpectedReason == "" || !strings.Contains(refused.Error.Error(), c.ExpectedReason) || !strings.Contains(refused.Error.Error(), "retained_unknown_v1") {
					t.Fatal("refusal did not identify the missing retained evidence capability")
				}
				return
			}
			forecast := run(true)
			if len(publisher.Calls) != 0 || forecast.Error != nil || forecast.UnreadParts != wantRecords {
				t.Fatalf("the dry run names %d unread parts, want %d: %+v", forecast.UnreadParts, wantRecords, forecast)
			}
			// The second upload is an update of the session the first published.
			for upload := range 2 {
				sent := run(false)
				if len(publisher.Calls) != upload+1 || len(publisher.AuthoritativeCalls) != upload+1 || sent.Error != nil {
					t.Fatalf("upload %d failed: %+v", upload, sent)
				}
				if sent.UnreadParts != wantRecords {
					t.Fatalf("upload %d reports %d unread parts, want %d", upload, sent.UnreadParts, wantRecords)
				}
				request, err := json.Marshal(publisher.AuthoritativeCalls[upload])
				if err != nil {
					t.Fatal(err)
				}
				call := publisher.Calls[upload]
				requireLeftOut(t, "the uploaded transcript", call.TranscriptBody, leftOut)
				requireLeftOut(t, "the uploaded metadata", call.MetadataJSON, leftOut)
				requireLeftOut(t, "the publish request", request, leftOut)
				var envelope schema.TranscriptContent
				if err := json.Unmarshal(call.TranscriptBody, &envelope); err != nil {
					t.Fatal(err)
				}
				uploaded := envelope.SessionDetail
				if len(uploaded.Turns) != 2 || uploaded.Turns[0].Content != opening || uploaded.Turns[1].Content != closing {
					t.Fatalf("the readable turns changed: %+v", uploaded.Turns)
				}
				if c.Earlier && len(uploaded.EarlierHistory) != 1 {
					t.Fatal("the earlier history section was lost")
				}
				if uploaded.Diagnostics == nil || !uploaded.Diagnostics.Partial {
					t.Fatal("the uploaded transcript does not say it is partial")
				}
				if partial := publisher.AuthoritativeCalls[upload].Diagnostics.Partial; partial == nil || !*partial {
					t.Fatal("authoritative metadata lost partial mirror")
				}
			}
		})
	}
}
