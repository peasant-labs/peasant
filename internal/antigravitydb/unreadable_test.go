package antigravitydb_test

import (
	"bytes"
	"context"
	_ "embed"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/antigravitydb"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/unreadable.yaml
var unreadableYAML []byte

// databaseState is the state a case leaves the summaries database in.
type databaseState string

const (
	databaseSound     databaseState = "sound"
	databaseText      databaseState = "text"
	databaseCutShort  databaseState = "cut-short"
	databaseSchema    databaseState = "schema"
	databaseLocked    databaseState = "locked"
	databaseCancelled databaseState = "cancelled"
)

func TestOpenReaderReportsAnUnreadableDatabase(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string        `yaml:"name"`
			State     databaseState `yaml:"state"`
			WantError bool          `yaml:"wantError"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(unreadableYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	const id = "11111111-1111-4111-8111-111111111111"
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "conversation_summaries.db")
			seedSyntheticSummariesDB(t, path, []string{
				`CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL)`,
				`INSERT INTO conversation_summaries VALUES ('` + id + `', '["file:///synthetic/ws"]')`,
			})
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			switch c.State {
			case databaseSound:
			case databaseText:
				raw = bytes.Repeat([]byte("only text\n"), 500)
			case databaseCutShort:
				raw = raw[:1500]
			case databaseSchema:
				copy(raw[100:4096], bytes.Repeat([]byte{0xff}, 3996))
			case databaseLocked:
				writer, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = writer.Close() })
				if err := sqlitex.ExecuteTransient(writer, `BEGIN EXCLUSIVE`, nil); err != nil {
					t.Fatal(err)
				}
			case databaseCancelled:
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			default:
				t.Fatalf("unknown state %q", c.State)
			}
			if c.State != databaseLocked {
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			reader, err := antigravitydb.OpenReader(ctx, path, time.Second)
			if c.WantError {
				if err == nil {
					_ = reader.Close()
					t.Fatal("OpenReader() reported no error")
				}
				return
			}
			if err != nil {
				t.Fatalf("OpenReader(): %v", err)
			}
			defer func() { _ = reader.Close() }()
			if row, found, err := reader.Lookup(ctx, id); err != nil || !found || row.WorkspaceURIsRaw == "" {
				t.Errorf("Lookup() = %+v, %t, %v; want the recorded row", row, found, err)
			}
		})
	}
}
