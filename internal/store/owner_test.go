package store_test

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	sqlite "github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"gopkg.in/yaml.v3"
)

const (
	ownerTestVillageURL = "https://village.example/team"
	ownerTestUserOne    = "11111111-1111-4111-8111-111111111111"
	ownerTestUserTwo    = "22222222-2222-4222-8222-222222222222"
)

func ownerTestSnapshot(t *testing.T, home, userID, username string) auth.CredentialSnapshot {
	t.Helper()
	creds := auth.Credentials{
		APIKey:     "fixture-api-key",
		KeyID:      "fixture-key-id",
		UserID:     userID,
		Username:   username,
		VillageURL: ownerTestVillageURL,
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

func ownerTestSeedSessions(t *testing.T, ctx context.Context, s *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		seedTestSessionV13(t, ctx, s, id)
	}
}

func ownerTestCreateSessionAnnotation(t *testing.T, ctx context.Context, s *store.Store, sessionID string) string {
	t.Helper()
	annotatorID := seedAnnotatorIDForTest(t, s)
	typeID := seedAnnotationTypeIDForTest(t, s, testutil.TestTypeIDSessionOutcome)
	id, err := s.CreateAnnotation(ctx, store.CreateAnnotationParams{
		SessionID:        &sessionID,
		AnnotatorID:      annotatorID,
		AnnotationTypeID: typeID,
		Value:            "resolved",
	})
	if err != nil {
		t.Fatalf("create fixture annotation: %v", err)
	}
	return id
}

func ownerTestCount(t *testing.T, s *store.Store, query string, args ...any) int64 {
	t.Helper()
	conn, err := s.PoolForTest().Take(t.Context())
	if err != nil {
		t.Fatalf("take connection: %v", err)
	}
	defer s.PoolForTest().Put(conn)
	var n int64
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args:       args,
		ResultFunc: func(stmt *sqlite.Stmt) error { n = stmt.ColumnInt64(0); return nil },
	}); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func ownerTestExec(t *testing.T, s *store.Store, query string, args ...any) {
	t.Helper()
	conn, err := s.PoolForTest().Take(t.Context())
	if err != nil {
		t.Fatalf("take connection: %v", err)
	}
	defer s.PoolForTest().Put(conn)
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{Args: args}); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func ownerTestExecError(t *testing.T, s *store.Store, query string, args ...any) error {
	t.Helper()
	conn, err := s.PoolForTest().Take(t.Context())
	if err != nil {
		t.Fatalf("take connection: %v", err)
	}
	defer s.PoolForTest().Put(conn)
	return sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{Args: args})
}

func ownerTestString(t *testing.T, s *store.Store, query string, args ...any) string {
	t.Helper()
	conn, err := s.PoolForTest().Take(t.Context())
	if err != nil {
		t.Fatalf("take connection: %v", err)
	}
	defer s.PoolForTest().Put(conn)
	var value string
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args:       args,
		ResultFunc: func(stmt *sqlite.Stmt) error { value = stmt.ColumnText(0); return nil },
	}); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

//go:embed testdata/local_owner_claim_cases.yaml
var localOwnerClaimCasesYAML []byte

type localOwnerClaimFixture struct {
	RequiredNames []string              `yaml:"requiredNames"`
	Cases         []localOwnerClaimCase `yaml:"cases"`
}

type localOwnerClaimCase struct {
	Name   string                  `yaml:"name"`
	Steps  []localOwnerClaimStep   `yaml:"steps"`
	Expect localOwnerClaimExpected `yaml:"expect"`
}

type localOwnerClaimStep struct {
	Kind             string   `yaml:"kind"`
	NowMs            int64    `yaml:"nowMs"`
	User             string   `yaml:"user"`
	Username         string   `yaml:"username"`
	Source           string   `yaml:"source"`
	Sessions         []string `yaml:"sessions"`
	Annotations      []string `yaml:"annotations"`
	EntryAnnotations []string `yaml:"entryAnnotations"`
	WantError        string   `yaml:"wantError"`
}

type localOwnerClaimExpected struct {
	OwnerStable       *bool                        `yaml:"ownerStable"`
	OwnerRows         *int                         `yaml:"ownerRows"`
	OwnerFile         *bool                        `yaml:"ownerFile"`
	CredentialsAbsent *bool                        `yaml:"credentialsAbsent"`
	PulledUnchanged   *bool                        `yaml:"pulledUnchanged"`
	ClaimCount        *int                         `yaml:"claimCount"`
	Claimed           *int                         `yaml:"claimed"`
	AlreadyClaimed    *int                         `yaml:"alreadyClaimed"`
	ClaimSources      []string                     `yaml:"claimSources"`
	ClaimUsernames    []string                     `yaml:"claimUsernames"`
	ClaimUserIDs      []string                     `yaml:"claimUserIDs"`
	Sessions          map[string]string            `yaml:"sessions"`
	Annotations       map[string]string            `yaml:"annotations"`
	Ownership         *localOwnerOwnershipExpected `yaml:"ownership"`
}

type localOwnerOwnershipExpected struct {
	Sessions    localOwnerArtifactExpected `yaml:"sessions"`
	Annotations localOwnerArtifactExpected `yaml:"annotations"`
}

type localOwnerArtifactExpected struct {
	Total     int `yaml:"total"`
	Unclaimed int `yaml:"unclaimed"`
	Mine      int `yaml:"mine"`
	Others    int `yaml:"others"`
}

func loadLocalOwnerClaimFixture(t *testing.T) localOwnerClaimFixture {
	t.Helper()
	var fixture localOwnerClaimFixture
	decoder := yaml.NewDecoder(strings.NewReader(string(localOwnerClaimCasesYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode local_owner_claim_cases.yaml: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, testCase := range fixture.Cases {
		if strings.TrimSpace(testCase.Name) == "" {
			t.Fatal("local_owner_claim_cases.yaml has an unnamed case")
		}
		names = append(names, testCase.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "local_owner_claim_cases.yaml"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func ownerTestOpenStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := storetest.CopyGoldenDB(t)
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open fixture store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dbPath
}

func TestLocalOwnerAndClaims(t *testing.T) {
	fixture := loadLocalOwnerClaimFixture(t)
	for _, testCase := range fixture.Cases {
		testCase := testCase
		t.Run(testCase.Name, func(t *testing.T) {
			t.Parallel()
			runLocalOwnerClaimCase(t, testCase)
		})
	}
}

// localOwnerStepSeed names the fixture's seed step. It is a local constant so
// the switch does not re-spell a value another closed vocabulary also uses.
const localOwnerStepSeed = "seed"

func runLocalOwnerClaimCase(t *testing.T, testCase localOwnerClaimCase) {
	t.Helper()
	s, dbPath := ownerTestOpenStore(t)
	ctx := t.Context()
	home := t.TempDir()
	state := struct {
		snapshot    auth.CredentialSnapshot
		owner       *store.LocalOwner
		annotations map[string]string
		pulled      map[string]int64
		lastClaim   *store.ClaimResult
	}{annotations: map[string]string{}, pulled: map[string]int64{}}

	for _, step := range testCase.Steps {
		switch step.Kind {
		case "ensureOwner":
			owner, err := s.EnsureLocalOwner(ctx, step.NowMs)
			if err != nil {
				t.Fatalf("ensure owner: %v", err)
			}
			if state.owner == nil {
				state.owner = &owner
			}
		case "signIn":
			userID := ownerTestUserID(t, step.User)
			state.snapshot = ownerTestSnapshot(t, home, userID, step.Username)
		case "signOut":
			if err := auth.ClearCredentialsFrom(home); err != nil {
				t.Fatalf("sign out fixture credentials: %v", err)
			}
			state.snapshot = auth.CredentialSnapshot{}
		case localOwnerStepSeed:
			ownerTestSeedSessions(t, ctx, s, step.Sessions...)
			for _, sessionID := range step.Annotations {
				state.annotations[sessionID] = ownerTestCreateSessionAnnotation(t, ctx, s, sessionID)
			}
			for _, sessionID := range step.EntryAnnotations {
				key := "entry:" + sessionID
				id := "owner-entry-" + sessionID
				ownerTestExec(t, s, `INSERT INTO annotations(id, target_kind_id, annotation_type_id, annotator_id, value, created_at)
SELECT ?, (SELECT id FROM target_kinds WHERE name = 'entry'), annotation_type_id, annotator_id, 'entry-target', created_at
FROM annotations WHERE id = ?`, id, state.annotations[sessionID])
				ownerTestExec(t, s, `INSERT INTO annotation_target_entries(annotation_id, session_id, entry_index, end_index) VALUES(?, ?, 0, 1)`, id, sessionID)
				state.annotations[key] = id
			}
		case "seedPulled":
			ownerTestExec(t, s, `INSERT INTO pulled_transcripts(village_host, transcript_id, owner_user_id, owner_username, content_hash, visibility, pull_dir, first_pulled_at, last_pulled_at)
VALUES('village.example', 'pulled-a', 'remote-user', 'remote-user', 'hash-a', 'private', '/pulls/a', 10, 11)`)
			ownerTestExec(t, s, `INSERT INTO pulled_annotations(village_host, content_hash, transcript_id, author_user_id, author_username, payload, pulled_at)
VALUES('village.example', 'ann-hash-a', 'pulled-a', 'remote-author', 'remote-author', '{"value":"foreign"}', 14)`)
			state.pulled["transcripts"] = ownerTestCount(t, s, `SELECT COUNT(*) FROM pulled_transcripts WHERE owner_user_id='remote-user' AND owner_username='remote-user'`)
			state.pulled["annotations"] = ownerTestCount(t, s, `SELECT COUNT(*) FROM pulled_annotations WHERE author_user_id='remote-author' AND author_username='remote-author'`)
		case "claimDefault", "claimAll", "claimSessions", "claimAnnotations":
			if state.snapshot.Credentials().UserID == "" {
				t.Fatalf("%s requires a signed-in account", step.Kind)
			}
			sourceValue := step.Source
			if sourceValue == "" {
				sourceValue = string(store.ClaimSourceManual)
			}
			source, ok := store.ParseClaimSource(sourceValue)
			if !ok {
				t.Fatalf("%s: fixture source %q is outside the closed set", step.Kind, step.Source)
			}
			var result store.ClaimResult
			var err error
			switch step.Kind {
			case "claimDefault":
				result, err = s.ClaimArtifacts(ctx, state.snapshot, false, source, step.NowMs)
			case "claimAll":
				result, err = s.ClaimArtifacts(ctx, state.snapshot, true, source, step.NowMs)
			case "claimSessions":
				result, err = s.ClaimSessionIDs(ctx, state.snapshot, step.Sessions, source, step.NowMs)
			case "claimAnnotations":
				ids := make([]string, 0, len(step.Annotations))
				for _, key := range step.Annotations {
					id, ok := state.annotations[key]
					if !ok {
						t.Fatalf("claimAnnotations: fixture expected annotation %q but none was seeded", key)
					}
					ids = append(ids, id)
				}
				result, err = s.ClaimAnnotationIDs(ctx, state.snapshot, ids, source, step.NowMs)
			}
			if err != nil {
				t.Fatalf("%s: %v", step.Kind, err)
			}
			state.lastClaim = &result
		case "insertSecondOwner":
			err := ownerTestExecError(t, s, `INSERT INTO local_owner(id, singleton, created_at) VALUES('lo_second', 1, 2000)`)
			if err == nil || !strings.Contains(err.Error(), step.WantError) {
				t.Fatalf("second local_owner insert error = %v, want %q", err, step.WantError)
			}
		default:
			t.Fatalf("unknown fixture step %q", step.Kind)
		}
	}

	page, err := s.OwnerClaims(ctx, "")
	if err != nil {
		t.Fatalf("read claims: %v", err)
	}
	claims := page.Claims
	// Fixture expectations name claims in insertion order (oldest first); the
	// page is newest first. Reverse a copy so the fixtures stay readable.
	for i, j := 0, len(claims)-1; i < j; i, j = i+1, j-1 {
		claims[i], claims[j] = claims[j], claims[i]
	}
	expect := testCase.Expect
	if expect.OwnerStable != nil && *expect.OwnerStable {
		owner, err := s.LocalOwner(ctx)
		if err != nil || owner == nil || state.owner == nil {
			t.Fatalf("read final owner = %+v, %v, want %+v", owner, err, state.owner)
		}
		if owner.ID != state.owner.ID || owner.CreatedAt != state.owner.CreatedAt {
			t.Fatalf("owner changed: %+v -> %+v", *state.owner, *owner)
		}
	}
	if expect.OwnerRows != nil {
		if got := ownerTestCount(t, s, `SELECT COUNT(*) FROM local_owner`); got != int64(*expect.OwnerRows) {
			t.Fatalf("local_owner rows = %d, want %d", got, *expect.OwnerRows)
		}
	}
	if expect.OwnerFile != nil && *expect.OwnerFile {
		if _, err := os.Stat(store.LocalOwnerFilePath(dbPath)); err != nil {
			t.Fatalf("owner permanence file: %v", err)
		}
	}
	if expect.CredentialsAbsent != nil && *expect.CredentialsAbsent {
		if _, err := os.Stat(filepath.Join(home, "credentials.json")); !os.IsNotExist(err) {
			t.Fatalf("credentials file exists without a login: %v", err)
		}
	}
	if expect.PulledUnchanged != nil && *expect.PulledUnchanged {
		if got := ownerTestCount(t, s, `SELECT COUNT(*) FROM pulled_transcripts WHERE owner_user_id='remote-user' AND owner_username='remote-user'`); got != state.pulled["transcripts"] {
			t.Fatalf("pulled transcripts changed: %d -> %d", state.pulled["transcripts"], got)
		}
		if got := ownerTestCount(t, s, `SELECT COUNT(*) FROM pulled_annotations WHERE author_user_id='remote-author' AND author_username='remote-author'`); got != state.pulled["annotations"] {
			t.Fatalf("pulled annotations changed: %d -> %d", state.pulled["annotations"], got)
		}
	}
	if expect.ClaimCount != nil && len(claims) != *expect.ClaimCount {
		t.Fatalf("claim entries = %d (%+v), want %d", len(claims), claims, *expect.ClaimCount)
	}
	if expect.Claimed != nil || expect.AlreadyClaimed != nil {
		if state.lastClaim == nil {
			t.Fatal("fixture expects claim counts but no claim step ran")
		}
		if expect.Claimed != nil && state.lastClaim.Claimed != *expect.Claimed {
			t.Fatalf("last claim claimed = %d, want %d", state.lastClaim.Claimed, *expect.Claimed)
		}
		if expect.AlreadyClaimed != nil && state.lastClaim.AlreadyClaimed != *expect.AlreadyClaimed {
			t.Fatalf("last claim alreadyClaimed = %d, want %d", state.lastClaim.AlreadyClaimed, *expect.AlreadyClaimed)
		}
	}
	if expect.ClaimSources != nil {
		got := make([]string, len(claims))
		for i, claim := range claims {
			got[i] = string(claim.Source)
		}
		if strings.Join(got, ",") != strings.Join(expect.ClaimSources, ",") {
			t.Fatalf("claim sources = %v, want %v", got, expect.ClaimSources)
		}
	}
	if expect.ClaimUsernames != nil {
		got := make([]string, len(claims))
		for i, claim := range claims {
			got[i] = claim.UsernameSnapshot
		}
		if strings.Join(got, ",") != strings.Join(expect.ClaimUsernames, ",") {
			t.Fatalf("claim usernames = %v, want %v", got, expect.ClaimUsernames)
		}
	}
	if expect.ClaimUserIDs != nil {
		got := make([]string, len(claims))
		for i, claim := range claims {
			got[i] = ownerTestUserToken(t, claim.UserID)
		}
		if strings.Join(got, ",") != strings.Join(expect.ClaimUserIDs, ",") {
			t.Fatalf("claim user ids = %v, want %v", got, expect.ClaimUserIDs)
		}
	}
	for sessionID, want := range expect.Sessions {
		got := ownerTestPointerOrdinal(t, s, claims, "sessions", "session_id", sessionID)
		if got != want {
			t.Fatalf("session %s pointer = %s, want %s", sessionID, got, want)
		}
	}
	for key, want := range expect.Annotations {
		annotationID, ok := state.annotations[key]
		if !ok {
			t.Fatalf("fixture expected annotation %q but none was seeded", key)
		}
		got := ownerTestPointerOrdinal(t, s, claims, "annotations", "id", annotationID)
		if got != want {
			t.Fatalf("annotation %s pointer = %s, want %s", key, got, want)
		}
	}
	if expect.Ownership != nil {
		var account *store.OwnershipAccount
		if creds := state.snapshot.Credentials(); creds.UserID != "" {
			base, err := auth.NormalizeVillageURL(creds.VillageURL)
			if err != nil {
				t.Fatalf("normalize the selected account: %v", err)
			}
			account = &store.OwnershipAccount{VillageURL: base, UserID: creds.UserID}
		}
		counts, err := s.OwnershipCounts(ctx, account)
		if err != nil {
			t.Fatalf("read ownership counts: %v", err)
		}
		gotSessions := localOwnerArtifactExpected{Total: counts.TotalSessions, Unclaimed: counts.UnclaimedSessions, Mine: counts.MineSessions, Others: counts.OthersSessions}
		gotAnnotations := localOwnerArtifactExpected{Total: counts.TotalAnnotations, Unclaimed: counts.UnclaimedAnnotations, Mine: counts.MineAnnotations, Others: counts.OthersAnnotations}
		if gotSessions != expect.Ownership.Sessions {
			t.Fatalf("session ownership = %+v, want %+v", gotSessions, expect.Ownership.Sessions)
		}
		if gotAnnotations != expect.Ownership.Annotations {
			t.Fatalf("annotation ownership = %+v, want %+v", gotAnnotations, expect.Ownership.Annotations)
		}
	}
}

func ownerTestUserID(t *testing.T, token string) string {
	t.Helper()
	switch token {
	case "one":
		return ownerTestUserOne
	case "two":
		return ownerTestUserTwo
	default:
		t.Fatalf("unknown fixture user %q", token)
		return ""
	}
}

func ownerTestUserToken(t *testing.T, userID string) string {
	t.Helper()
	switch userID {
	case ownerTestUserOne:
		return "one"
	case ownerTestUserTwo:
		return "two"
	default:
		t.Fatalf("unknown fixture user id %q", userID)
		return ""
	}
}

func ownerTestPointerOrdinal(t *testing.T, s *store.Store, claims []store.OwnerClaim, table, keyColumn, key string) string {
	t.Helper()
	value := ownerTestString(t, s, `SELECT COALESCE(owner_claim_id, '') FROM `+table+` WHERE `+keyColumn+` = ?`, key)
	if value == "" {
		return "null"
	}
	for i, claim := range claims {
		if claim.ID == value {
			return []string{"first", "second", "third", "fourth"}[i]
		}
	}
	return "unknown:" + value
}

func TestLocalOwnerFileIsAdoptedAfterDatabaseRebuild(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "peasant.db")
	first, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open first store: %v", err)
	}
	owner, err := first.LocalOwner(t.Context())
	if err != nil || owner == nil {
		t.Fatalf("read owner = %+v, %v", owner, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(dbPath + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove rebuilt database %s: %v", dbPath+suffix, err)
		}
	}
	second, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open rebuilt store: %v", err)
	}
	defer second.Close()
	adopted, err := second.LocalOwner(t.Context())
	if err != nil || adopted == nil {
		t.Fatalf("read adopted owner = %+v, %v", adopted, err)
	}
	if adopted.ID != owner.ID || adopted.CreatedAt != owner.CreatedAt {
		t.Fatalf("owner after rebuild = %+v, want %+v", *adopted, *owner)
	}
	page, err := second.OwnerClaims(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Claims) != 0 {
		t.Fatalf("rebuilt store claims = %+v, want none (claims do not survive a rebuild)", page.Claims)
	}
}

func TestClaimSourceSetMatchesSchema(t *testing.T) {
	s := openTestStore(t)
	tableSQL := ownerTestString(t, s, `SELECT sql FROM sqlite_master WHERE type='table' AND name='owner_claims'`)
	const marker = "source IN ("
	start := strings.Index(tableSQL, marker)
	if start < 0 {
		t.Fatalf("owner_claims DDL has no source CHECK: %s", tableSQL)
	}
	rest := tableSQL[start+len(marker):]
	end := strings.Index(rest, ")")
	if end < 0 {
		t.Fatalf("owner_claims source CHECK is unterminated: %s", tableSQL)
	}
	fromSchema := map[string]bool{}
	for _, part := range strings.Split(rest[:end], ",") {
		fromSchema[strings.Trim(strings.TrimSpace(part), "'")] = true
	}
	fromGo := map[string]bool{}
	for _, source := range store.AllClaimSources() {
		fromGo[string(source)] = true
		if parsed, ok := store.ParseClaimSource(string(source)); !ok || parsed != source {
			t.Fatalf("ParseClaimSource(%q) = %q, %v", source, parsed, ok)
		}
	}
	if len(fromSchema) != len(fromGo) {
		t.Fatalf("schema claim sources = %v, Go set = %v", fromSchema, fromGo)
	}
	for source := range fromGo {
		if !fromSchema[source] {
			t.Fatalf("Go claim source %q is absent from the schema CHECK %v", source, fromSchema)
		}
	}
	for source := range fromSchema {
		if !fromGo[source] {
			t.Fatalf("schema claim source %q is absent from AllClaimSources %v", source, fromGo)
		}
	}
	if _, ok := store.ParseClaimSource("not-a-source"); ok {
		t.Fatal("ParseClaimSource accepted a value outside the closed set")
	}
}

func TestOwnerClaimsOrderedByInsertion(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	owner, err := s.EnsureLocalOwner(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	ownerTestExec(t, s, `INSERT INTO collective_observation_scopes(village_url, user_id, incarnation) VALUES(?, ?, 'ordering-fixture-one')`, ownerTestVillageURL, ownerTestUserOne)
	ownerTestExec(t, s, `INSERT INTO collective_observation_scopes(village_url, user_id, incarnation) VALUES(?, ?, 'ordering-fixture-two')`, ownerTestVillageURL, ownerTestUserTwo)
	// Deliberately reverse the id order: the page follows write order (rowid),
	// not the claim id, and both entries share a claimed_at value.
	ownerTestExec(t, s, `INSERT INTO owner_claims(id, local_owner_id, village_url, user_id, username_snapshot, claimed_at, source)
VALUES('oc_zzz', ?, ?, ?, 'first-inserted', 4000, 'manual')`, owner.ID, ownerTestVillageURL, ownerTestUserOne)
	ownerTestExec(t, s, `INSERT INTO owner_claims(id, local_owner_id, village_url, user_id, username_snapshot, claimed_at, source)
VALUES('oc_aaa', ?, ?, ?, 'second-inserted', 4000, 'manual')`, owner.ID, ownerTestVillageURL, ownerTestUserTwo)
	page, err := s.OwnerClaims(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Claims) != 2 || page.Claims[0].ID != "oc_aaa" || page.Claims[1].ID != "oc_zzz" {
		t.Fatalf("same-millisecond claim order = %+v, want newest insertion first oc_aaa then oc_zzz", page.Claims)
	}
}

func TestOwnerClaimsLogIsBounded(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	owner, err := s.EnsureLocalOwner(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	ownerTestExec(t, s, `INSERT INTO collective_observation_scopes(village_url, user_id, incarnation) VALUES(?, ?, 'bounded-fixture')`, ownerTestVillageURL, ownerTestUserOne)
	total := store.OwnerClaimsPageSize + 5
	for i := 0; i < total; i++ {
		ownerTestExec(t, s, `INSERT INTO owner_claims(id, local_owner_id, village_url, user_id, username_snapshot, claimed_at, source)
VALUES(?, ?, ?, ?, ?, ?, 'manual')`, "oc_"+string(rune('a'+i%26))+"_"+string(rune('a'+i/26)), owner.ID, ownerTestVillageURL, ownerTestUserOne, "bounded", int64(1000+i))
	}
	page, err := s.OwnerClaims(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Claims) != store.OwnerClaimsPageSize {
		t.Fatalf("claim page = %d, want %d", len(page.Claims), store.OwnerClaimsPageSize)
	}
	if page.Claims[0].ClaimedAt != int64(1000+total-1) || page.Claims[len(page.Claims)-1].ClaimedAt != int64(1000+5) {
		t.Fatalf("claim page bounds = %d..%d, want %d..%d", page.Claims[0].ClaimedAt, page.Claims[len(page.Claims)-1].ClaimedAt, 1000+total-1, 1000+5)
	}
	if page.NextBefore != page.Claims[len(page.Claims)-1].ID {
		t.Fatalf("nextBefore = %q, want the oldest returned entry %q", page.NextBefore, page.Claims[len(page.Claims)-1].ID)
	}
	count, err := s.OwnerClaimCount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != total {
		t.Fatalf("OwnerClaimCount = %d, want %d", count, total)
	}
}

//go:embed testdata/owner_claims_paging.yaml
var ownerClaimsPagingYAML []byte

type ownerClaimsPagingFixture struct {
	RequiredNames []string                `yaml:"requiredNames"`
	Cases         []ownerClaimsPagingCase `yaml:"cases"`
}

type ownerClaimsPagingCase struct {
	Name      string `yaml:"name"`
	Total     int    `yaml:"total"`
	PageSizes []int  `yaml:"pageSizes"`
}

func TestOwnerClaimsPagingFixture(t *testing.T) {
	t.Parallel()
	var fixture ownerClaimsPagingFixture
	decoder := yaml.NewDecoder(strings.NewReader(string(ownerClaimsPagingYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode owner_claims_paging.yaml: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, testCase := range fixture.Cases {
		names = append(names, testCase.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "owner_claims_paging.yaml"); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range fixture.Cases {
		testCase := testCase
		t.Run(testCase.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := t.Context()
			owner, err := s.EnsureLocalOwner(ctx, 1000)
			if err != nil {
				t.Fatal(err)
			}
			ownerTestExec(t, s, `INSERT INTO collective_observation_scopes(village_url, user_id, incarnation) VALUES(?, ?, 'paging-fixture')`, ownerTestVillageURL, ownerTestUserOne)
			for i := 0; i < testCase.Total; i++ {
				ownerTestExec(t, s, `INSERT INTO owner_claims(id, local_owner_id, village_url, user_id, username_snapshot, claimed_at, source)
VALUES(?, ?, ?, ?, ?, ?, 'manual')`, fmt.Sprintf("oc_page_%03d", i), owner.ID, ownerTestVillageURL, ownerTestUserOne, "paging", int64(1000+i))
			}
			totalClaims, err := s.OwnerClaimCount(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if totalClaims != testCase.Total {
				t.Fatalf("totalClaims = %d, want %d", totalClaims, testCase.Total)
			}
			before := ""
			seen := 0
			for pageIndex, wantSize := range testCase.PageSizes {
				page, err := s.OwnerClaims(ctx, before)
				if err != nil {
					t.Fatalf("page %d: %v", pageIndex+1, err)
				}
				if len(page.Claims) != wantSize {
					t.Fatalf("page %d size = %d, want %d", pageIndex+1, len(page.Claims), wantSize)
				}
				for i := 1; i < len(page.Claims); i++ {
					if page.Claims[i].ClaimedAt > page.Claims[i-1].ClaimedAt {
						t.Fatalf("page %d is not newest first at entry %d", pageIndex+1, i)
					}
				}
				seen += len(page.Claims)
				last := pageIndex == len(testCase.PageSizes)-1
				if last {
					if page.NextBefore != "" {
						t.Fatalf("final page carries nextBefore %q, want none", page.NextBefore)
					}
				} else {
					if page.NextBefore != page.Claims[len(page.Claims)-1].ID {
						t.Fatalf("page %d nextBefore = %q, want %q", pageIndex+1, page.NextBefore, page.Claims[len(page.Claims)-1].ID)
					}
					before = page.NextBefore
				}
			}
			if seen != testCase.Total {
				t.Fatalf("pages covered %d entries, want %d", seen, testCase.Total)
			}
			if _, err := s.OwnerClaims(ctx, "oc_missing_page_cursor"); err == nil {
				t.Fatal("an unknown cursor was accepted")
			}
		})
	}
}

// TestOwnerFileMismatchRefused proves the owner file and database must agree:
// a partly restored data directory is refused with both ids and the file path.
func TestOwnerFileMismatchRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "peasant.db")
	first, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := first.LocalOwner(t.Context())
	if err != nil || owner == nil {
		t.Fatalf("read owner = %+v, %v", owner, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	filePath := store.LocalOwnerFilePath(path)
	fileID := "lo_different_owner"
	data := []byte(`{"id":"` + fileID + `","createdAt":42}` + "\n")
	if err := os.WriteFile(filePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(path); err == nil {
		t.Fatal("a mismatched owner file was accepted")
	} else {
		for _, want := range []string{owner.ID, fileID, filePath} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("mismatch error = %q, want it to name %q", err, want)
			}
		}
	}
}

// TestOwnerClaimsRefuseUnknownAndForeignCursors proves the before-cursor
// refusal is the exported sentinel: the GET route's 400 is classified with
// errors.Is, so it survives any rewording of the store's human-readable
// message. The foreign case is a cursor that resolves to another owner's
// claim log: local_owner is a singleton (UNIQUE column plus trigger), so no
// second owner row can ever exist in a live store; the fixture therefore
// installs the foreign claim log the only way a live store could meet it — a
// claim entry naming a local owner that is not this store's owner — and the
// read must refuse the cursor all the same.
func TestOwnerClaimsRefuseUnknownAndForeignCursors(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	if _, err := s.EnsureLocalOwner(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	// One connection carries the pragma and the insert: foreign_keys is a
	// per-connection setting and a no-op inside a transaction.
	conn, err := s.PoolForTest().Take(ctx)
	if err != nil {
		t.Fatalf("take connection: %v", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `PRAGMA foreign_keys = OFF`, nil); err != nil {
		t.Fatalf("release foreign keys: %v", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO owner_claims(id, local_owner_id, village_url, user_id, username_snapshot, claimed_at, source)
VALUES('oc_foreign', 'lo_foreign', ?, ?, 'bob', 1500, 'manual')`, &sqlitex.ExecOptions{Args: []any{ownerTestVillageURL, ownerTestUserTwo}}); err != nil {
		t.Fatalf("insert the foreign claim log: %v", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `PRAGMA foreign_keys = ON`, nil); err != nil {
		t.Fatalf("restore foreign keys: %v", err)
	}
	s.PoolForTest().Put(conn)

	_, err = s.OwnerClaims(ctx, "oc_foreign")
	if !errors.Is(err, store.ErrUnknownBeforeCursor) {
		t.Fatalf("foreign before cursor error = %v, want ErrUnknownBeforeCursor", err)
	}
	// The prose stays for humans: it still names the cursor and the refusal.
	if !strings.Contains(err.Error(), "oc_foreign") || !strings.Contains(err.Error(), "names no claim entry") {
		t.Fatalf("foreign before cursor message = %q, want the cursor id and the human refusal", err)
	}

	_, err = s.OwnerClaims(ctx, "oc_missing_page_cursor")
	if !errors.Is(err, store.ErrUnknownBeforeCursor) {
		t.Fatalf("unknown before cursor error = %v, want ErrUnknownBeforeCursor", err)
	}
	if !strings.Contains(err.Error(), "oc_missing_page_cursor") {
		t.Fatalf("unknown before cursor message = %q, want it to name the cursor", err)
	}

	// The owner's own cursor keeps resolving.
	page, err := s.OwnerClaims(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Claims) != 0 {
		t.Fatalf("claims = %+v, want none for the owner fixture", page.Claims)
	}
}
