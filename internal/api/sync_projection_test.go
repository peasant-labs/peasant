package api

import (
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/sync_parent_projection.yaml
var syncParentProjectionYAML []byte

// TestSyncParentProjection drives the grouped sync read's loader and row
// builder, the path the share chooser reads, for each parent marker. Home is not
// the place to assert parentUnresolved: true, because Home reads only root pages
// and resolved child pages, so it never lists a child whose parent cannot be
// named; TestSyncHomeAncestryIgnoresSavedSelection pins both markers absent on
// every row Home does list.
func TestSyncParentProjection(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string `yaml:"name"`
			Parent     string `yaml:"parent"`
			Unresolved bool   `yaml:"unresolved"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(syncParentProjectionYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			identity := store.ParentIdentityRow{SessionID: testutil.TestSessionUUID, ParentIdentity: tc.Parent, ParentUnresolved: tc.Unresolved}
			db := &testutil.StubPushStore{
				AllSessions:      []ingest.PushSessionRow{{SessionID: testutil.TestSessionUUID, ModelHarness: defaults.HarnessOpenCode.String(), ProjectHash: strings.Repeat("a", 64), SessionOrigin: "unknown"}},
				ParentIdentities: []store.ParentIdentityRow{identity},
			}
			var wantParent *string
			var wantUnresolved *bool
			if tc.Parent != "" {
				wantParent = &tc.Parent
			}
			if tc.Unresolved {
				wantUnresolved = &tc.Unresolved
			}
			entries, err := loadSyncEntries(t.Context(), db, noSessions)
			if err != nil {
				t.Fatal(err)
			}
			summary, syncSummary, err := buildSyncGroupedRow(entries[0], entries[0].row.ProjectName, store.GroupingEvidenceRow{}, "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(summary.ParentSessionID, wantParent) ||
				!reflect.DeepEqual(syncSummary.ParentSessionID, wantParent) ||
				!reflect.DeepEqual(summary.ParentUnresolved, wantUnresolved) ||
				!reflect.DeepEqual(syncSummary.ParentUnresolved, wantUnresolved) {
				t.Fatalf("grouped mirrors disagree: session=%+v sync=%+v", summary, syncSummary)
			}
			// The sync summary is the object a Home row and a grouped sync row
			// carry as "sync", so its wire keys are what the chooser and Home
			// read: a marker the case does not set is absent, never null.
			rowJSON, err := json.Marshal(syncSummary)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(rowJSON, &keys); err != nil {
				t.Fatal(err)
			}
			if _, present := keys["parentSessionId"]; present != (wantParent != nil) {
				t.Fatalf("parentSessionId presence on the sync summary: %s", rowJSON)
			}
			if _, present := keys["parentUnresolved"]; present != (wantUnresolved != nil) {
				t.Fatalf("parentUnresolved presence on the sync summary: %s", rowJSON)
			}
		})
	}
}

// TestSyncSessionListNeverLoadsTranscriptBundles holds the grouped sync
// predicate, which the share chooser reads, to the publication metadata: it
// reads each row's metadata once and never a transcript entry or a whole
// publication input, and a metadata read that fails holds every row instead of
// offering it as contributable.
func TestSyncSessionListNeverLoadsTranscriptBundles(t *testing.T) {
	db := &testutil.StubPushStore{
		AllSessions:       []ingest.PushSessionRow{{SessionID: testutil.TestSessionUUID}},
		ListEntriesErr:    errors.New("list must not read transcript entries"),
		PublicationInputs: map[ingest.SessionID]ingest.PublicationInputBundle{testutil.TestSessionUUID: {Metadata: schema.UnifiedMetadata{Model: testutil.TestModel}, Readiness: ingest.PublicationReady}},
	}
	entries, err := loadSyncEntries(t.Context(), db, noSessions)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].status != schema.SyncStatusNew || db.PublicationMetadataCalls != 1 || db.PublicationInputCalls != 0 || db.ListEntriesCalls != 0 {
		t.Fatalf("sync entries %+v calls=%d/%d/%d", entries, db.PublicationMetadataCalls, db.PublicationInputCalls, db.ListEntriesCalls)
	}
	db.PublicationInputErr = errors.New("database unavailable")
	entries, err = loadSyncEntries(t.Context(), db, noSessions)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].status != schema.SyncStatusHeld {
		t.Fatalf("database failure not held: %+v", entries)
	}
}

// noSessions is the answer for sessions whose published version lacks nothing.
func noSessions([]string) map[string]int { return nil }
