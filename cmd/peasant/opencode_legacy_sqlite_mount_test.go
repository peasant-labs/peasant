package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/ingest/testfixture"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	transcriptmodel "github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

type legacySQLiteHarvestExpectation string

const (
	legacySQLiteHarvestSuccess      legacySQLiteHarvestExpectation = "success"
	legacySQLiteHarvestSessionError legacySQLiteHarvestExpectation = "session_error"
	legacySQLiteHarvestSkip         legacySQLiteHarvestExpectation = "skip"
)

type legacySQLiteMutation string

const (
	legacySQLiteMutationNone             legacySQLiteMutation = "none"
	legacySQLiteMutationMalformedMessage legacySQLiteMutation = "malformed_message_json"
	legacySQLiteMutationMixedJSON        legacySQLiteMutation = "mixed_json_layout"
)

type legacySQLiteMountCase struct {
	ProjectionVersion         int                            `yaml:"projection_version"`
	PriorProjectionVersion    int                            `yaml:"prior_projection_version"`
	PriorProjectionSHA256     string                         `yaml:"prior_projection_sha256"`
	Name                      string                         `yaml:"name"`
	SourceFixture             string                         `yaml:"source_fixture"`
	ExpectedKickstartSessions int                            `yaml:"expected_kickstart_sessions"`
	ExpectedStoredSessions    int                            `yaml:"expected_stored_sessions"`
	Harvest                   legacySQLiteHarvestExpectation `yaml:"harvest"`
	TargetSession             string                         `yaml:"target_session"`
	ExpectedProjectionSHA256  string                         `yaml:"expected_projection_sha256"`
	ExpectedEntries           int                            `yaml:"expected_entries"`
	Mutation                  legacySQLiteMutation           `yaml:"mutation"`
	Entries                   []legacySQLiteEntryExpectation `yaml:"entries"`
	ExpectedToolCall          *legacySQLiteToolExpectation   `yaml:"expected_tool_call"`
}

type legacySQLiteEntryExpectation struct {
	Index           int    `yaml:"index"`
	Role            string `yaml:"role"`
	EntryType       string `yaml:"entry_type"`
	PartType        string `yaml:"part_type"`
	ParentIndex     int    `yaml:"parent_index"`
	ContentContains string `yaml:"content_contains"`
	ToolCallID      string `yaml:"tool_call_id"`
	TimestampMs     int64  `yaml:"timestamp_ms"`
}

type legacySQLiteToolExpectation struct {
	ID             string `yaml:"id"`
	InputContains  string `yaml:"input_contains"`
	OutputContains string `yaml:"output_contains"`
	DurationMs     int    `yaml:"duration_ms"`
}

type legacySQLiteMountDocument struct {
	RequiredCases []string                `yaml:"required_cases"`
	Cases         []legacySQLiteMountCase `yaml:"cases"`
}

//go:embed testdata/opencode_legacy_sqlite_mount.yaml
var legacySQLiteMountYAML []byte

func loadLegacySQLiteMountDocument(t testing.TB) legacySQLiteMountDocument {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(legacySQLiteMountYAML))
	decoder.KnownFields(true)
	var document legacySQLiteMountDocument
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode legacy SQLite mounted expectations: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		t.Fatalf("legacy SQLite mounted expectations must contain exactly one document: %v", err)
	}
	if len(document.RequiredCases) == 0 {
		t.Fatal("legacy SQLite mounted expectation fixture declares no required cases")
	}
	seen := make(map[string]struct{}, len(document.Cases))
	for _, testCase := range document.Cases {
		if strings.TrimSpace(testCase.Name) == "" || strings.TrimSpace(testCase.SourceFixture) == "" {
			t.Fatalf("legacy SQLite mounted expectation has an empty name or source fixture: %+v", testCase)
		}
		if _, duplicate := seen[testCase.Name]; duplicate {
			t.Fatalf("legacy SQLite mounted expectation has duplicate name %q", testCase.Name)
		}
		seen[testCase.Name] = struct{}{}
		if testCase.PriorProjectionSHA256 != "" && (testCase.PriorProjectionVersion < 1 || testCase.ProjectionVersion <= testCase.PriorProjectionVersion || testCase.ExpectedProjectionSHA256 == "") {
			t.Fatalf("invalid projection version transition fixture %q", testCase.Name)
		}
		if testCase.ExpectedEntries != len(testCase.Entries) {
			t.Fatalf("legacy SQLite mounted expectation %q entry row guard: declared=%d actual=%d", testCase.Name, testCase.ExpectedEntries, len(testCase.Entries))
		}
		switch testCase.Harvest {
		case legacySQLiteHarvestSuccess, legacySQLiteHarvestSessionError, legacySQLiteHarvestSkip:
		default:
			t.Fatalf("legacy SQLite mounted expectation %q has unknown harvest result %q", testCase.Name, testCase.Harvest)
		}
		switch testCase.Mutation {
		case legacySQLiteMutationNone, legacySQLiteMutationMalformedMessage, legacySQLiteMutationMixedJSON:
		default:
			t.Fatalf("legacy SQLite mounted expectation %q has unknown mutation %q", testCase.Name, testCase.Mutation)
		}
	}
	for _, name := range document.RequiredCases {
		if _, ok := seen[name]; !ok {
			t.Fatalf("legacy SQLite mounted expectation is missing required case %q", name)
		}
	}
	return document
}

func TestLegacyOpenCodeSQLiteKickstartEligibilityUsesTypedSessions(t *testing.T) {
	t.Parallel()
	document := loadLegacySQLiteMountDocument(t)
	for _, testCase := range document.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			materialized := testfixture.MaterializeByName(t, testCase.SourceFixture)
			applyLegacySQLiteMountedMutation(t, materialized.Path, testCase)
			before := mustReadFile(t, materialized.Path)
			cfg := mountedOpenCodeConfig(t, filepath.Dir(materialized.Path))
			if testCase.ExpectedKickstartSessions > 0 {
				adapter := ingest.NewOpenCodeAdapter(&ingest.OSFileSystem{}, testutil.NoGitResolver(), salt.Salt{})
				direct, directErr := adapter.Discover(t.Context(), ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(filepath.Dir(materialized.Path))}})
				if directErr != nil || len(direct) != testCase.ExpectedKickstartSessions {
					t.Fatalf("direct production OpenCode discovery sessions=%d error=%v evidence=%+v", len(direct), directErr, adapter.CandidateEvidence())
				}
			}
			inventory, listings, _ := ftueDiscoverWith(t.Context(), cfg, &ingest.OSFileSystem{}, testutil.NoGitResolver(), nil, nil, nil)
			if got := inventory[defaults.HarnessOpenCode].SessionCount; got != testCase.ExpectedKickstartSessions || len(listings) != testCase.ExpectedKickstartSessions {
				t.Fatalf("kickstart SQLite discovery inventory=%d listings=%d, want %d typed sessions", got, len(listings), testCase.ExpectedKickstartSessions)
			}
			for _, listing := range listings {
				if listing.SessionID == "" {
					t.Fatal("kickstart exposed a SQLite session without typed source identity")
				}
			}
			if after := mustReadFile(t, materialized.Path); !bytes.Equal(after, before) {
				t.Fatal("kickstart changed the synthetic source main database bytes")
			}
		})
	}
}

func TestLegacyOpenCodeMixedRootPreservesJSONBytes(t *testing.T) {
	t.Parallel()
	document := loadLegacySQLiteMountDocument(t)
	for _, testCase := range document.Cases {
		if testCase.Mutation != legacySQLiteMutationMixedJSON {
			continue
		}
		materialized := testfixture.MaterializeByName(t, testCase.SourceFixture)
		applyLegacySQLiteMountedMutation(t, materialized.Path, testCase)
		root := filepath.Dir(materialized.Path)
		sourcePath := filepath.Join(root, defaults.OpenCodeDirStorage.String(), defaults.OpenCodeDirSession.String(), "mixed-project", testCase.TargetSession+defaults.ExtJSON.String())
		sourceBytes := mustReadFile(t, sourcePath)
		commandRoot := t.TempDir()
		outputRoot := filepath.Join(commandRoot, "managed")
		output, err := executeHarvestCmd(t, commandRoot, []string{"--source-harness=" + defaults.HarnessOpenCode.String(), "--source-path=" + root, "--output=" + outputRoot, "--force", "--include-active"})
		if err != nil {
			t.Fatalf("harvest mixed OpenCode root: %v\n%s", err, output)
		}
		managedBytes := mustReadFile(t, findManagedTranscript(t, outputRoot, testCase.TargetSession))
		if !bytes.Equal(managedBytes, sourceBytes) {
			t.Fatalf("mixed root changed legacy JSON transcript bytes: source=%q managed=%q", sourceBytes, managedBytes)
		}
		return
	}
	t.Fatal("mounted expectation corpus has no mixed-root case")
}

func applyLegacySQLiteMountedMutation(t *testing.T, databasePath string, testCase legacySQLiteMountCase) {
	t.Helper()
	if testCase.Mutation != legacySQLiteMutationMixedJSON {
		return
	}
	writeMountedOpenCodeSession(t, filepath.Dir(databasePath), "mixed-project", testCase.TargetSession, "/synthetic/work/mixed-json", "mixed JSON session")
}

// assertNoOpenCodeSeqCursor proves a source that records no event sequence
// leaves no cursor row behind, naming the run that was measured.
//
// The absence is the assertion, not a placeholder for one: a cursor row for a
// session whose source has no event table could only hold a default position,
// and staleness would then be decided against a number nothing ever observed.
func assertNoOpenCodeSeqCursor(t *testing.T, cursors map[ingest.SessionID]int64, sessionID ingest.SessionID, stage string) {
	t.Helper()
	if cursor, ok := cursors[sessionID]; ok {
		t.Fatalf("%s recorded SQLite cursor %d for a source with no event sequence numbers; the cursor must stay absent so later harvests compare the content fingerprint instead", stage, cursor)
	}
}

func TestLegacyOpenCodeSQLiteMountedHarvestCreatesManagedIndexedAnalyticsState(t *testing.T) {
	t.Parallel()
	document := loadLegacySQLiteMountDocument(t)
	for _, testCase := range document.Cases {
		if testCase.Harvest == legacySQLiteHarvestSkip {
			continue
		}
		t.Run(testCase.Name, func(t *testing.T) {
			materialized := testfixture.MaterializeByName(t, testCase.SourceFixture)
			if testCase.Mutation == legacySQLiteMutationMalformedMessage {
				mutateLegacySQLiteMessageJSON(t, materialized.Path)
				assertMalformedLegacyMaterializationIsActionable(t, materialized.Path, testCase.TargetSession)
			}
			setSyntheticSQLiteContentModTime(t, materialized.Path, time.Unix(1_700_001_000, 0))
			before := mustReadFile(t, materialized.Path)
			commandRoot := t.TempDir()
			outputRoot := filepath.Join(commandRoot, "managed")
			args := []string{"--verbose", "--source-harness=" + defaults.HarnessOpenCode.String(), "--source-path=" + filepath.Dir(materialized.Path), "--output=" + outputRoot}
			output, err := executeHarvestCmd(t, commandRoot, args)
			if testCase.Harvest == legacySQLiteHarvestSessionError {
				if err == nil || !errors.Is(err, errSessionsFailed) {
					t.Fatalf("mounted malformed-row harvest error=%v, want per-session failure\n%s", err, output)
				}
			} else if err != nil {
				t.Fatalf("run mounted harvest command: %v\n%s", err, output)
			}
			if after := mustReadFile(t, materialized.Path); !bytes.Equal(after, before) {
				t.Fatal("harvest changed the synthetic source main database bytes")
			}

			databasePath := defaults.ResolveDBFilePathWith(commandRoot).String()
			localStore, err := openPreparedStore(t, databasePath, store.WithPoolSize(1), store.WithIndexFormats(store.V2IndexFormat()))
			if err != nil {
				t.Fatalf("open mounted harvest store: %v", err)
			}
			defer func() {
				if closeErr := localStore.Close(); closeErr != nil {
					t.Errorf("close mounted harvest store: %v", closeErr)
				}
			}()
			rows, err := localStore.ListSessionsFiltered(t.Context(), store.SessionListFilter{})
			if err != nil {
				t.Fatalf("list mounted harvest session rows: %v", err)
			}
			if testCase.Harvest == legacySQLiteHarvestSessionError {
				if len(rows) != testCase.ExpectedStoredSessions {
					t.Fatalf("malformed required row JSON stored %d sessions, want only %d unaffected sessions", len(rows), testCase.ExpectedStoredSessions)
				}
				assertNoManagedTranscriptForSession(t, outputRoot, testCase.TargetSession)
				return
			}
			if len(rows) != testCase.ExpectedStoredSessions {
				t.Fatalf("mounted harvest stored %d sessions, want %d", len(rows), testCase.ExpectedStoredSessions)
			}
			sessionID, err := ingest.NewSessionID(testCase.TargetSession)
			if err != nil {
				t.Fatalf("validate target session expectation: %v", err)
			}
			entries, err := localStore.ListEntries(t.Context(), sessionID)
			if err != nil {
				t.Fatalf("list mounted legacy entries: %v", err)
			}
			if len(entries) != testCase.ExpectedEntries {
				t.Fatalf("mounted legacy entries=%d, want %d: %+v", len(entries), testCase.ExpectedEntries, entries)
			}
			for index, entry := range entries {
				if entry.EntryIndex != index {
					t.Errorf("entry %d has non-contiguous index %d", index, entry.EntryIndex)
				}
			}
			assertLegacySQLiteEntries(t, entries, testCase.Entries)
			assertLegacySQLiteToolFold(t, entries, testCase.ExpectedToolCall)
			metrics, err := localStore.GetMetrics(t.Context(), sessionID)
			if err != nil || metrics == nil {
				t.Fatalf("mounted legacy analytics evidence missing: metrics=%+v error=%v", metrics, err)
			}

			managedPath := findManagedTranscript(t, outputRoot, testCase.TargetSession)
			managedBytes, err := os.ReadFile(managedPath)
			if err != nil {
				t.Fatalf("read managed legacy projection: %v", err)
			}
			if bytes.HasPrefix(managedBytes, []byte("SQLite format 3\x00")) || bytes.Equal(managedBytes, mustReadFile(t, materialized.Path)) {
				t.Fatal("managed transcript contains a SQLite header or is a raw database copy")
			}
			if testCase.ExpectedProjectionSHA256 != "" {
				if testCase.PriorProjectionSHA256 != "" {
					prior := assertLegacyProjectionVersionOnlyChange(t, testCase, managedBytes)
					assertOpenCodeSemanticIndexParity(t, prior, sessionID)
				}
				hash := sha256.Sum256(managedBytes)
				if got := hex.EncodeToString(hash[:]); got != testCase.ExpectedProjectionSHA256 {
					t.Fatalf("managed projection SHA-256=%s, want %s; bytes=%s", got, testCase.ExpectedProjectionSHA256, managedBytes)
				}
			}
			assertOpenCodeSemanticIndexParity(t, managedBytes, sessionID)
			assertManagedMetadata(t, managedPath, sessionID)

			firstBytes := append([]byte(nil), managedBytes...)
			firstRows := len(rows)
			firstLocations, err := localStore.BulkLookupSessionLocations(t.Context(), []ingest.SessionID{sessionID})
			if err != nil || len(firstLocations[sessionID].SourceFingerprint) == 0 {
				t.Fatalf("initial consumed evidence missing: %v", err)
			}
			// The legacy source holds no event table, so no event sequence is
			// observed for this session and NO cursor row may be written. A
			// cursor written anyway would be a default zero standing in for a
			// position nothing measured, and every later harvest would compare
			// against it. Repeat runs report this session unchanged through the
			// content fingerprint asserted above instead.
			firstCursors, err := localStore.BulkLookupOpenCodeSeqCursors(t.Context(), []ingest.SessionID{sessionID})
			if err != nil {
				t.Fatal(err)
			}
			assertNoOpenCodeSeqCursor(t, firstCursors, sessionID, "the first harvest")
			output, err = executeHarvestCmd(t, commandRoot, args)
			if err != nil {
				t.Fatalf("repeat mounted harvest command: %v\n%s", err, output)
			}
			if !harvestSummaryHasCount(output, firstRows, "unchanged") {
				t.Fatalf("first ordinary repeat did not skip captured sources:\n%s", output)
			}
			repeatedStore, err := openPreparedStore(t, databasePath, store.WithPoolSize(1), store.WithIndexFormats(store.V2IndexFormat()))
			if err != nil {
				t.Fatalf("reopen repeated harvest store: %v", err)
			}
			repeatedRows, listErr := repeatedStore.ListSessionsFiltered(t.Context(), store.SessionListFilter{})
			closeErr := repeatedStore.Close()
			if listErr != nil || closeErr != nil {
				t.Fatalf("inspect repeated harvest store: %v", errors.Join(listErr, closeErr))
			}
			if len(repeatedRows) != firstRows {
				t.Fatalf("repeat harvest changed session row count from %d to %d", firstRows, len(repeatedRows))
			}
			if repeatedBytes := mustReadFile(t, managedPath); !bytes.Equal(repeatedBytes, firstBytes) {
				t.Fatal("repeat harvest changed deterministic managed projection bytes")
			}

			// Advance source evidence instead of editing the captured local row:
			// an unproven local metadata UPDATE correctly invalidates publication.
			changedAt := time.Now().Add(time.Second)
			mutateLegacySQLiteMessageVersion(t, materialized.Path, changedAt.UnixMilli())
			setSyntheticSQLiteContentModTime(t, materialized.Path, time.Unix(1_700_002_000, 0))
			output, err = executeHarvestCmd(t, commandRoot, args)
			if err != nil {
				t.Fatalf("harvest changed synthetic source: %v\n%s", err, output)
			}
			if !harvestSummaryHasCount(output, 1, "updated") || !harvestSummaryHasCount(output, 1, "unchanged") {
				t.Fatalf("selected SQLite session change did not isolate freshness from the unchanged sibling session:\n%s", output)
			}
			changedStore, err := openPreparedStore(t, databasePath, store.WithPoolSize(1), store.WithIndexFormats(store.V2IndexFormat()))
			if err != nil {
				t.Fatalf("reopen changed-source store: %v", err)
			}
			changedRows, listErr := changedStore.ListSessionsFiltered(t.Context(), store.SessionListFilter{})
			changedLocations, evidenceErr := changedStore.BulkLookupSessionLocations(t.Context(), []ingest.SessionID{sessionID})
			if evidenceErr != nil || bytes.Equal(firstLocations[sessionID].SourceFingerprint, changedLocations[sessionID].SourceFingerprint) {
				t.Fatalf("changed source did not persist captured evidence: %v", evidenceErr)
			}
			changedEntries, entriesErr := changedStore.ListEntries(t.Context(), sessionID)
			if entriesErr != nil || len(changedEntries) != len(entries) {
				t.Fatalf("changed source index roundtrip: %v", entriesErr)
			}
			closeErr = changedStore.Close()
			if listErr != nil || closeErr != nil || len(changedRows) != firstRows {
				t.Fatalf("changed-source harvest rows=%d want=%d error=%v", len(changedRows), firstRows, errors.Join(listErr, closeErr))
			}
			if changedBytes := mustReadFile(t, managedPath); bytes.Equal(changedBytes, firstBytes) {
				t.Fatal("changed selected source row did not update the managed projection")
			}
			// Reprocessing a changed source does not invent the cursor its
			// source still does not record.
			changedCursors, err := localStore.BulkLookupOpenCodeSeqCursors(t.Context(), []ingest.SessionID{sessionID})
			if err != nil {
				t.Fatal(err)
			}
			assertNoOpenCodeSeqCursor(t, changedCursors, sessionID, "the changed-source harvest")
			output, err = executeHarvestCmd(t, commandRoot, args)
			if err != nil || !harvestSummaryHasCount(output, firstRows, "unchanged") {
				t.Fatalf("ordinary repeat after captured update did not converge: %v\n%s", err, output)
			}
			stableLocations, err := localStore.BulkLookupSessionLocations(t.Context(), []ingest.SessionID{sessionID})
			if err != nil || !bytes.Equal(stableLocations[sessionID].SourceFingerprint, changedLocations[sessionID].SourceFingerprint) || *stableLocations[sessionID].IngestedMs != *changedLocations[sessionID].IngestedMs {
				t.Fatalf("unchanged source rewrote consumed state: %v", err)
			}
			stableCursors, err := localStore.BulkLookupOpenCodeSeqCursors(t.Context(), []ingest.SessionID{sessionID})
			if err != nil {
				t.Fatalf("ordinary no-sequence source changed cursor: %v", err)
			}
			assertNoOpenCodeSeqCursor(t, stableCursors, sessionID, "the converged repeat harvest")
			stableBytes := mustReadFile(t, managedPath)
			sourceConn, err := sqlite.OpenConn(materialized.Path, sqlite.OpenReadWrite)
			if err != nil {
				t.Fatal(err)
			}
			mutationErr := sqlitex.ExecuteTransient(sourceConn, `UPDATE message SET data = '{' WHERE id = 'msg_equal_a'`, nil)
			closeErr = sourceConn.Close()
			if err := errors.Join(mutationErr, closeErr); err != nil {
				t.Fatal(err)
			}
			// A re-extraction that fails on an ALREADY CAPTURED session is
			// reported, not fatal: "Failure to re-extract is reported but does
			// not cause a blocking error. Preserve the usable managed
			// transcript, allow supported fallback processing, and continue
			// other sessions." The run therefore succeeds, and everything the
			// failed refresh must not have touched is asserted below: the
			// consumed evidence, the cursor, the managed snapshot and the
			// indexed entries all stay exactly as they were.
			//
			// The first acquisition of a session that was never stored keeps the
			// per-session failure, and is asserted above: there is no last-good
			// artifact to fall back to, so nothing may claim the session imported.
			output, err = executeHarvestCmd(t, commandRoot, args)
			if err != nil {
				t.Fatalf("a failed refresh of an already captured session must not fail the run: %v\n%s", err, output)
			}
			for _, want := range []string{"warning:", string(sessionID), "adapter refresh", "data is not valid JSON"} {
				if !strings.Contains(output, want) {
					t.Errorf("the failed refresh must be reported and say why; the run output is missing %q:\n%s", want, output)
				}
			}
			if !harvestSummaryHasCount(output, 0, "errors") {
				t.Errorf("a reported refresh failure must not be counted as a failed session:\n%s", output)
			}
			preservedLocations, err := localStore.BulkLookupSessionLocations(t.Context(), []ingest.SessionID{sessionID})
			if err != nil || !bytes.Equal(stableLocations[sessionID].SourceFingerprint, preservedLocations[sessionID].SourceFingerprint) || *stableLocations[sessionID].IngestedMs != *preservedLocations[sessionID].IngestedMs {
				t.Fatalf("failed acquisition advanced consumed state: %v", err)
			}
			preservedCursors, err := localStore.BulkLookupOpenCodeSeqCursors(t.Context(), []ingest.SessionID{sessionID})
			if err != nil {
				t.Fatalf("failed acquisition advanced SQLite cursor: %v", err)
			}
			assertNoOpenCodeSeqCursor(t, preservedCursors, sessionID, "the failed acquisition")
			if !bytes.Equal(stableBytes, mustReadFile(t, managedPath)) {
				t.Fatal("failed acquisition replaced managed snapshot")
			}
			preservedEntries, err := localStore.ListEntries(t.Context(), sessionID)
			if err != nil || !reflect.DeepEqual(preservedEntries, changedEntries) {
				t.Fatalf("failed acquisition changed indexed entries: %v", err)
			}
			// Restore the accepted source before exercising the existing forced
			// reindex path, which deliberately reacquires original source content.
			mutateLegacySQLiteMessageVersion(t, materialized.Path, changedAt.UnixMilli())
			reindexConfig := filepath.Join(commandRoot, "reindex-config.yaml")
			reindexConfigData := []byte("version: 1\nsources:\n  claude-code: {enabled: false}\n  opencode: {enabled: false}\n  cursor: {enabled: false}\n  antigravity-cli: {enabled: false}\noutput:\n  basePath: " + outputRoot + "\n")
			if writeErr := os.WriteFile(reindexConfig, reindexConfigData, 0o600); writeErr != nil {
				t.Fatalf("write mounted reindex config: %v", writeErr)
			}
			reindexOutput, reindexErr := executeHarvestCmd(t, commandRoot, []string{"--config", reindexConfig, "index", "--all"})
			if reindexErr != nil {
				t.Fatalf("reindex managed legacy projection through mounted command: %v\n%s", reindexErr, reindexOutput)
			}
			reindexStore, err := openPreparedStore(t, databasePath, store.WithPoolSize(1), store.WithIndexFormats(store.V2IndexFormat()))
			if err != nil {
				t.Fatalf("reopen reindexed store: %v", err)
			}
			reindexedEntries, listErr := reindexStore.ListEntries(t.Context(), sessionID)
			closeErr = reindexStore.Close()
			if listErr != nil || closeErr != nil || len(reindexedEntries) != testCase.ExpectedEntries {
				t.Fatalf("managed projection reconstruction entries=%d want=%d error=%v", len(reindexedEntries), testCase.ExpectedEntries, errors.Join(listErr, closeErr))
			}
		})
	}
}

// Replacing only the managed envelope version must reproduce the prior pinned
// bytes for this known-only source. Both versions must still decode to the same
// semantic transcript; opaque-evidence changes cannot silently alter known rows.
func assertLegacyProjectionVersionOnlyChange(t testing.TB, fixture legacySQLiteMountCase, current []byte) []byte {
	t.Helper()
	var envelope struct {
		Format  string `json:"format"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(current, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Version != fixture.ProjectionVersion {
		t.Fatalf("managed write version=%d, want %d", envelope.Version, fixture.ProjectionVersion)
	}
	prefix := []byte(fmt.Sprintf(`{"format":%q,"version":%d,`, envelope.Format, fixture.ProjectionVersion))
	if !bytes.HasPrefix(current, prefix) {
		t.Fatal("managed projection does not have its deterministic envelope prefix")
	}
	prior := append([]byte(fmt.Sprintf(`{"format":%q,"version":%d,`, envelope.Format, fixture.PriorProjectionVersion)), current[len(prefix):]...)
	hash := sha256.Sum256(prior)
	if hex.EncodeToString(hash[:]) != fixture.PriorProjectionSHA256 {
		t.Fatal("known managed bytes changed beyond the declared version transition")
	}
	currentHash := sha256.Sum256(current)
	t.Logf("source-generated managed v%d SHA-256=%x; restoring v%d reproduces pinned SHA-256=%x", fixture.ProjectionVersion, currentHash, fixture.PriorProjectionVersion, hash)
	return prior
}

type mountedProjectionDocument struct {
	Messages []mountedProjectionMessage `json:"messages"`
}

type mountedProjectionMessage struct {
	ID    string                  `json:"id"`
	Data  json.RawMessage         `json:"data"`
	Parts []mountedProjectionPart `json:"parts"`
}

type mountedProjectionPart struct {
	ID   string          `json:"id"`
	Data json.RawMessage `json:"data"`
}

func assertOpenCodeSemanticIndexParity(t testing.TB, managedBytes []byte, sessionID ingest.SessionID) {
	t.Helper()
	var projection mountedProjectionDocument
	if err := json.Unmarshal(managedBytes, &projection); err != nil {
		t.Fatalf("decode managed projection for semantic parity: %v", err)
	}
	root := t.TempDir()
	storageRoot := filepath.Join(root, defaults.OpenCodeDirStorage.String())
	messageRoot := filepath.Join(storageRoot, defaults.OpenCodeDirMessage.String(), string(sessionID))
	if err := os.MkdirAll(messageRoot, 0o700); err != nil {
		t.Fatalf("create semantic parity message root: %v", err)
	}
	for _, message := range projection.Messages {
		if err := os.WriteFile(filepath.Join(messageRoot, message.ID+defaults.ExtJSON.String()), message.Data, 0o600); err != nil {
			t.Fatalf("write semantic parity message %s: %v", message.ID, err)
		}
		partRoot := filepath.Join(storageRoot, defaults.OpenCodeDirPart.String(), message.ID)
		if err := os.MkdirAll(partRoot, 0o700); err != nil {
			t.Fatalf("create semantic parity part root: %v", err)
		}
		for _, part := range message.Parts {
			if err := os.WriteFile(filepath.Join(partRoot, part.ID+defaults.ExtJSON.String()), part.Data, 0o600); err != nil {
				t.Fatalf("write semantic parity part %s: %v", part.ID, err)
			}
		}
	}
	indexer := ingest.NewOpenCodeIndexer(&ingest.OSFileSystem{}, ingest.WithOpenCodeFullDepth(true))
	managedSession := ingest.DiscoveredSession{SessionID: sessionID, Harness: ingest.HarnessOpenCode, TranscriptOrigin: ingest.TranscriptOriginOpenCodeLegacySQLite}
	managedEntries, err := indexer.IndexTranscriptBytes(context.Background(), managedSession, managedBytes)
	if err != nil {
		t.Fatalf("index managed semantic parity source: %v", err)
	}
	jsonSession := ingest.DiscoveredSession{SessionID: sessionID, Harness: ingest.HarnessOpenCode, OriginalRoot: ingest.ResolvedPath(root), TranscriptOrigin: ingest.TranscriptOriginFile}
	jsonEntries, err := indexer.IndexTranscript(context.Background(), jsonSession)
	if err != nil {
		t.Fatalf("index filesystem semantic parity source: %v", err)
	}
	if !reflect.DeepEqual(managedEntries, jsonEntries) {
		t.Fatalf("OpenCode semantic index differs by source representation:\nmanaged=%+v\njson=%+v", managedEntries, jsonEntries)
	}
}

func mutateLegacySQLiteMessageJSON(t testing.TB, path string) {
	t.Helper()
	connection, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open synthetic malformed-row control: %v", err)
	}
	updateErr := sqlitex.ExecuteTransient(connection, "UPDATE message SET data = 'not-json' WHERE id = 'msg_equal_a'", nil)
	closeErr := connection.Close()
	if updateErr != nil || closeErr != nil {
		t.Fatalf("prepare malformed-row control: %v", errors.Join(updateErr, closeErr))
	}
}

func mutateLegacySQLiteMessageVersion(t testing.TB, path string, changedAt int64) {
	t.Helper()
	connection, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open synthetic source-change control: %v", err)
	}
	updateErr := sqlitex.ExecuteTransient(connection, `UPDATE message SET data = '{"role":"user","version":"changed-source","path":{"cwd":"/synthetic/work/project"},"time":{"created":1700000000000,"completed":1700002000010}}', time_updated = 1700002000010 WHERE id = 'msg_equal_a'`, nil)
	if updateErr == nil {
		// OpenCode moves the owning session's changed clock in the same flow as a
		// content edit, and freshness is clock-first for a session that has a
		// clock. Move the clock so the edited session re-ingests while its
		// sibling session, whose clock is untouched, stays unchanged.
		updateErr = sqlitex.ExecuteTransient(connection, `UPDATE session SET time_updated = ? WHERE id = (SELECT session_id FROM message WHERE id = 'msg_equal_a')`, &sqlitex.ExecOptions{Args: []any{changedAt}})
	}
	closeErr := connection.Close()
	if updateErr != nil || closeErr != nil {
		t.Fatalf("prepare synthetic source change: %v", errors.Join(updateErr, closeErr))
	}
}

func setSyntheticSourceModTime(t testing.TB, path string, modified time.Time) {
	t.Helper()
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatalf("set synthetic source modification time: %v", err)
	}
}

func findManagedTranscript(t testing.TB, root, sessionID string) string {
	t.Helper()
	want := sessionID + "--transcript." + string(ingest.SourceFormatJSON)
	var found string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && entry.Name() == want {
			found = path
		}
		return nil
	})
	if err != nil || found == "" {
		t.Fatalf("find managed transcript %q under %q: found=%q error=%v", want, root, found, err)
	}
	return found
}

func assertNoManagedTranscriptForSession(t testing.TB, root, sessionID string) {
	t.Helper()
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() && entry.Name() == sessionID+"--transcript."+string(ingest.SourceFormatJSON) {
			t.Errorf("malformed source created partial managed transcript %q", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inspect managed output after malformed source: %v", err)
	}
}

func assertMalformedLegacyMaterializationIsActionable(t testing.TB, databasePath, targetSession string) {
	t.Helper()
	adapter := ingest.NewOpenCodeAdapter(&ingest.OSFileSystem{}, testutil.NoGitResolver(), salt.Salt{})
	sessions, err := adapter.Discover(context.Background(), ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(filepath.Dir(databasePath))}})
	if err != nil {
		t.Fatalf("discover malformed-row source identity: %v", err)
	}
	for _, session := range sessions {
		if string(session.SessionID) != targetSession {
			continue
		}
		_, err = adapter.MaterializeTranscript(context.Background(), session)
		if err == nil || !strings.Contains(err.Error(), "not valid JSON") || !strings.Contains(err.Error(), "no partial") {
			t.Fatalf("malformed required row diagnostic=%v, want reason, no-partial meaning, location, and remediation", err)
		}
		return
	}
	t.Fatalf("malformed-row target session %q was not discovered", targetSession)
}

func assertLegacySQLiteEntries(t testing.TB, entries []schema.SessionEntry, expected []legacySQLiteEntryExpectation) {
	t.Helper()
	if len(entries) != len(expected) {
		t.Fatalf("entry expectation guard: actual=%d expected=%d", len(entries), len(expected))
	}
	for index, want := range expected {
		got := entries[index]
		partType, toolCallID, content := "", "", ""
		if got.PartType != nil {
			partType = *got.PartType
		}
		if got.ToolCallID != nil {
			toolCallID = *got.ToolCallID
		}
		if got.ContentPreview != nil {
			content = *got.ContentPreview
		}
		parentIndex := -1
		if got.ParentIndex != nil {
			parentIndex = *got.ParentIndex
		}
		timestamp := int64(0)
		if got.TimestampMs != nil {
			timestamp = *got.TimestampMs
		}
		if got.EntryIndex != want.Index || got.Role.String() != want.Role || got.EntryType.String() != want.EntryType || partType != want.PartType || parentIndex != want.ParentIndex || toolCallID != want.ToolCallID || timestamp != want.TimestampMs || !strings.Contains(content, want.ContentContains) {
			t.Errorf("entry %d=%+v, want %+v (part=%q parent=%d tool=%q content=%q)", index, got, want, partType, parentIndex, toolCallID, content)
		}
	}
}

func assertLegacySQLiteToolFold(t testing.TB, entries []schema.SessionEntry, expected *legacySQLiteToolExpectation) {
	t.Helper()
	if expected == nil {
		return
	}
	turns := transcriptmodel.EntriesToTurns(entries)
	var calls []ingest.ToolCall
	for _, turn := range turns {
		calls = append(calls, turn.ToolCalls...)
	}
	if len(calls) != 1 {
		t.Fatalf("mounted entry fold produced %d tool calls, want one joined invocation/result: %+v", len(calls), calls)
	}
	call := calls[0]
	if call.DurationMs == nil || call.ID != expected.ID || !strings.Contains(call.Arguments, expected.InputContains) || !strings.Contains(call.Result, expected.OutputContains) || *call.DurationMs != expected.DurationMs {
		t.Fatalf("mounted joined tool call=%+v, want %+v", call, *expected)
	}
	detail := transcriptmodel.SessionToDetail(&ingest.Session{ID: entries[0].SessionID, Harness: ingest.HarnessOpenCode, Turns: turns})
	if detail == nil || len(detail.Turns) != len(turns) {
		t.Fatalf("mounted session-detail projection lost folded turns: detail=%+v turns=%d", detail, len(turns))
	}
}

func assertManagedMetadata(t testing.TB, transcriptPath string, sessionID ingest.SessionID) {
	t.Helper()
	metadataPath := filepath.Join(filepath.Dir(transcriptPath), string(sessionID)+defaults.MetadataSuffix)
	data := mustReadFile(t, metadataPath)
	var metadata ingest.UnifiedMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatalf("decode managed legacy metadata: %v", err)
	}
	if metadata.SessionID != sessionID || metadata.Source.Format != ingest.SourceFormatJSON || !strings.HasSuffix(metadata.Source.FilePath, ".db") {
		t.Fatalf("managed metadata lost SQLite source identity: %+v", metadata)
	}
	if sessionID == ingest.SessionID("ses_3cd91f52effeXd3QAJ54jOyzv5") {
		if metadata.CWD != "/synthetic/work/project" || metadata.Project.Name != "project" || metadata.Model.String() != "synthetic-model" || metadata.Stats.TokensIn != 7 || metadata.Stats.TokensOut != 11 || metadata.Stats.ToolCallCount != 3 {
			t.Fatalf("managed metadata omitted selected row evidence: %+v", metadata)
		}
	}
}

func mustReadFile(t testing.TB, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %q: %v", path, err)
	}
	return data
}
