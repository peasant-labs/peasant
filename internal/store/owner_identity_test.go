package store_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/owner_identity.yaml
var ownerIdentityYAML []byte

type ownerIdentityFixture struct {
	RequiredNames []string            `yaml:"requiredNames"`
	Cases         []ownerIdentityCase `yaml:"cases"`
}

type ownerIdentityCase struct {
	Name        string `yaml:"name"`
	EnsureOwner bool   `yaml:"ensureOwner"`
	Sessions    []struct {
		ID             string `yaml:"id"`
		AdapterVersion *int   `yaml:"adapterVersion"`
	} `yaml:"sessions"`
	Claim *struct {
		User     string   `yaml:"user"`
		Username string   `yaml:"username"`
		Sessions []string `yaml:"sessions"`
	} `yaml:"claim"`
	SwitchTo *struct {
		User     string `yaml:"user"`
		Username string `yaml:"username"`
	} `yaml:"switchTo"`
	Annotate bool `yaml:"annotate"`
	Pulled   *struct {
		VillageHost   string `yaml:"villageHost"`
		TranscriptID  string `yaml:"transcriptId"`
		OwnerUserID   string `yaml:"ownerUserId"`
		OwnerUsername string `yaml:"ownerUsername"`
	} `yaml:"pulled"`
	PulledAnnotation *struct {
		VillageHost    string `yaml:"villageHost"`
		TranscriptID   string `yaml:"transcriptId"`
		ContentHash    string `yaml:"contentHash"`
		AuthorUserID   string `yaml:"authorUserId"`
		AuthorUsername string `yaml:"authorUsername"`
	} `yaml:"pulledAnnotation"`
	ClaimLocalAfter bool                `yaml:"claimLocalAfter"`
	DanglingClaim   bool                `yaml:"danglingClaim"`
	Expect          ownerIdentityExpect `yaml:"expect"`
}

type ownerIdentityExpect struct {
	Kind                 string `yaml:"kind"`
	VillageURL           string `yaml:"villageUrl"`
	UserID               string `yaml:"userId"`
	Username             string `yaml:"username"`
	ClaimIDPresent       bool   `yaml:"claimIdPresent"`
	LocalOwnerIDPresent  bool   `yaml:"localOwnerIdPresent"`
	AdapterVersion       *int   `yaml:"adapterVersion"`
	AnnotationOwnerKind  string `yaml:"annotationOwnerKind"`
	PulledUserID         string `yaml:"pulledUserId"`
	PulledUsername       string `yaml:"pulledUsername"`
	PulledAuthorUserID   string `yaml:"pulledAuthorUserId"`
	PulledAuthorUsername string `yaml:"pulledAuthorUsername"`
}

func loadOwnerIdentityFixture(t *testing.T) ownerIdentityFixture {
	t.Helper()
	var fixture ownerIdentityFixture
	dec := yaml.NewDecoder(bytes.NewReader(ownerIdentityYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&fixture); err != nil {
		t.Fatalf("decode owner_identity.yaml: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "owner_identity.yaml"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func ownerIdentityUserID(user string) string {
	switch user {
	case "one":
		return ownerTestUserOne
	case "two":
		return ownerTestUserTwo
	default:
		return ""
	}
}

// TestOwnerIdentityProjection drives the fixture cases against a real store:
// local and claimed session identities, the producer stamp, three distinct
// roles, account-switch safety, and pulled manifest identities.
func TestOwnerIdentityProjection(t *testing.T) {
	for _, tc := range loadOwnerIdentityFixture(t).Cases {
		t.Run(tc.Name, func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			home := t.TempDir()

			var localOwnerID string
			if tc.EnsureOwner {
				owner, err := db.EnsureLocalOwner(ctx, 1000)
				if err != nil {
					t.Fatalf("ensure local owner: %v", err)
				}
				localOwnerID = owner.ID
			}
			for _, session := range tc.Sessions {
				storetest.SeedSession(t, db, session.ID)
				if session.AdapterVersion != nil {
					ownerTestExec(t, db, `UPDATE sessions SET adapter_version = ? WHERE session_id = ?`, *session.AdapterVersion, session.ID)
				}
			}
			if tc.Claim != nil {
				snapshot := ownerTestSnapshot(t, home, ownerIdentityUserID(tc.Claim.User), tc.Claim.Username)
				if _, err := db.ClaimSessionIDs(ctx, snapshot, tc.Claim.Sessions, store.ClaimSourceAutomatic, 2000); err != nil {
					t.Fatalf("claim sessions: %v", err)
				}
			}
			if tc.DanglingClaim && len(tc.Sessions) > 0 {
				ownerTestExec(t, db, `UPDATE sessions SET owner_claim_id = ? WHERE session_id = ?`, "oc_missing-fixture-claim", tc.Sessions[0].ID)
			}
			var annotationID string
			if tc.Annotate && len(tc.Sessions) > 0 {
				annotationID = ownerTestCreateSessionAnnotation(t, ctx, db, tc.Sessions[0].ID)
				// Point the annotation at the same claim entry as its session
				// through the annotation claim path's stored pointer shape:
				// claim it for the claiming account when a claim case names one.
				if tc.Claim != nil {
					snapshot := ownerTestSnapshot(t, home, ownerIdentityUserID(tc.Claim.User), tc.Claim.Username)
					if _, err := db.ClaimAnnotationIDs(ctx, snapshot, []string{annotationID}, store.ClaimSourceAutomatic, 3000); err != nil {
						t.Fatalf("claim annotation: %v", err)
					}
				}
			}
			if tc.Pulled != nil {
				if err := db.CommitPull(ctx, store.PullCommit{Transcript: store.PulledTranscriptRow{
					VillageHost: tc.Pulled.VillageHost, TranscriptID: schema.TranscriptID(tc.Pulled.TranscriptID),
					OwnerUserID: tc.Pulled.OwnerUserID, OwnerUsername: tc.Pulled.OwnerUsername,
					ContentHash: "2222222222222222222222222222222222222222222222222222222222222222",
					Visibility:  schema.VisibilityPublic, PullDir: "/pulls/fixture",
					FirstPulledAt: 1000, LastPulledAt: 1000,
				}}); err != nil {
					t.Fatalf("commit pulled transcript: %v", err)
				}
			}
			if tc.PulledAnnotation != nil {
				if _, _, _, err := db.UpsertPulledAnnotations(ctx, []store.PulledAnnotationRow{{
					VillageHost: tc.PulledAnnotation.VillageHost, ContentHash: tc.PulledAnnotation.ContentHash,
					TranscriptID: schema.TranscriptID(tc.PulledAnnotation.TranscriptID),
					AuthorUserID: tc.PulledAnnotation.AuthorUserID, AuthorUsername: tc.PulledAnnotation.AuthorUsername,
					Payload: `{}`, PulledAt: 2000,
				}}); err != nil {
					t.Fatalf("upsert pulled annotation: %v", err)
				}
			}
			if tc.ClaimLocalAfter && len(tc.Sessions) > 0 {
				snapshot := ownerTestSnapshot(t, home, ownerTestUserTwo, "bob")
				if _, err := db.ClaimArtifacts(ctx, snapshot, true, store.ClaimSourceManual, 4000); err != nil {
					t.Fatalf("claim local artifacts after pulled commit: %v", err)
				}
			}

			expect := tc.Expect
			var projected *schema.LocalArtifactIdentity
			if len(tc.Sessions) > 0 && (expect.Kind != "" || tc.Sessions[0].AdapterVersion != nil || tc.Annotate) {
				projected = assertSessionOwnerIdentity(t, db, tc, localOwnerID, expect)
			}
			if tc.Pulled != nil {
				assertPulledOwnerIdentity(t, db, tc, expect)
			}
			if tc.PulledAnnotation != nil {
				assertPulledAnnotationAuthor(t, db, tc, expect)
			}
			if tc.Annotate {
				assertAnnotationRoles(t, db, tc, annotationID, expect)
			}
			if tc.SwitchTo != nil && len(tc.Sessions) > 0 {
				// Signing in as another account must not change a stored
				// claim's projection; the resolver reads no credentials.
				before, err := json.Marshal(projected)
				if err != nil {
					t.Fatalf("marshal projected identity before account switch: %v", err)
				}
				_ = ownerTestSnapshot(t, home, ownerIdentityUserID(tc.SwitchTo.User), tc.SwitchTo.Username)
				afterIdentity := assertSessionOwnerIdentity(t, db, tc, localOwnerID, expect)
				after, err := json.Marshal(afterIdentity)
				if err != nil {
					t.Fatalf("marshal projected identity after account switch: %v", err)
				}
				if string(before) != string(after) {
					t.Fatalf("projected identity changed across account switch: before %s, after %s", before, after)
				}
			}
		})
	}
}

func assertSessionOwnerIdentity(t *testing.T, db *store.Store, tc ownerIdentityCase, localOwnerID string, expect ownerIdentityExpect) *schema.LocalArtifactIdentity {
	t.Helper()
	ctx := context.Background()
	sessionID := tc.Sessions[0].ID
	row, err := db.SessionByID(ctx, sessionID)
	if err != nil || row == nil {
		t.Fatalf("SessionByID(%q): row=%v err=%v", sessionID, row, err)
	}
	if expect.AdapterVersion != nil {
		if row.AdapterVersion == nil || *row.AdapterVersion != *expect.AdapterVersion {
			t.Fatalf("stored adapter version = %v, want %d from the existing stamp", row.AdapterVersion, *expect.AdapterVersion)
		}
	}
	owners, err := db.ArtifactOwners(ctx, map[string]*string{sessionID: row.OwnerClaimID})
	if err != nil {
		t.Fatalf("ArtifactOwners: %v", err)
	}
	identity := owners[sessionID]
	if identity == nil {
		t.Fatalf("ArtifactOwners named no identity for %q", sessionID)
	}
	if err := identity.Validate(); err != nil {
		t.Fatalf("projected identity does not validate: %v (%+v)", err, identity)
	}
	if expect.Kind != "" && string(identity.Kind) != expect.Kind {
		t.Fatalf("identity kind = %q, want %q (%+v)", identity.Kind, expect.Kind, identity)
	}
	switch identity.Kind {
	case schema.LocalArtifactIdentityKindLocal:
		if identity.LocalOwnerID == nil || (localOwnerID != "" && *identity.LocalOwnerID != localOwnerID) {
			t.Fatalf("local identity = %+v, want local owner %q", identity, localOwnerID)
		}
	case schema.LocalArtifactIdentityKindVillage:
		if expect.VillageURL != "" && (identity.VillageURL == nil || *identity.VillageURL != expect.VillageURL) {
			t.Fatalf("villageUrl = %v, want %q", identity.VillageURL, expect.VillageURL)
		}
		if expect.UserID != "" && (identity.UserID == nil || string(*identity.UserID) != expect.UserID) {
			t.Fatalf("userId = %v, want %q", identity.UserID, expect.UserID)
		}
		if expect.Username != "" && (identity.Username == nil || *identity.Username != expect.Username) {
			t.Fatalf("username = %v, want %q", identity.Username, expect.Username)
		}
		if expect.ClaimIDPresent && identity.ClaimID == nil {
			t.Fatalf("village identity carries no claim id: %+v", identity)
		}
	case schema.LocalArtifactIdentityKindUnknown:
		if identity.LocalOwnerID != nil || identity.VillageURL != nil || identity.UserID != nil || identity.ClaimID != nil || identity.Username != nil {
			t.Fatalf("unknown identity carries identity fields: %+v", identity)
		}
	}
	return identity
}

func assertPulledOwnerIdentity(t *testing.T, db *store.Store, tc ownerIdentityCase, expect ownerIdentityExpect) {
	t.Helper()
	ctx := context.Background()
	row, err := db.GetPulledTranscript(ctx, tc.Pulled.VillageHost, schema.TranscriptID(tc.Pulled.TranscriptID))
	if err != nil || row == nil {
		t.Fatalf("GetPulledTranscript: row=%v err=%v", row, err)
	}
	// Store level only: the stored pulled row keeps its manifest owner fields
	// exactly as committed, whatever local claims were made. The CLI owns
	// the mapping of those fields to a structured owner object.
	if row.OwnerUserID != expect.PulledUserID || row.OwnerUsername != expect.PulledUsername {
		t.Fatalf("stored pulled owner = %q/%q, want %q/%q; a local claim must not rewrite it", row.OwnerUserID, row.OwnerUsername, expect.PulledUserID, expect.PulledUsername)
	}
}

func assertPulledAnnotationAuthor(t *testing.T, db *store.Store, tc ownerIdentityCase, expect ownerIdentityExpect) {
	t.Helper()
	ctx := context.Background()
	// The production pulled-annotation read is the dedup comparison inside
	// UpsertPulledAnnotations: re-upserting the byte-identical row is skipped
	// only when the stored author fields still match it. A claim made after
	// the pull must leave them unchanged, so the re-upsert must skip.
	row := store.PulledAnnotationRow{
		VillageHost: tc.PulledAnnotation.VillageHost, ContentHash: tc.PulledAnnotation.ContentHash,
		TranscriptID: schema.TranscriptID(tc.PulledAnnotation.TranscriptID),
		AuthorUserID: expect.PulledAuthorUserID, AuthorUsername: expect.PulledAuthorUsername,
		Payload: `{}`, PulledAt: 9999,
	}
	created, updated, skipped, err := db.UpsertPulledAnnotations(ctx, []store.PulledAnnotationRow{row})
	if err != nil {
		t.Fatalf("re-upsert pulled annotation: %v", err)
	}
	if created != 0 || updated != 0 || skipped != 1 {
		t.Fatalf("pulled annotation after claim: created=%d updated=%d skipped=%d, want skipped=1 (stored author %q/%q unchanged)", created, updated, skipped, expect.PulledAuthorUserID, expect.PulledAuthorUsername)
	}
}

func assertAnnotationRoles(t *testing.T, db *store.Store, tc ownerIdentityCase, annotationID string, expect ownerIdentityExpect) {
	t.Helper()
	ctx := context.Background()
	rows, err := db.GetAnnotationsForSession(ctx, tc.Sessions[0].ID)
	if err != nil {
		t.Fatalf("GetAnnotationsForSession: %v", err)
	}
	var found *store.AnnotationRow
	for i := range rows {
		if rows[i].ID == annotationID {
			found = &rows[i]
		}
	}
	if found == nil {
		t.Fatalf("annotation %q not read back among %d rows", annotationID, len(rows))
	}
	if found.OwnerClaimID == nil {
		t.Fatalf("annotation carries no claim pointer after claiming")
	}
	owners, err := db.ArtifactOwners(ctx, map[string]*string{annotationID: found.OwnerClaimID})
	if err != nil {
		t.Fatalf("ArtifactOwners for annotation: %v", err)
	}
	ownerIdentity := owners[annotationID]
	if ownerIdentity == nil || string(ownerIdentity.Kind) != expect.AnnotationOwnerKind {
		t.Fatalf("annotation owner kind = %+v, want %q", ownerIdentity, expect.AnnotationOwnerKind)
	}
	local, err := db.LocalOwner(ctx)
	if err != nil || local == nil {
		t.Fatalf("LocalOwner: %v %v", local, err)
	}
	// The owner role is the village account from the claim, distinct from
	// the local holder. The author role is carried by the API projection.
	if ownerIdentity.UserID == nil || schema.VillageUUID(local.ID) == *ownerIdentity.UserID {
		t.Fatalf("annotation owner and author roles are not distinct: owner=%+v local=%q", ownerIdentity, local.ID)
	}
}

// TestLocalArtifactIdentityDanglingClaimFailsClosed pins the pure mapping: a
// claim pointer naming no entry is unknown, never the local holder, and a
// partial claim entry (no account) is unknown too.
func TestLocalArtifactIdentityDanglingClaimFailsClosed(t *testing.T) {
	t.Parallel()
	dangling := "oc_missing"
	identity := store.LocalArtifactIdentityFor("lo_owner", &dangling, map[string]store.OwnerClaim{})
	if identity.Kind != schema.LocalArtifactIdentityKindUnknown {
		t.Fatalf("dangling claim identity = %+v, want kind unknown", identity)
	}
	partial := "oc_partial"
	identity = store.LocalArtifactIdentityFor("lo_owner", &partial, map[string]store.OwnerClaim{
		partial: {ID: partial, LocalOwnerID: "lo_owner"},
	})
	if identity.Kind != schema.LocalArtifactIdentityKindUnknown {
		t.Fatalf("partial claim identity = %+v, want kind unknown", identity)
	}
	empty := ""
	if identity = store.LocalArtifactIdentityFor("lo_owner", &empty, map[string]store.OwnerClaim{}); identity.Kind != schema.LocalArtifactIdentityKindUnknown {
		t.Fatalf("empty claim pointer identity = %+v, want kind unknown", identity)
	}
	// A claim with an empty username snapshot omits the username.
	full := "oc_full"
	identity = store.LocalArtifactIdentityFor("lo_owner", &full, map[string]store.OwnerClaim{
		full: {ID: full, VillageURL: "https://village.example/team", UserID: "11111111-1111-4111-8111-111111111111"},
	})
	if identity.Kind != schema.LocalArtifactIdentityKindVillage || identity.Username != nil {
		t.Fatalf("claim without username snapshot = %+v, want village with username omitted", identity)
	}
	if err := identity.Validate(); err != nil {
		t.Fatalf("village identity without username does not validate: %v", err)
	}
}
