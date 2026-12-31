package store_test

import (
	"bytes"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/published_transcripts.yaml
var publishedTranscriptsYAML []byte

//go:embed testdata/published_transcripts.manifest.yaml
var publishedTranscriptsManifestYAML []byte

type publishedTranscriptRow struct {
	Origin      string `yaml:"origin"`
	Owner       string `yaml:"owner"`
	Session     string `yaml:"session"`
	Transcript  string `yaml:"transcript"`
	KeepPrivate bool   `yaml:"keepPrivate"`
	Refused     bool   `yaml:"refused"`
}

func (r publishedTranscriptRow) record() store.PublishedTranscript {
	return store.PublishedTranscript{
		VillageOrigin: r.Origin, OwnerUserID: r.Owner,
		SessionID: schema.SessionID(r.Session), TranscriptID: schema.TranscriptID(r.Transcript), KeepPrivate: r.KeepPrivate,
	}
}

func TestPublishedTranscripts(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name     string `yaml:"name"`
			Receipts []struct {
				Origin     string `yaml:"origin"`
				Owner      string `yaml:"owner"`
				Session    string `yaml:"session"`
				Project    string `yaml:"project"`
				Transcript string `yaml:"transcript"`
				Updated    int64  `yaml:"updated"`
			} `yaml:"receipts"`
			Saved []publishedTranscriptRow `yaml:"saved"`
			Prune string                   `yaml:"prune"`
			Again bool                     `yaml:"again"`
			Want  []publishedTranscriptRow `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(publishedTranscriptsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(publishedTranscriptsManifestYAML, "published transcripts")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "published transcripts"); err != nil {
		t.Fatal(err)
	}
	const session = `INSERT INTO sessions(session_id, model_harness, model_id, opaque_host_id, project_hash, start_ms, end_ms, ingested_ms, source_path, source_format)
VALUES(?, 'claude-code', 'model', 'host', 'p-1', 1, 2, 3, '/made/up', 'jsonl')`
	digest := strings.Repeat("a", 64)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "older.db")
			store.BuildBehindStoreForTest(t, path, 85, func(conn *sqlite.Conn) {
				v82Exec(t, conn, `INSERT INTO projects(project_hash) VALUES('p-1')`)
				v82Exec(t, conn, `INSERT INTO host_slugs(opaque_id, host_slug) VALUES('host', 'host')`)
				for _, id := range []string{"s-1", "s-2"} {
					v82Exec(t, conn, session, id)
				}
				for _, r := range c.Receipts {
					v82Exec(t, conn, `INSERT INTO session_publications VALUES(?, ?, ?, ?, 'https://made.up', ?, ?, ?, 'private', 1, ?, '{}')`,
						r.Origin, r.Owner, r.Session, r.Transcript, r.Project, digest, digest, r.Updated)
				}
			})
			if _, err := store.Upgrade(t.Context(), path, store.UpgradeOptions{}); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, row := range c.Saved {
				if err := db.SetPublishedTranscript(t.Context(), row.record()); (err != nil) != row.Refused {
					t.Fatalf("save %+v: %v", row, err)
				}
			}
			if c.Prune != "" {
				pruned, err := db.PruneSessions(t.Context(), []ingest.SessionID{ingest.SessionID(c.Prune)})
				if err != nil {
					t.Fatalf("prune: %+v, %v", pruned, err)
				}
				conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if left := queryInt(t, conn, `SELECT (SELECT COUNT(*) FROM sessions WHERE session_id = 's-1') + (SELECT COUNT(*) FROM session_publications)`); left != 0 {
					t.Fatalf("%d rows of the pruned session are left, so the case proves nothing", left)
				}
				if c.Again {
					v82Exec(t, conn, session, c.Prune)
				}
			}
			got := map[store.PublishedTranscript]bool{}
			accounts := map[[2]string]bool{}
			for _, row := range c.Want {
				accounts[[2]string{row.Origin, row.Owner}] = true
			}
			accounts[[2]string{"https://village.test", "u-1"}] = true
			for account := range accounts {
				published, err := db.PublishedTranscripts(t.Context(), account[0], account[1])
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range published {
					got[p] = true
				}
			}
			if len(got) != len(c.Want) || slices.ContainsFunc(c.Want, func(row publishedTranscriptRow) bool { return !got[row.record()] }) {
				t.Errorf("the published transcripts are %v, want %v", got, c.Want)
			}
		})
	}
}

// A build that was never released can have left a store with the current version
// number and other tables. Opening it says so and changes nothing.
func TestOpenRefusesAnUnreleasedSchema(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "unreleased.db")
	store.BuildBehindStoreForTest(t, path, store.CurrentSchemaVersion(), func(conn *sqlite.Conn) {
		v82Exec(t, conn, `DROP TABLE published_transcripts`)
	})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err == nil {
		db.Close()
	}
	if !errors.Is(err, store.ErrUnreleasedSchema) || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("the store of an unreleased build opens with %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the refusal changed the store: %v", err)
	}
}
