package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/owner_cli.yaml
var ownerCLIYAML []byte

type ownerCLICase struct {
	Name    string `yaml:"name"`
	Surface string `yaml:"surface"`
	Owner   *struct {
		Kind         string `yaml:"kind"`
		LocalOwnerID string `yaml:"localOwnerId"`
		VillageURL   string `yaml:"villageUrl"`
		UserID       string `yaml:"userId"`
		Username     string `yaml:"username"`
		ClaimID      string `yaml:"claimId"`
	} `yaml:"owner"`
	Pulled *struct {
		VillageHost   string `yaml:"villageHost"`
		TranscriptID  string `yaml:"transcriptId"`
		OwnerUserID   string `yaml:"ownerUserId"`
		OwnerUsername string `yaml:"ownerUsername"`
	} `yaml:"pulled"`
	Expect struct {
		Kind     string `yaml:"kind"`
		UserID   string `yaml:"userId"`
		Username string `yaml:"username"`
		Label    string `yaml:"label"`
	} `yaml:"expect"`
}

// TestOwnerCLIProjections drives the owner_cli.yaml cases: the sessions-list
// owner label and JSON object, and the village --local structured owner.
func TestOwnerCLIProjections(t *testing.T) {
	var fixture struct {
		RequiredNames []string       `yaml:"requiredNames"`
		Cases         []ownerCLICase `yaml:"cases"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(ownerCLIYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&fixture); err != nil {
		t.Fatalf("decode owner_cli.yaml: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "owner_cli.yaml"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			switch tc.Surface {
			case "sessions-label":
				identity := cliFixtureIdentity(t, tc)
				if got := sessionOwnerLabel(identity); got != tc.Expect.Label {
					t.Fatalf("owner label = %q, want %q", got, tc.Expect.Label)
				}
				entry := sessionListEntry{ID: "sess-1", Owner: identity}
				raw, err := json.Marshal(entry)
				if err != nil {
					t.Fatalf("marshal session entry: %v", err)
				}
				var decoded map[string]json.RawMessage
				if err := json.Unmarshal(raw, &decoded); err != nil {
					t.Fatalf("decode entry: %v", err)
				}
				ownerRaw, ok := decoded["owner"]
				if !ok {
					t.Fatalf("sessions JSON row carries no owner object: %s", raw)
				}
				var owner map[string]json.RawMessage
				if err := json.Unmarshal(ownerRaw, &owner); err != nil {
					t.Fatalf("decode owner object: %v", err)
				}
				var kind string
				if err := json.Unmarshal(owner["kind"], &kind); err != nil || kind != tc.Expect.Kind {
					t.Fatalf("owner kind = %q (%v), want %q", kind, err, tc.Expect.Kind)
				}
			case "village-local-json":
				row := store.PulledTranscriptRow{
					VillageHost:  tc.Pulled.VillageHost,
					TranscriptID: schema.TranscriptID(tc.Pulled.TranscriptID),
					OwnerUserID:  tc.Pulled.OwnerUserID, OwnerUsername: tc.Pulled.OwnerUsername,
				}
				var out bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&out)
				if err := printLocalListJSON(cmd, []store.PulledTranscriptRow{row}, nil); err != nil {
					t.Fatalf("print local list JSON: %v", err)
				}
				var rows []jsonLocalListRow
				if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
					t.Fatalf("decode local list JSON: %v (out=%q)", err, out.String())
				}
				if len(rows) != 1 {
					t.Fatalf("local list rows = %d, want 1", len(rows))
				}
				got := rows[0]
				if got.VillageHost != tc.Pulled.VillageHost {
					t.Fatalf("villageHost = %q, want the per-row field %q", got.VillageHost, tc.Pulled.VillageHost)
				}
				if string(got.Owner.Kind) != tc.Expect.Kind {
					t.Fatalf("owner kind = %q, want %q (%+v)", got.Owner.Kind, tc.Expect.Kind, got.Owner)
				}
				if got.Owner.UserID != tc.Expect.UserID || got.Owner.Username != tc.Expect.Username {
					t.Fatalf("owner = %+v, want userId %q username %q", got.Owner, tc.Expect.UserID, tc.Expect.Username)
				}
				// The owner object never duplicates the village URL: the host
				// stays the row's own field (no derivable-fields duplication).
				var rawRows []map[string]json.RawMessage
				if err := json.Unmarshal(out.Bytes(), &rawRows); err != nil {
					t.Fatalf("decode raw rows: %v", err)
				}
				var ownerObj map[string]json.RawMessage
				if err := json.Unmarshal(rawRows[0]["owner"], &ownerObj); err != nil {
					t.Fatalf("decode owner object: %v", err)
				}
				if _, present := ownerObj["villageUrl"]; present {
					t.Fatalf("owner object duplicates villageUrl: %s", rawRows[0]["owner"])
				}
				if _, present := ownerObj["villageHost"]; present {
					t.Fatalf("owner object duplicates villageHost: %s", rawRows[0]["owner"])
				}
			case "collective-view-whom":
				runCollectiveViewWhom(t, tc)
			default:
				t.Fatalf("case %q names unknown surface %q", tc.Name, tc.Surface)
			}
		})
	}
}

func cliFixtureIdentity(t *testing.T, tc ownerCLICase) *schema.LocalArtifactIdentity {
	t.Helper()
	identity := &schema.LocalArtifactIdentity{Kind: schema.LocalArtifactIdentityKind(tc.Owner.Kind)}
	if tc.Owner.LocalOwnerID != "" {
		v := tc.Owner.LocalOwnerID
		identity.LocalOwnerID = &v
	}
	if tc.Owner.VillageURL != "" {
		v := tc.Owner.VillageURL
		identity.VillageURL = &v
	}
	if tc.Owner.UserID != "" {
		v := schema.VillageUUID(tc.Owner.UserID)
		identity.UserID = &v
	}
	if tc.Owner.Username != "" {
		v := tc.Owner.Username
		identity.Username = &v
	}
	if tc.Owner.ClaimID != "" {
		v := tc.Owner.ClaimID
		identity.ClaimID = &v
	}
	if err := identity.Validate(); err != nil {
		t.Fatalf("fixture identity does not validate: %v", err)
	}
	return identity
}

// runCollectiveViewWhom seeds a real store with a claimed local session and a
// pulled transcript owned by someone else, then reads both through the
// production command runners: sessions list must name the village claim and
// the pulled listing must name the foreign pulled owner.
func runCollectiveViewWhom(t *testing.T, tc ownerCLICase) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	const sessionID = "33333333-3333-4333-8333-333333333333"
	if sessionID == tc.Expect.UserID || sessionID == tc.Pulled.OwnerUserID {
		t.Fatalf("fixture session id %q collides with a user id", sessionID)
	}
	db := openSeedStore(t, dir, tc.Name)
	seedOne(t, ctx, db, tc.Name, seedOpts{SessionID: sessionID, StartMs: time.Now().UnixMilli(), FirstUserMsg: "hello"})
	if _, err := db.EnsureLocalOwner(ctx, 1000); err != nil {
		t.Fatalf("ensure local owner: %v", err)
	}
	saveUserCommandCredentials(t, dir)
	snapshot, err := auth.CaptureCredentials(ctx, dir)
	if err != nil {
		t.Fatalf("capture credentials: %v", err)
	}
	if _, err := db.ClaimSessionIDs(ctx, snapshot, []string{sessionID}, store.ClaimSourceAutomatic, 2000); err != nil {
		t.Fatalf("claim session: %v", err)
	}
	if err := db.CommitPull(ctx, store.PullCommit{Transcript: store.PulledTranscriptRow{
		VillageHost: tc.Pulled.VillageHost, TranscriptID: schema.TranscriptID(tc.Pulled.TranscriptID),
		OwnerUserID: tc.Pulled.OwnerUserID, OwnerUsername: tc.Pulled.OwnerUsername,
		ContentHash: "2222222222222222222222222222222222222222222222222222222222222222",
		Visibility:  schema.VisibilityPublic, PullDir: "/pulls/fixture", FirstPulledAt: 1000, LastPulledAt: 1000,
	}}); err != nil {
		t.Fatalf("commit pulled transcript: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	out, err := executeSessionsCmd(t, dir, []string{"list", "--json"})
	if err != nil {
		t.Fatalf("sessions list --json: %v\nout=%q", err, out)
	}
	var entries []sessionListEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("decode sessions list: %v\nout=%q", err, out)
	}
	var found *sessionListEntry
	for i := range entries {
		if entries[i].ID == sessionID {
			found = &entries[i]
		}
	}
	if found == nil || found.Owner == nil {
		t.Fatalf("sessions list carries no owner for %q: %+v", sessionID, entries)
	}
	owner := found.Owner
	kindMatches := string(owner.Kind) == tc.Expect.Kind
	userMatches := owner.UserID != nil && owner.UserID.String() == tc.Expect.UserID
	nameMatches := owner.Username != nil && *owner.Username == tc.Expect.Username
	if !kindMatches || !userMatches || !nameMatches {
		t.Fatalf("sessions list owner = %+v, want kind %q userId %q username %q", owner, tc.Expect.Kind, tc.Expect.UserID, tc.Expect.Username)
	}

	localOut, err := runVillage(t, dir, "transcripts", "list", "--local", "--json")
	if err != nil {
		t.Fatalf("village transcripts list --local --json: %v\nout=%q", err, localOut)
	}
	var rows []jsonLocalListRow
	if err := json.Unmarshal([]byte(localOut), &rows); err != nil {
		t.Fatalf("decode local list: %v\nout=%q", err, localOut)
	}
	var pulled *jsonLocalListRow
	for i := range rows {
		if rows[i].TranscriptID == tc.Pulled.TranscriptID {
			pulled = &rows[i]
		}
	}
	if pulled == nil {
		t.Fatalf("local list omitted pulled transcript %q: %+v", tc.Pulled.TranscriptID, rows)
	}
	if pulled.Owner.Kind != schema.LocalArtifactIdentityKindForeign || pulled.Owner.UserID != tc.Pulled.OwnerUserID || pulled.Owner.Username != tc.Pulled.OwnerUsername {
		t.Fatalf("local list owner = %+v, want foreign userId %q username %q", pulled.Owner, tc.Pulled.OwnerUserID, tc.Pulled.OwnerUsername)
	}
}
