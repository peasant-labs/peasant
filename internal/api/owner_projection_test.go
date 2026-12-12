package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/owner_projection.yaml
var ownerProjectionYAML []byte

type ownerProjectionFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name        string `yaml:"name"`
		EnsureOwner bool   `yaml:"ensureOwner"`
		Session     struct {
			ID             string `yaml:"id"`
			AdapterVersion *int   `yaml:"adapterVersion"`
		} `yaml:"session"`
		Claim *struct {
			User     string `yaml:"user"`
			Username string `yaml:"username"`
		} `yaml:"claim"`
		SwitchTo *struct {
			User     string `yaml:"user"`
			Username string `yaml:"username"`
		} `yaml:"switchTo"`
		Annotate      bool                 `yaml:"annotate"`
		AnnotatorKind schema.AnnotatorKind `yaml:"annotatorKind"`
		DanglingClaim bool                 `yaml:"danglingClaim"`
		Expect        struct {
			Kind                 string `yaml:"kind"`
			VillageURL           string `yaml:"villageUrl"`
			UserID               string `yaml:"userId"`
			Username             string `yaml:"username"`
			ClaimIDPresent       bool   `yaml:"claimIdPresent"`
			LocalOwnerIDPresent  bool   `yaml:"localOwnerIdPresent"`
			AdapterVersion       *int   `yaml:"adapterVersion"`
			AnnotationOwnerKind  string `yaml:"annotationOwnerKind"`
			AnnotationAuthorKind string `yaml:"annotationAuthorKind"`
		} `yaml:"expect"`
	} `yaml:"cases"`
}

const (
	ownerProjectionUserOne = "11111111-1111-4111-8111-111111111111"
	ownerProjectionUserTwo = "22222222-2222-4222-8222-222222222222"
	ownerProjectionURL     = "https://village.example/team"
)

func ownerProjectionSnapshot(t *testing.T, home, userID, username string) auth.CredentialSnapshot {
	t.Helper()
	creds := auth.Credentials{
		APIKey: "fixture-key", KeyID: "fixture-key-id",
		UserID: userID, Username: username, VillageURL: ownerProjectionURL,
	}
	if err := auth.SaveCredentialsFrom(&creds, home); err != nil {
		t.Fatalf("save fixture credentials: %v", err)
	}
	snapshot, err := auth.CaptureCredentials(t.Context(), home)
	if err != nil {
		t.Fatalf("capture fixture credentials: %v", err)
	}
	return snapshot
}

func ownerProjectionUserID(user string) string {
	if user == "two" {
		return ownerProjectionUserTwo
	}
	return ownerProjectionUserOne
}

func loadOwnerProjectionFixture(t *testing.T) ownerProjectionFixture {
	t.Helper()
	var fixture ownerProjectionFixture
	dec := yaml.NewDecoder(bytes.NewReader(ownerProjectionYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&fixture); err != nil {
		t.Fatalf("decode owner_projection.yaml: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "owner_projection.yaml"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// TestOwnerProjectionOnLocalReads drives the fixture cases against a real
// store through the summary and annotation projections. Grouped-sync wiring
// is covered separately through the production gather path.
func TestOwnerProjectionOnLocalReads(t *testing.T) {
	for _, tc := range loadOwnerProjectionFixture(t).Cases {
		t.Run(tc.Name, func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			home := t.TempDir()
			sessionID := tc.Session.ID

			if tc.EnsureOwner {
				if _, err := db.EnsureLocalOwner(ctx, 1000); err != nil {
					t.Fatalf("ensure local owner: %v", err)
				}
			}
			ingested := int64(3)
			entry := ingest.StoreEntry{Metadata: &schema.UnifiedMetadata{
				SchemaVersion:  schema.MetadataSchemaVersion,
				SessionID:      schema.SessionID(sessionID),
				ModelHarness:   schema.HarnessClaudeCode,
				Model:          "claude-opus-4-6",
				AdapterVersion: tc.Session.AdapterVersion,
				HostSlug:       "testslug",
				Project: schema.ProjectContext{
					Hash:     schema.ProjectHash(strings.Repeat("a", 64)),
					Name:     "testproj",
					FilePath: "/testproj",
				},
				Timestamp: schema.TimestampInfo{Start: 1, End: 2, Ingested: &ingested},
				Source:    schema.SourceInfo{FilePath: "/f", Format: schema.SourceFormatJSONL},
				Stats:     schema.SessionStats{TurnCount: 1},
			}}
			if err := db.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
				t.Fatalf("insert session: %v", err)
			}
			if tc.Claim != nil {
				snapshot := ownerProjectionSnapshot(t, home, ownerProjectionUserID(tc.Claim.User), tc.Claim.Username)
				if _, err := db.ClaimSessionIDs(ctx, snapshot, []string{sessionID}, store.ClaimSourceAutomatic, 2000); err != nil {
					t.Fatalf("claim session: %v", err)
				}
			}
			if tc.DanglingClaim {
				claim := "oc_missing-fixture-claim"
				homeExec(t, db, `UPDATE sessions SET owner_claim_id = ? WHERE session_id = ?`, claim, sessionID)
			}
			var annotationID string
			if tc.Annotate {
				typeID, err := db.GetAnnotationTypeID(ctx, testutil.TestTypeIDSessionOutcome)
				if err != nil {
					t.Fatalf("annotation type: %v", err)
				}
				var annotatorID string
				switch tc.AnnotatorKind {
				case schema.AnnotatorHuman:
					annotatorID, err = db.GetAnnotatorIDByName(ctx, "human-web")
				case schema.AnnotatorAgent:
					modelID := "fixture-model"
					providerKey := "fixture-provider"
					homeExec(t, db, `INSERT OR IGNORE INTO models(model_id, provider_key, display_name, last_synced) VALUES(?, ?, 'Fixture Model', '2026-01-01')`, modelID, providerKey)
					annotatorID, err = db.CreateAnnotator(ctx, store.CreateAnnotatorParams{
						Kind: schema.AnnotatorAgent, Name: "fixture-agent", DisplayName: "Fixture Agent",
						ModelID: &modelID, ProviderKey: &providerKey,
					})
				case schema.AnnotatorRule:
					annotatorID, err = db.GetAnnotatorIDByName(ctx, "outcome-classifier")
				default:
					annotatorID, err = db.GetAnnotatorIDByName(ctx, "outcome-classifier")
				}
				if err != nil {
					t.Fatalf("annotator: %v", err)
				}
				annotationID, err = db.CreateAnnotation(ctx, store.CreateAnnotationParams{
					SessionID: &sessionID, AnnotatorID: annotatorID,
					AnnotationTypeID: typeID, Value: "resolved",
				})
				if err != nil {
					t.Fatalf("create annotation: %v", err)
				}
				if tc.Claim != nil {
					snapshot := ownerProjectionSnapshot(t, home, ownerProjectionUserID(tc.Claim.User), tc.Claim.Username)
					if _, err := db.ClaimAnnotationIDs(ctx, snapshot, []string{annotationID}, store.ClaimSourceAutomatic, 3000); err != nil {
						t.Fatalf("claim annotation: %v", err)
					}
				}
			}

			provider := NewStoreDataProvider(db, sessionvisibility.New(config.SelectionConfig{Mode: config.SelectionModeAll}))
			summaries, err := provider.SessionSummariesByID(ctx, []string{sessionID})
			if err != nil {
				t.Fatalf("SessionSummariesByID: %v", err)
			}
			if len(summaries) != 1 {
				t.Fatalf("summaries = %d, want 1", len(summaries))
			}
			summary := summaries[0]
			assertOwnerIdentity(t, tc.Name, summary.Owner, tc.Expect.Kind, tc.Expect.VillageURL, tc.Expect.UserID, tc.Expect.Username, tc.Expect.ClaimIDPresent, tc.Expect.LocalOwnerIDPresent)
			assertAdapterVersion(t, summary.AdapterVersion, tc.Expect.AdapterVersion)

			if tc.SwitchTo != nil {
				before, err := json.Marshal(summary.Owner)
				if err != nil {
					t.Fatalf("marshal owner before account switch: %v", err)
				}
				_ = ownerProjectionSnapshot(t, home, ownerProjectionUserID(tc.SwitchTo.User), tc.SwitchTo.Username)
				afterSummaries, err := provider.SessionSummariesByID(ctx, []string{sessionID})
				if err != nil {
					t.Fatalf("SessionSummariesByID after account switch: %v", err)
				}
				if len(afterSummaries) != 1 {
					t.Fatalf("summaries after account switch = %d, want 1", len(afterSummaries))
				}
				after, err := json.Marshal(afterSummaries[0].Owner)
				if err != nil {
					t.Fatalf("marshal owner after account switch: %v", err)
				}
				if string(before) != string(after) {
					t.Fatalf("owner changed across account switch: before %s, after %s", before, after)
				}
			}

			if tc.Annotate {
				rows, err := db.GetAnnotationsForSession(ctx, sessionID)
				if err != nil {
					t.Fatalf("GetAnnotationsForSession: %v", err)
				}
				localRows, err := annotationLocalRows(ctx, db, rows)
				if err != nil {
					t.Fatalf("annotationLocalRows: %v", err)
				}
				if len(localRows) != 1 {
					t.Fatalf("annotation rows = %d, want 1", len(localRows))
				}
				row := localRows[0]
				if row.Owner == nil || string(row.Owner.Kind) != tc.Expect.AnnotationOwnerKind {
					t.Fatalf("annotation owner = %+v, want kind %q", row.Owner, tc.Expect.AnnotationOwnerKind)
				}
				if row.Author == nil || string(row.Author.Kind) != tc.Expect.AnnotationAuthorKind {
					t.Fatalf("annotation author = %+v, want kind %q", row.Author, tc.Expect.AnnotationAuthorKind)
				}
				if tc.Expect.AnnotationAuthorKind == string(schema.LocalArtifactIdentityKindLocal) {
					// Three roles distinct: village owner, local author, producer stamp.
					if row.Owner.UserID == nil || row.Author.LocalOwnerID == nil || *row.Author.LocalOwnerID == row.Owner.UserID.String() {
						t.Fatalf("owner and author roles are not distinct: owner=%+v author=%+v", row.Owner, row.Author)
					}
				} else if row.Author.LocalOwnerID != nil {
					t.Fatalf("non-human annotator author carries a local owner id: %+v", row.Author)
				}
				if summary.AdapterVersion == nil {
					t.Fatalf("producer stamp missing beside the distinct owner/author roles")
				}
			}
		})
	}
}

func assertOwnerIdentity(t *testing.T, caseName string, identity *schema.LocalArtifactIdentity, kind, villageURL, userID, username string, claimPresent, localPresent bool) {
	t.Helper()
	if kind == "" {
		return
	}
	if identity == nil {
		t.Fatalf("case %q: projected owner is nil, want kind %q", caseName, kind)
	}
	if err := identity.Validate(); err != nil {
		t.Fatalf("case %q: identity does not validate: %v (%+v)", caseName, err, identity)
	}
	if string(identity.Kind) != kind {
		t.Fatalf("case %q: owner kind = %q, want %q (%+v)", caseName, identity.Kind, kind, identity)
	}
	switch identity.Kind {
	case schema.LocalArtifactIdentityKindLocal:
		if localPresent && identity.LocalOwnerID == nil {
			t.Fatalf("case %q: local identity carries no localOwnerId", caseName)
		}
	case schema.LocalArtifactIdentityKindVillage:
		if identity.VillageURL == nil || *identity.VillageURL != villageURL {
			t.Fatalf("case %q: villageUrl = %v, want %q", caseName, identity.VillageURL, villageURL)
		}
		if identity.UserID == nil || identity.UserID.String() != userID {
			t.Fatalf("case %q: userId = %v, want %q", caseName, identity.UserID, userID)
		}
		if identity.Username == nil || *identity.Username != username {
			t.Fatalf("case %q: username = %v, want %q", caseName, identity.Username, username)
		}
		if claimPresent && identity.ClaimID == nil {
			t.Fatalf("case %q: village identity carries no claimId", caseName)
		}
	}
}

func assertAdapterVersion(t *testing.T, got, want *int) {
	t.Helper()
	if want == nil {
		return
	}
	if got == nil || *got != *want {
		t.Fatalf("adapterVersion = %v, want %d from the existing stamp", got, *want)
	}
}

// TestOwnerDetailReadPayloadProjectedOwner proves the detail read carries the
// same owner, producer stamp, and session origin as the summary reads.
func TestOwnerDetailReadPayloadProjectedOwner(t *testing.T) {
	t.Parallel()
	hs := newTestXDGHomes(t)
	root := t.TempDir()
	cfg := config.BaseConfig()
	cfg.Output.BasePath = filepath.Join(root, "managed")
	for harness := range ingest.DefaultAdapterRegistry {
		if provider, ok := cfg.Sources.Provider(harness); ok {
			provider.Enabled = harness == ingest.HarnessClaudeCode
		}
	}
	source, _ := cfg.Sources.Provider(ingest.HarnessClaudeCode)
	source.Paths = []string{filepath.Join(root, "recordings")}
	project := filepath.Join(root, "recordings", "-workspace")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, detailReadPayloadSessionID+".jsonl"), []byte(detailReadPayloadTranscript), 0o600); err != nil {
		t.Fatal(err)
	}
	harvestLikeTheCLI(t, hs.dbPath(), cfg)

	storeOptions, err := store.ManagedGenerationOptions(cfg.Output.BasePath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(hs.dbPath(), storeOptions...)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	home := t.TempDir()
	snapshot := ownerProjectionSnapshot(t, home, ownerProjectionUserOne, "alice")
	if _, err := db.ClaimSessionIDs(ctx, snapshot, []string{detailReadPayloadSessionID}, store.ClaimSourceAutomatic, 5000); err != nil {
		t.Fatalf("claim session: %v", err)
	}
	stored, err := db.SessionByID(ctx, detailReadPayloadSessionID)
	if err != nil || stored == nil {
		t.Fatalf("SessionByID: row=%v err=%v", stored, err)
	}

	policy := sessionvisibility.New(config.SelectionConfig{Mode: config.SelectionModeAll})
	read, err := NewStoreDataProvider(db, policy, cfg.Output.BasePath).DetailReadPayload(ctx, detailReadPayloadSessionID)
	if err != nil {
		t.Fatalf("DetailReadPayload: %v", err)
	}
	if read.Owner == nil || read.Owner.Kind != schema.LocalArtifactIdentityKindVillage {
		t.Fatalf("detail owner = %+v, want kind village from the stored claim", read.Owner)
	}
	if read.Owner.UserID == nil || read.Owner.UserID.String() != ownerProjectionUserOne {
		t.Fatalf("detail owner userId = %v, want %q", read.Owner.UserID, ownerProjectionUserOne)
	}
	if stored.AdapterVersion == nil {
		t.Fatalf("stored session carries no adapter stamp to compare the detail read against")
	}
	if read.AdapterVersion == nil || *read.AdapterVersion != *stored.AdapterVersion {
		t.Fatalf("detail adapterVersion = %v, want stored stamp %d", read.AdapterVersion, *stored.AdapterVersion)
	}
	if string(read.SessionOrigin) != stored.SessionOrigin {
		t.Fatalf("detail sessionOrigin = %q, want stored %q", read.SessionOrigin, stored.SessionOrigin)
	}
	if read.Owner.ClaimID == nil {
		t.Fatalf("detail owner carries no claim id: %+v", read.Owner)
	}
}

// TestOwnerGroupedSyncProductionPath drives a claimed session through the
// production grouped-sync gather, asserting the owner and adapter stamp on
// both the Session and Sync halves of the pair.
func TestOwnerGroupedSyncProductionPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	home := t.TempDir()
	sessionID := "33333333-3333-4333-8333-333333333333"
	adapterVersion := 5
	if _, err := db.EnsureLocalOwner(ctx, 1000); err != nil {
		t.Fatalf("ensure local owner: %v", err)
	}
	ingested := int64(3)
	entry := ingest.StoreEntry{Metadata: &schema.UnifiedMetadata{
		SchemaVersion:  schema.MetadataSchemaVersion,
		SessionID:      schema.SessionID(sessionID),
		ModelHarness:   schema.HarnessClaudeCode,
		Model:          "claude-opus-4-6",
		AdapterVersion: &adapterVersion,
		HostSlug:       "testslug",
		Project: schema.ProjectContext{
			Hash:     schema.ProjectHash(strings.Repeat("a", 64)),
			Name:     "testproj",
			FilePath: "/testproj",
		},
		Timestamp: schema.TimestampInfo{Start: 1, End: 2, Ingested: &ingested},
		Source:    schema.SourceInfo{FilePath: "/f", Format: schema.SourceFormatJSONL},
		Stats:     schema.SessionStats{TurnCount: 1},
	}}
	if err := db.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	snapshot := ownerProjectionSnapshot(t, home, ownerProjectionUserOne, "alice")
	if _, err := db.ClaimSessionIDs(ctx, snapshot, []string{sessionID}, store.ClaimSourceAutomatic, 2000); err != nil {
		t.Fatalf("claim session: %v", err)
	}

	homes := newTestXDGHomes(t)
	syncHandler := homes.handler(db, config.BaseConfig())
	candidates, err := syncHandler.gatherGroupedSyncCandidates(ctx, GroupedFilters{Variant: GroupedRouteSync})
	if err != nil {
		t.Fatalf("gatherGroupedSyncCandidates: %v", err)
	}
	var found *GroupedCandidate
	for i := range candidates {
		if candidates[i].StableID == sessionID {
			found = &candidates[i]
		}
	}
	if found == nil || found.Sync == nil {
		t.Fatalf("grouped sync omitted the claimed session %q: %+v", sessionID, candidates)
	}
	assertOwnerIdentity(t, "grouped-sync", found.Summary.Owner, "village", ownerProjectionURL, ownerProjectionUserOne, "alice", true, false)
	assertAdapterVersion(t, found.Summary.AdapterVersion, &adapterVersion)
	assertOwnerIdentity(t, "grouped-sync", found.Sync.Owner, "village", ownerProjectionURL, ownerProjectionUserOne, "alice", true, false)
	assertAdapterVersion(t, found.Sync.AdapterVersion, &adapterVersion)
	sessionJSON, err := json.Marshal(found.Summary.Owner)
	if err != nil {
		t.Fatalf("marshal session owner: %v", err)
	}
	syncJSON, err := json.Marshal(found.Sync.Owner)
	if err != nil {
		t.Fatalf("marshal sync owner: %v", err)
	}
	if string(sessionJSON) != string(syncJSON) {
		t.Fatalf("grouped owner halves disagree: session %s sync %s", sessionJSON, syncJSON)
	}
	if err := (schema.LocalSessionRow{Session: found.Summary, Sync: found.Sync}).Validate(); err != nil {
		t.Fatalf("grouped sync mirror does not validate: %v", err)
	}
}

// TestOwnerHomeHydrateProjection drives a claimed session through the actual
// Home sync-page production path (the mounted sync-sessions route into the
// home reader's hydrate step), asserting the claim-resolved owner and the
// stored producer stamp on the sync rows it returns.
func TestOwnerHomeHydrateProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	home := t.TempDir()
	sessionID := "33333333-3333-4333-8333-333333333333"
	adapterVersion := 5
	if _, err := db.EnsureLocalOwner(ctx, 1000); err != nil {
		t.Fatalf("ensure local owner: %v", err)
	}
	ingested := int64(3)
	entry := ingest.StoreEntry{Metadata: &schema.UnifiedMetadata{
		SchemaVersion:  schema.MetadataSchemaVersion,
		SessionID:      schema.SessionID(sessionID),
		ModelHarness:   schema.HarnessClaudeCode,
		Model:          "claude-opus-4-6",
		AdapterVersion: &adapterVersion,
		HostSlug:       "testslug",
		Project: schema.ProjectContext{
			Hash:     schema.ProjectHash(strings.Repeat("a", 64)),
			Name:     "testproj",
			FilePath: "/testproj",
		},
		Timestamp: schema.TimestampInfo{Start: 1, End: 2, Ingested: &ingested},
		Source:    schema.SourceInfo{FilePath: "/f", Format: schema.SourceFormatJSONL},
		Stats:     schema.SessionStats{TurnCount: 1},
	}}
	if err := db.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	snapshot := ownerProjectionSnapshot(t, home, ownerProjectionUserOne, "alice")
	if _, err := db.ClaimSessionIDs(ctx, snapshot, []string{sessionID}, store.ClaimSourceAutomatic, 2000); err != nil {
		t.Fatalf("claim session: %v", err)
	}

	handler := homeTestHandler(t, db, db, config.BaseConfig())
	page := syncPageRequest(t, handler, "view=home", http.StatusOK)
	var found *schema.LocalSyncSessionRow
	for i := range page.Items {
		if page.Items[i].Sync.ID == sessionID {
			found = &page.Items[i]
		}
	}
	if found == nil {
		t.Fatalf("home page omitted the claimed session %q: %+v", sessionID, page.Items)
	}
	assertOwnerIdentity(t, "home-hydrate", found.Sync.Owner, "village", ownerProjectionURL, ownerProjectionUserOne, "alice", true, false)
	assertAdapterVersion(t, found.Sync.AdapterVersion, &adapterVersion)
}
