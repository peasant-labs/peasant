package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitemigration"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

type schemaFixtureKey struct {
	version int
	wal     bool
}

type schemaFixtureEntry struct {
	once sync.Once
	data []byte
	err  error
}

var (
	schemaFixtureMu    sync.Mutex
	schemaFixtureCache = make(map[schemaFixtureKey]*schemaFixtureEntry)
)

// cachedSchemaDBBytes migrates a fresh SQLite database to the given schema
// version once per test binary and returns the checkpointed, sidecar-free file
// bytes. Each caller writes those bytes to its own test path so every case
// keeps an isolated database file without replaying the full migration chain.
func cachedSchemaDBBytes(version int, wal bool) ([]byte, error) {
	key := schemaFixtureKey{version: version, wal: wal}
	schemaFixtureMu.Lock()
	entry := schemaFixtureCache[key]
	if entry == nil {
		entry = &schemaFixtureEntry{}
		schemaFixtureCache[key] = entry
	}
	schemaFixtureMu.Unlock()

	entry.once.Do(func() {
		dir, err := os.MkdirTemp("", "peasant-store-schema-fixture-*")
		if err != nil {
			entry.err = fmt.Errorf("create schema fixture temp dir: %w", err)
			return
		}
		defer os.RemoveAll(dir)

		dbPath := filepath.Join(dir, "base.db")
		conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite, sqlite.OpenCreate)
		if err != nil {
			entry.err = fmt.Errorf("open schema %d fixture db: %w", version, err)
			return
		}
		// synchronous=OFF is connection-local (never persisted in the database
		// file) and avoids dozens of fsyncs while building the throwaway
		// template. Closing conn checkpoints any WAL and removes sidecars.
		if err := sqlitex.ExecuteTransient(conn, "PRAGMA synchronous = OFF", nil); err != nil {
			_ = conn.Close()
			entry.err = fmt.Errorf("disable sync for schema %d fixture: %w", version, err)
			return
		}
		if wal {
			if err := sqlitex.ExecuteTransient(conn, "PRAGMA journal_mode = WAL", nil); err != nil {
				_ = conn.Close()
				entry.err = fmt.Errorf("set WAL for schema %d fixture: %w", version, err)
				return
			}
		}
		schema := dbSchema
		if version < len(dbSchema.Migrations) {
			schema = frozenSchema(version)
		}
		if err := sqlitemigration.Migrate(context.Background(), conn, schema); err != nil {
			_ = conn.Close()
			entry.err = fmt.Errorf("migrate schema %d fixture: %w", version, err)
			return
		}
		if err := conn.Close(); err != nil {
			entry.err = fmt.Errorf("close schema %d fixture: %w", version, err)
			return
		}
		data, err := os.ReadFile(dbPath)
		if err != nil {
			entry.err = fmt.Errorf("read schema %d fixture: %w", version, err)
			return
		}
		entry.data = data
	})
	return entry.data, entry.err
}

// writeCachedSchemaDB writes an isolated copy of the cached base-version
// database to path. When wal is true the database file is in WAL mode,
// checkpointed and without -wal/-shm sidecars.
func writeCachedSchemaDB(t testing.TB, path string, version int, wal bool) {
	t.Helper()
	data, err := cachedSchemaDBBytes(version, wal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write cached schema %d fixture to %s: %v", version, path, err)
	}
}

// openCachedSchemaConn copies the cached base-version database to path and
// opens a read-write SQLite connection on it. When fastSync is true, it sets
// connection-local PRAGMA synchronous=OFF so test-only raw SQL seeding and
// constraint probes do not pay an fsync per statement.
func openCachedSchemaConn(t testing.TB, path string, version int, wal, fastSync bool) *sqlite.Conn {
	t.Helper()
	writeCachedSchemaDB(t, path, version, wal)
	conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite, sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("open cached schema %d fixture at %s: %v", version, path, err)
	}
	if fastSync {
		if err := sqlitex.ExecuteTransient(conn, "PRAGMA synchronous = OFF", nil); err != nil {
			_ = conn.Close()
			t.Fatalf("disable sync on fixture conn %s: %v", path, err)
		}
	}
	return conn
}

// copySQLiteFile copies a closed, checkpointed SQLite database file from src
// to dst so sibling subtests can each own an isolated copy of a seeded fixture.
func copySQLiteFile(t testing.TB, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read fixture %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", dst, err)
	}
}
