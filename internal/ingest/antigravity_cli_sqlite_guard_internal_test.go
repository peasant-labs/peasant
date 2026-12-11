package ingest

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/antigravitydb"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/antigravity_cli.yaml
var antigravityCLIGuardYAML []byte

//go:embed testdata/antigravity_cli_denied_sql.manifest.yaml
var antigravityCLIDeniedSQLManifestYAML []byte

func TestAntigravityCLISQLiteAuthorizerDeniesSensitiveAndMutatingSQL(t *testing.T) {
	t.Parallel()
	var doc struct {
		Cases            []any `yaml:"cases"`
		DeniedSQLQueries []struct {
			Name string `yaml:"name"`
			SQL  string `yaml:"sql"`
		} `yaml:"deniedSQLQueries"`
	}
	decodeRegistryFixture(t, antigravityCLIGuardYAML, &doc)
	if len(doc.DeniedSQLQueries) == 0 {
		t.Fatal("deniedSQLQueries fixture slice is empty")
	}

	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(antigravityCLIDeniedSQLManifestYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&manifest); err != nil {
		t.Fatalf("decode denied SQL manifest: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		t.Fatalf("denied SQL manifest must contain exactly one YAML document: %v", err)
	}
	present := make(map[string]bool, len(doc.DeniedSQLQueries))
	for _, q := range doc.DeniedSQLQueries {
		if q.Name == "" || present[q.Name] {
			t.Fatalf("empty or duplicate deniedSQLQueries entry %q", q.Name)
		}
		present[q.Name] = true
	}
	requiredSet := make(map[string]bool, len(manifest.RequiredNames))
	for _, req := range manifest.RequiredNames {
		if req == "" || requiredSet[req] {
			t.Fatalf("invalid or duplicate required denied SQL name %q", req)
		}
		requiredSet[req] = true
		if !present[req] {
			t.Fatalf("antigravity_cli.yaml deniedSQLQueries is missing required entry %q", req)
		}
	}
	for name := range present {
		if !requiredSet[name] {
			t.Fatalf("antigravity_cli.yaml deniedSQLQueries has unlisted entry %q; add it to antigravity_cli_denied_sql.manifest.yaml", name)
		}
	}

	dir := t.TempDir()
	dbPath := filepath.Join(dir, antigravityFileSummariesDB)
	rwConn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("create test sqlite db: %v", err)
	}
	for _, ddl := range []string{
		`CREATE TABLE conversation_summaries (
			conversation_id text PRIMARY KEY,
			title text NOT NULL DEFAULT '',
			preview text NOT NULL DEFAULT '',
			workspace_uris text NOT NULL DEFAULT '[]',
			parent_conversation_id text NOT NULL DEFAULT '',
			agent_name text NOT NULL DEFAULT '',
			last_modified_time text NOT NULL DEFAULT '',
			raw_summary blob
		)`,
		`CREATE VIRTUAL TABLE conversations_fts USING fts5(conversation_id UNINDEXED, title, user_body)`,
		`INSERT INTO conversation_summaries (conversation_id, title, preview, workspace_uris, raw_summary)
		 VALUES ('11111111-1111-4111-8111-111111111111', 'SECRET-TITLE', 'SECRET-PREVIEW', '["file:///synthetic/ws"]', X'DEAD')`,
		`INSERT INTO conversations_fts (conversation_id, title, user_body) VALUES ('11111111-1111-4111-8111-111111111111', 'SECRET-FTS', 'SECRET-BODY')`,
	} {
		if execErr := sqlitex.ExecuteTransient(rwConn, ddl, nil); execErr != nil {
			_ = rwConn.Close()
			t.Fatalf("seed db (%s): %v", ddl, execErr)
		}
	}
	if err := rwConn.Close(); err != nil {
		t.Fatal(err)
	}

	conn, err := antigravitydb.OpenConn(context.Background(), dbPath, antigravitySQLiteBusyTimeout)
	if err != nil {
		t.Fatalf("antigravitydb.OpenConn: %v", err)
	}
	defer func() { _ = conn.Close() }()

	for _, tc := range doc.DeniedSQLQueries {
		t.Run(tc.Name, func(t *testing.T) {
			err := sqlitex.ExecuteTransient(conn, tc.SQL, nil)
			if err == nil {
				t.Fatalf("forbidden SQL %q unexpectedly succeeded", tc.SQL)
			}
			if sqlite.ErrCode(err) != sqlite.ResultAuth && sqlite.ErrCode(err) != sqlite.ResultReadOnly {
				t.Errorf("forbidden SQL %q failed with %v (code=%v), want SQLITE_AUTH/READONLY", tc.SQL, err, sqlite.ErrCode(err))
			}
		})
	}
}
