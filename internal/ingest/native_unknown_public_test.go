package ingest_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/ingest/testfixture"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/native_unknown_public.yaml
var nativeUnknownPublicYAML []byte

type legacyFixtureSource string

const (
	legacyFixtureFileTree legacyFixtureSource = "file-tree"
	legacyFixtureSQLite   legacyFixtureSource = "sqlite"
)

type nativeUnknownPublicCase struct {
	Payload          string              `yaml:"payload"`
	Expected         string              `yaml:"expected"`
	Corrupt          string              `yaml:"corrupt"`
	Kind             string              `yaml:"kind"`
	KnownTexts       []string            `yaml:"known_texts"`
	KnownRole        schema.Role         `yaml:"known_role"`
	RetainedFallback bool                `yaml:"retained_fallback"`
	Unaccounted      bool                `yaml:"unaccounted"`
	Legacy           legacyFixtureSource `yaml:"legacy"`
	Message          string              `yaml:"message"`
	CopyBoundary     *int64              `yaml:"copy_boundary"`
	Inherited        bool                `yaml:"inherited"`
	Forbidden        []string            `yaml:"forbidden"`
	Name             string              `yaml:"name"`
	Harness          ingest.Harness      `yaml:"harness"`
	Native           bool                `yaml:"native"`
	OpaqueOnly       bool                `yaml:"opaque_only"`
	Framing          bool                `yaml:"framing"`
	Source           string              `yaml:"source"`
	Rows             []ocProvRow         `yaml:"rows"`
	Namespace        string              `yaml:"namespace"`
	RecordIndices    []int64             `yaml:"record_indices"`
	Positions        []int64             `yaml:"positions"`
	Pointers         []string            `yaml:"pointers"`
}

type nativeUnknownPublicDocument struct {
	NoModelReason           string                    `yaml:"no_model_reason"`
	MissingCapabilityReason string                    `yaml:"missing_capability_reason"`
	Corrupt                 map[ingest.Harness]string `yaml:"corrupt"`
	Required                []string                  `yaml:"required_names"`
	Payload                 string                    `yaml:"payload"`
	Expected                string                    `yaml:"expected"`
	Cases                   []nativeUnknownPublicCase `yaml:"cases"`
}

func loadNativeUnknownPublic(t *testing.T) nativeUnknownPublicDocument {
	t.Helper()
	var doc nativeUnknownPublicDocument
	if err := testutil.DecodeFixtureYAML(nativeUnknownPublicYAML, &doc); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	var actualNames []string
	for _, c := range doc.Cases {
		nameMissing := c.Name == ""
		nameRepeated := names[c.Name]
		noPositions := len(c.Positions) == 0
		recordIndicesMismatch := len(c.Positions) != len(c.RecordIndices)
		pointerCountMismatch := len(c.Positions) != len(c.Pointers)
		invalidName := nameMissing || nameRepeated
		invalidCoordinates := noPositions || recordIndicesMismatch || pointerCountMismatch
		invalidFixture := invalidName || invalidCoordinates
		if invalidFixture {
			t.Fatalf("invalid fixture %q", c.Name)
		}
		names[c.Name] = true
		actualNames = append(actualNames, c.Name)
	}
	if err := testutil.RequireFixtureNames("native unknown public", "case", doc.Required, names); err != nil {
		t.Fatal(err)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: doc.Required}, actualNames, "native unknown public"); err != nil {
		t.Fatal(err)
	}
	return doc
}

// nativeUnknownFailingStore drops one captured blob from the envelope at both
// store seams, so the parallel preparation and the serial activation see the
// same faulty candidate. The preparation error is recorded for assertions.
type nativeUnknownFailingStore struct {
	*unknownFailingStore
	stageMu   sync.Mutex
	stageErrs []error
}

func dropFirstBlob(activation ingest.GenerationActivation) ingest.GenerationActivation {
	activation.Blobs = maps.Clone(activation.Blobs)
	delete(activation.Blobs, activation.Generation.Generation.Content[0].Ref)
	return activation
}

func (s *nativeUnknownFailingStore) StageGenerationCandidate(ctx context.Context, activation ingest.GenerationActivation) (ingest.GenerationStaged, error) {
	if !s.fail {
		return s.Store.StageGenerationCandidate(ctx, activation)
	}
	// Exercise the real artifact preparation's missing-blob failure, not a
	// prepared success result or a fabricated accounting diagnostic.
	staged, err := s.Store.StageGenerationCandidate(ctx, dropFirstBlob(activation))
	s.stageMu.Lock()
	s.stageErrs = append(s.stageErrs, err)
	s.stageMu.Unlock()
	return staged, err
}

func (s *nativeUnknownFailingStore) ActivateStagedGenerationCandidate(ctx context.Context, activation ingest.GenerationActivation, staged ingest.GenerationStaged) (ingest.ActivationOutcome, error) {
	if s.fail {
		activation = dropFirstBlob(activation)
	}
	return s.Store.ActivateStagedGenerationCandidate(ctx, activation, staged)
}

func (s *nativeUnknownFailingStore) ActivateGenerationCandidate(ctx context.Context, activation ingest.GenerationActivation) (ingest.ActivationOutcome, error) {
	if s.fail {
		activation = dropFirstBlob(activation)
	}
	return s.Store.ActivateGenerationCandidate(ctx, activation)
}

func (s *nativeUnknownFailingStore) StageGenerationCandidates(ctx context.Context, activations []ingest.GenerationActivation) ([]ingest.GenerationStaged, []error) {
	if s.fail {
		activations = append([]ingest.GenerationActivation(nil), activations...)
		for i := range activations {
			activations[i] = dropFirstBlob(activations[i])
		}
	}
	staged, errs := s.Store.StageGenerationCandidates(ctx, activations)
	if s.fail {
		s.stageMu.Lock()
		s.stageErrs = append(s.stageErrs, errs...)
		s.stageMu.Unlock()
	}
	return staged, errs
}

func (s *nativeUnknownFailingStore) ActivateStagedGenerationCandidates(ctx context.Context, activations []ingest.GenerationActivation, staged []ingest.GenerationStaged) []ingest.NativeActivationResult {
	if s.fail {
		activations = append([]ingest.GenerationActivation(nil), activations...)
		for i := range activations {
			activations[i] = dropFirstBlob(activations[i])
		}
	}
	return s.Store.ActivateStagedGenerationCandidates(ctx, activations, staged)
}

var (
	_ ingest.GenerationBatchStager       = (*nativeUnknownFailingStore)(nil)
	_ ingest.GenerationBatchActivator    = (*nativeUnknownFailingStore)(nil)
	_ ingest.GenerationActivator         = (*nativeUnknownFailingStore)(nil)
	_ ingest.GenerationStager            = (*nativeUnknownFailingStore)(nil)
	_ ingest.GenerationPreparedActivator = (*nativeUnknownFailingStore)(nil)
)

func TestNativeUnknownSourceToPublication(t *testing.T) {
	t.Parallel()
	doc := loadNativeUnknownPublic(t)
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			dir := t.TempDir()
			fs := &ingest.OSFileSystem{}
			// Replace the secret marker first so padding substitution cannot alter it.
			payloadTemplate, expectedTemplate := doc.Payload, doc.Expected
			if c.Payload != "" {
				payloadTemplate = c.Payload
			}
			if c.Expected != "" {
				expectedTemplate = c.Expected
			}
			corrupt := doc.Corrupt[c.Harness]
			if c.Corrupt != "" {
				corrupt = c.Corrupt
			}
			payload := strings.ReplaceAll(strings.ReplaceAll(payloadTemplate, "SECRET_BODY", strings.Repeat("A", 36)), "BODY", strings.Repeat("synthetic-", 1024))
			expected := strings.ReplaceAll(expectedTemplate, "BODY", strings.Repeat("synthetic-", 1024))
			// Raw-at-rest + redact-at-egress: stored index Extra
			// byte-equals the raw source (asserted below); export emits the
			// baseline-redacted form and an upload leaves the part out.
			stored := payload
			sid := schema.SessionID(testutil.TestSessionUUID)
			var path ingest.ResolvedPath
			var damageSource func()
			adapters := map[ingest.Harness]ingest.AdapterFactory{}
			if c.Harness == ingest.HarnessCodex {
				path = ingest.ResolvedPath(filepath.Join(dir, string(sid)+".jsonl"))
				source := strings.ReplaceAll(strings.ReplaceAll(c.Source, "SESSION_ID", string(sid)), "UNKNOWN", payload)
				if c.CopyBoundary != nil {
					fields := fmt.Sprintf(`"history_mode":"legacy","subagent_history_start_ordinal":%d`, *c.CopyBoundary)
					if c.Inherited {
						fields += `,"forked_from_id":"11111111-1111-4111-8111-111111111111"`
					}
					source = strings.Replace(source, `"history_mode":"legacy"`, fields, 1)
				}
				if err := os.WriteFile(path.String(), []byte(source), 0600); err != nil {
					t.Fatal(err)
				}
				damageSource = func() {
					if err := os.WriteFile(path.String(), []byte(source+corrupt+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				session := ingest.DiscoveredSession{SessionID: sid, Harness: c.Harness, SourcePath: path, SourceFormat: ingest.SourceFormatJSONL, CWD: "/workspace", ModTime: time.Now().Add(-time.Hour)}
				adapters[c.Harness] = func(fs ingest.FileSystem, git ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
					return &fixedUnknownDiscovery{SourceAdapter: ingest.NewCodexAdapter(fs, git, s), session: session}
				}
			} else if c.Legacy != "" {
				sid = "ses_nativeUnknownPublic"
				path = setupLegacyUnknownPublic(t, c, dir, sid, payload)
				adapters[c.Harness] = func(fs ingest.FileSystem, git ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
					return newTestOpenCodeAdapter(fs, git, s)
				}
			} else {
				sid = "ses_nativeUnknownPublic"
				source := testfixture.MaterializeByName(t, "native-current-rows")
				rows := append([]ocProvRow(nil), c.Rows...)
				for i := range rows {
					rows[i].Data = strings.ReplaceAll(rows[i].Data, "UNKNOWN", payload)
				}
				seedOpenCodeProvenanceCase(t, source, ocProvCase{Scope: ocProvScope{SessionID: string(sid), ParentNullProven: true}, Rows: rows})
				damageSource = func() {
					connection, err := sqlite.OpenConn(source.Path, sqlite.OpenReadWrite)
					if err != nil {
						t.Fatal(err)
					}
					defer connection.Close()
					if err := sqlitex.Execute(connection, "UPDATE session_message SET type='user',data=?,time_updated=time_updated+1000000,seq=seq+1000000 WHERE id=?", &sqlitex.ExecOptions{Args: []any{doc.Corrupt[c.Harness], rows[0].ID}}); err != nil {
						t.Fatal(err)
					}
					if err := sqlitex.Execute(connection, "UPDATE session SET time_updated=time_updated+1000000 WHERE id=?", &sqlitex.ExecOptions{Args: []any{string(sid)}}); err != nil {
						t.Fatal(err)
					}
				}
				path = ingest.ResolvedPath(filepath.Dir(source.Path))
				adapters[c.Harness] = func(fs ingest.FileSystem, git ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
					return newTestOpenCodeAdapter(fs, git, s)
				}
			}
			dbPath := storetest.CopyGoldenDB(t)
			root := filepath.Join(dir, "artifacts")
			open := func() *store.Store {
				var options []store.OpenOption
				if c.Native {
					artifacts, err := store.NewOSGenerationArtifactStore(root)
					if err != nil {
						t.Fatal(err)
					}
					locks, err := store.NewFileSessionLocker(root)
					if err != nil {
						t.Fatal(err)
					}
					options = append(options, store.WithIndexFormats(store.V2IndexFormat()), store.WithGenerationArtifacts(artifacts, locks))
				}
				db, err := store.Open(dbPath, options...)
				if err != nil {
					t.Fatal(err)
				}
				return db
			}
			db := open()
			defer func() { _ = db.Close() }()
			writer := &nativeUnknownFailingStore{unknownFailingStore: &unknownFailingStore{Store: db}}
			cfg := makePipelineConfig(filepath.Join(dir, "managed"))
			cfg.Force = true
			cfg.Sources = map[ingest.Harness]ingest.SourceConfig{c.Harness: {Enabled: true, Paths: []ingest.ResolvedPath{path}}}
			cfg.AllowedSessionIDs = map[ingest.SessionID]bool{sid: true}
			run := func() *ingest.PipelineResult {
				p, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, cfg, ingest.WithStore(writer), ingest.WithMetricsStore(writer), ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})))
				if err != nil {
					t.Fatal(err)
				}
				result, err := p.Run(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			result := run()
			if result.Summary.Indexed != 1 {
				t.Fatalf("ordinary harvest did not index: %+v logs=%+v", result.Summary, result.IndexLog)
			}
			capture, found, err := db.GetSessionContentCapture(t.Context(), sid)
			if c.Unaccounted {
				captureUnavailable := err != nil || !found
				wrongFailureCode := capture.FailureCode != ingest.ContentCaptureSourceRecordsOmitted
				wrongFormat := capture.CaptureFormat != ingest.ContentCaptureFormatPreviewOnly
				if captureUnavailable || wrongFailureCode || wrongFormat {
					t.Fatalf("unaccounted omission falsely certified: %+v %v", capture, err)
				}
				if _, err := export.ExportSession(t.Context(), db, fs, string(sid)); err == nil {
					t.Fatal("unaccounted omission exported as full content")
				}
				return
			}
			captureUnavailable := err != nil || !found
			notIncomplete := capture.Status != ingest.ContentCaptureIncomplete
			wrongFailureCode := capture.FailureCode != ingest.ContentCaptureUnknownDataRetained
			wrongFormat := capture.CaptureFormat != ingest.ContentCaptureFormatFull
			invalidCapture := captureUnavailable || notIncomplete ||
				wrongFailureCode || wrongFormat
			if invalidCapture {
				t.Fatalf("unaccounted native status: %+v %v", capture, err)
			}
			counts := result.Summary.RetainedUnknownKinds
			if len(counts) != 1 {
				t.Fatalf("successful occurrence/session accounting: %+v", counts)
			}
			count := counts[0]
			namespaceMismatch := count.Namespace != c.Namespace
			occurrencesMismatch := count.Occurrences != len(c.Positions)
			sessionCountMismatch := count.Sessions != 1
			if namespaceMismatch || occurrencesMismatch || sessionCountMismatch {
				t.Fatalf("successful occurrence/session accounting: %+v", counts)
			}
			if len(c.KnownTexts) > 0 {
				err := db.WithSessionSnapshot(t.Context(), sid, func(snapshot indexformat.ReadSnapshot) error {
					entries := append([]schema.SessionEntry(nil), snapshot.Main.Entries...)
					for _, section := range snapshot.Earlier {
						entries = append(entries, section.Content.Entries...)
					}
					seen := 0
					for _, entry := range entries {
						records, err := ingest.RetainedUnknownOf(entry)
						if err != nil {
							return err
						}
						for _, record := range records {
							seen++
							if string(record.Payload) != stored {
								t.Fatal("first activated capture changed the independent lexical payload")
							}
						}
					}
					if seen != len(c.Positions) {
						t.Fatal("first activated capture lost an opaque occurrence")
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db = open()
			writer.Store = db
			detail, err := export.ExportSession(t.Context(), db, fs, string(sid))
			if err != nil {
				t.Fatal(err)
			}
			if c.Framing {
				expected = " " + expected + " "
			}
			// Raw-at-rest: stored bytes stay raw (asserted above); export emits
			// the baseline-redacted egress form via the standard engine.
			checkNativeUnknownPublic(t, c, expected, detail)
			engine, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
			if err != nil {
				t.Fatal(err)
			}
			publisher := &testutil.StubPublisher{SchemaVersionResp: &schema.SchemaVersionResponse{MinPushContractVersion: "0.0.1", PushContractVersion: defaults.PublishSchemaVersion, ContentCapabilities: schema.AllContentCapabilities}}
			pushConfig := &config.Config{Output: config.OutputConfig{BasePath: cfg.OutputDir.String()}, Push: config.PushConfig{Method: config.PushMethodAll, Visibility: config.VisibilityPrivate}}
			credentials := &auth.Credentials{APIKey: "synthetic", KeyID: "synthetic", UserID: "synthetic", Username: "synthetic", VillageURL: "https://village.example.test"}
			publish := func() *push.PushResult {
				p, err := push.NewPipeline(db, publisher, credentials, pushConfig, nil, push.PipelineConfig{Force: true, Concurrency: 1, FilterSessionIDs: []string{string(sid)}}, engine, &bytes.Buffer{})
				if err != nil {
					t.Fatal(err)
				}
				result, err := p.Run(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			published := publish()
			if c.OpaqueOnly {
				if len(publisher.Calls) != 0 || published.Errors == 0 {
					t.Fatalf("publication invented a model: %+v", published)
				}
				failure := nativePublicationFailure(t, published, sid)
				if !errors.Is(failure, push.ErrNoModel) || doc.NoModelReason == "" || !strings.Contains(failure.Error(), doc.NoModelReason) {
					t.Fatalf("publication refused for the wrong prerequisite: %v", failure)
				}
				if detail.Model != "" {
					t.Fatal("opaque-only export invented model evidence")
				}
			} else {
				if len(publisher.Calls) != 1 || published.Errors != 0 {
					t.Fatalf("production push failed: %+v calls=%d", published, len(publisher.Calls))
				}
				var envelope schema.TranscriptContent
				if err := json.Unmarshal(publisher.Calls[0].TranscriptBody, &envelope); err != nil {
					t.Fatal(err)
				}
				// The publication leaves out every part peasant can't read.
				readable := c
				readable.Positions = nil
				checkNativeUnknownPublic(t, readable, expected, envelope.SessionDetail)
				if len(publisher.AuthoritativeCalls) != 1 || publisher.AuthoritativeCalls[0].Diagnostics.Partial == nil || !*publisher.AuthoritativeCalls[0].Diagnostics.Partial {
					t.Fatal("authoritative partial mirror lost")
				}
				publisher.Calls = nil
				publisher.AuthoritativeCalls = nil
				publisher.SchemaVersionResp.ContentCapabilities = slices.DeleteFunc(append([]schema.ContentCapability(nil), schema.AllContentCapabilities...), func(capability schema.ContentCapability) bool {
					return capability == schema.ContentCapabilityRetainedUnknownV1
				})
				refused := publish()
				if len(publisher.Calls) != 0 || refused.Errors == 0 {
					t.Fatal("receiver without retention capability received a stripped upload")
				}
				failure := nativePublicationFailure(t, refused, sid)
				reasonMissing := doc.MissingCapabilityReason == ""
				reasonNotNamed := !strings.Contains(failure.Error(), doc.MissingCapabilityReason)
				if reasonMissing || reasonNotNamed {
					t.Fatalf("publication did not refuse the exact missing retention capability: %v", failure)
				}
				capabilityRequired := slices.Contains(refused.Sessions[0].RequiredCapabilities, schema.ContentCapabilityRetainedUnknownV1)
				authoritativeRetained := len(publisher.AuthoritativeCalls) != 0
				if !capabilityRequired || authoritativeRetained {
					t.Fatalf("publication did not refuse the exact missing retention capability: %v", failure)
				}
			}
			priorExport, err := export.ExportSession(t.Context(), db, fs, string(sid))
			if err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(priorExport)
			priorCapture, _, err := db.GetSessionContentCapture(t.Context(), sid)
			if err != nil {
				t.Fatal(err)
			}
			priorState, err := db.ReadIndexState(t.Context(), sid)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Reindex = true
			writer.fail = true
			failed := run()
			if failed.Summary.Indexed != 0 || len(failed.Summary.RetainedUnknownKinds) != 0 {
				t.Fatalf("failed evidence write certified counts: %+v", failed.Summary)
			}
			after, err := export.ExportSession(t.Context(), db, fs, string(sid))
			if err != nil {
				t.Fatal(err)
			}
			afterBytes, _ := json.Marshal(after)
			if !bytes.Equal(before, afterBytes) {
				t.Fatal("failed write replaced prior export")
			}
			if c.Native {
				writer.stageMu.Lock()
				stageErrs := slices.Clone(writer.stageErrs)
				writer.stageMu.Unlock()
				if len(stageErrs) == 0 {
					t.Fatal("the faulty candidate was never prepared")
				}
				for _, err := range stageErrs {
					if err == nil || !strings.Contains(err.Error(), "names no emitted entry and carries no staged bytes") {
						t.Fatalf("preparation did not refuse the missing blob: %v", err)
					}
				}
				// A refused candidate stages no generation row and records
				// no intent, so there is nothing to recover: the export
				// below proves the prior authority is untouched.
				recoveredExport, err := export.ExportSession(t.Context(), db, fs, string(sid))
				if err != nil {
					t.Fatal(err)
				}
				recoveredBytes, _ := json.Marshal(recoveredExport)
				if !bytes.Equal(before, recoveredBytes) {
					t.Fatal("recovery after the refused candidate replaced prior export")
				}
			}
			if damageSource != nil {
				writer.fail = false
				cfg.Reindex = false
				damageSource()
				damaged := run()
				if c.RetainedFallback {
					refused := false
					for _, diagnostic := range damaged.Diagnostics {
						if diagnostic.ErrorType == ingest.OutcomeReasonAdapterRefreshUnavailable.Code() && strings.Contains(diagnostic.Message, "cannot unmarshal number") {
							refused = true
						}
					}
					if !refused || damaged.Summary.Indexed != 1 {
						t.Fatalf("native corruption was not refused before retained recovery: %+v", damaged.Diagnostics)
					}
				} else if damaged.Summary.Indexed != 0 || len(damaged.Summary.RetainedUnknownKinds) != 0 {
					t.Fatalf("corrupt known source certified: %+v logs=%+v diagnostics=%+v", damaged.Summary, damaged.IndexLog, damaged.Diagnostics)
				}
				preserved, err := export.ExportSession(t.Context(), db, fs, string(sid))
				if err != nil {
					t.Fatal(err)
				}
				preservedBytes, _ := json.Marshal(preserved)
				if !bytes.Equal(before, preservedBytes) {
					t.Fatal("corrupt known source replaced prior export")
				}
				if c.Corrupt != "" {
					capture, _, err := db.GetSessionContentCapture(t.Context(), sid)
					if err != nil {
						t.Fatal(err)
					}
					state, err := db.ReadIndexState(t.Context(), sid)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(capture, priorCapture) {
						t.Fatal("malformed delivery replaced the last-good certificate")
					}
					if state == nil || priorState == nil {
						t.Fatal("last-good producer state disappeared")
					}
					if state.IndexerVersion != priorState.IndexerVersion ||
						!reflect.DeepEqual(state.IndexVersion, priorState.IndexVersion) ||
						!reflect.DeepEqual(state.IndexedAt, priorState.IndexedAt) {
						t.Fatal("malformed delivery changed last-good producer stamps")
					}
				}
			}
		})
	}
}

func nativePublicationFailure(t *testing.T, result *push.PushResult, sid schema.SessionID) error {
	t.Helper()
	if result == nil || result.Errors != 1 || len(result.Sessions) != 1 {
		t.Fatalf("expected one source-specific publication failure: %+v", result)
	}
	session := result.Sessions[0]
	sessionIDMismatch := session.SessionID != string(sid)
	statusMismatch := session.Status != push.PushStatusError
	errorMissing := session.Error == nil
	if sessionIDMismatch || statusMismatch || errorMissing {
		t.Fatalf("expected one source-specific publication failure: %+v", result)
	}
	return result.Sessions[0].Error
}

func checkNativeUnknownPublic(t *testing.T, c nativeUnknownPublicCase, expected string, detail *schema.SessionDetailPayload) {
	t.Helper()
	if detail == nil || detail.Diagnostics == nil {
		t.Fatalf("public opaque evidence missing: %+v", detail)
	}
	notPartial := !detail.Diagnostics.Partial
	retainedCountMismatch := len(detail.RetainedUnknown) != len(c.Positions)
	if notPartial || retainedCountMismatch {
		t.Fatalf("public opaque evidence missing: %+v", detail)
	}
	source := ""
	kind := c.Kind
	if kind == "" {
		kind = "future"
	}
	for i, record := range detail.RetainedUnknown {
		namespaceMismatch := record.Namespace != c.Namespace
		kindMismatch := record.Kind != kind
		recordIndexMismatch := record.RecordIndex != c.RecordIndices[i]
		positionMismatch := record.Position != c.Positions[i]
		pointerMismatch := record.Pointer != c.Pointers[i]
		payloadMismatch := record.Payload != expected
		invalidKind := namespaceMismatch || kindMismatch
		invalidCoordinates := recordIndexMismatch || positionMismatch || pointerMismatch
		invalidRecord := invalidKind || invalidCoordinates || payloadMismatch
		if invalidRecord {
			t.Fatalf("public evidence differs: namespace=%s record=%d position=%d pointer=%s payload=%.200s", record.Namespace, record.RecordIndex, record.Position, record.Pointer, record.Payload)
		}
		if source != "" && source != record.SourceRef {
			t.Fatal("one physical stream split per occurrence")
		}
		source = record.SourceRef
	}
	if c.OpaqueOnly && len(detail.Turns) != 0 {
		t.Fatal("opaque-only capture fabricated turns")
	}
	if c.CopyBoundary != nil && !c.Inherited && len(detail.EarlierHistory) == 0 {
		t.Fatal("uncertain earlier history disappeared")
	}
	closing := c.OpaqueOnly
	turns := append([]schema.TurnDetail(nil), detail.Turns...)
	for _, section := range detail.EarlierHistory {
		turns = append(turns, section.Turns...)
	}
	for _, text := range c.KnownTexts {
		found := false
		for _, turn := range turns {
			if strings.Contains(turn.Content, text) && turn.Role == c.KnownRole {
				found = true
			}
		}
		if !found {
			t.Fatalf("known %s sibling %q disappeared or changed role", c.KnownRole, text)
		}
	}
	for _, turn := range turns {
		for _, call := range turn.ToolCalls {
			if strings.Contains(call.Result, "closing") {
				closing = true
			}
			if strings.Contains(call.Result, "synthetic-synthetic-") {
				t.Fatal("opaque tool output displayed")
			}
		}
		if strings.Contains(turn.Content, "closing") {
			closing = true
		}
		for _, forbidden := range c.Forbidden {
			if strings.Contains(turn.Content, forbidden) {
				t.Fatal("excluded history reappeared")
			}
		}
		if strings.Contains(turn.Content, "synthetic-synthetic-") {
			t.Fatal("opaque payload displayed")
		}
	}
	if !closing {
		t.Fatal("known closing sibling disappeared")
	}
}

func setupLegacyUnknownPublic(t *testing.T, c nativeUnknownPublicCase, dir string, sid schema.SessionID, payload string) ingest.ResolvedPath {
	t.Helper()
	const messageID = "msg_legacy_public"
	if c.Legacy == legacyFixtureFileTree {
		write := func(relative, data string) {
			path := filepath.Join(dir, "provider", "storage", relative)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join("session", "project", string(sid)+".json"), fmt.Sprintf(`{"id":%q,"directory":"/workspace","projectID":"project","version":"1","time":{"created":1,"updated":4}}`, sid))
		write(filepath.Join("message", string(sid), messageID+".json"), c.Message)
		for _, row := range c.Rows {
			write(filepath.Join("part", messageID, row.ID+".json"), strings.ReplaceAll(row.Data, "UNKNOWN", payload))
		}
		return ingest.ResolvedPath(filepath.Join(dir, "provider"))
	}
	if c.Legacy != legacyFixtureSQLite {
		t.Fatalf("unknown legacy source %q", c.Legacy)
	}
	source := testfixture.MaterializeByName(t, "legacy-message-part")
	connection, err := sqlite.OpenConn(source.Path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	exec := func(query string, args ...any) {
		if err := sqlitex.Execute(connection, query, &sqlitex.ExecOptions{Args: args}); err != nil {
			t.Fatal(err)
		}
	}
	exec("DELETE FROM part")
	exec("DELETE FROM message")
	exec("DELETE FROM session")
	exec("INSERT OR REPLACE INTO session(id,parent_id,time_created,time_updated) VALUES(?,NULL,1,4)", string(sid))
	exec("INSERT INTO message(id,session_id,time_created,time_updated,data) VALUES(?,?,1,4,?)", messageID, string(sid), c.Message)
	for i, row := range c.Rows {
		exec("INSERT INTO part(id,message_id,session_id,time_created,time_updated,data) VALUES(?,?,?,?,?,?)", row.ID, messageID, string(sid), i+1, i+1, strings.ReplaceAll(row.Data, "UNKNOWN", payload))
	}
	if c.Unaccounted {
		exec("INSERT INTO part(id,message_id,session_id,time_created,time_updated,data) VALUES('prt_orphan_bad','msg_missing',?,5,5,'{')", string(sid))
	}
	return ingest.ResolvedPath(filepath.Dir(source.Path))
}
