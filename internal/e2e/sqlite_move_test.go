package e2e

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// moveSQLiteDatabase checkpoints any unmerged WAL frames into src before moving
// the database (and any lingering WAL/SHM sidecars) to dst. Without this,
// renaming only the main .db file leaves committed schema/rows behind in -wal.
func moveSQLiteDatabase(t *testing.T, src, dst string) {
	t.Helper()

	conn, err := sqlite.OpenConn(src, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open sqlite database %s for checkpoint before move: %v", src, err)
	}
	var busy int
	err = sqlitex.ExecuteTransient(conn, "PRAGMA wal_checkpoint(TRUNCATE)", &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			busy = stmt.ColumnInt(0)
			return nil
		},
	})
	closeErr := conn.Close()
	if err != nil {
		t.Fatalf("checkpoint sqlite database %s before move: %v", src, err)
	}
	if busy != 0 {
		t.Fatalf("checkpoint sqlite database %s before move: wal_checkpoint(TRUNCATE) reported busy=%d", src, busy)
	}
	if closeErr != nil {
		t.Fatalf("close sqlite database %s after checkpoint: %v", src, closeErr)
	}

	if err := os.Rename(src, dst); err != nil {
		t.Fatalf("move sqlite database %s to %s: %v", src, dst, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Rename(src+suffix, dst+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("move sqlite sidecar %s to %s: %v", src+suffix, dst+suffix, err)
		}
	}
}

// removeSQLiteDatabase removes a SQLite database file and any -wal/-shm sidecars.
func removeSQLiteDatabase(t *testing.T, path string) {
	t.Helper()

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove sqlite database %s: %v", path, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("remove sqlite sidecar %s: %v", path+suffix, err)
		}
	}
}

func TestMoveSQLiteDatabasePreservesUncheckpointedWAL(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	seedDir := filepath.Join(dir, "seed")
	brokenDir := filepath.Join(dir, "broken")
	fixedDir := filepath.Join(dir, "fixed")
	for _, d := range []string{seedDir, brokenDir, fixedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("create test dir %s: %v", d, err)
		}
	}

	seedDB := filepath.Join(seedDir, "peasant.db")
	writer, err := sqlite.OpenConn(seedDB, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("open writer conn: %v", err)
	}
	reader, err := sqlite.OpenConn(seedDB, sqlite.OpenReadOnly)
	if err != nil {
		_ = writer.Close()
		t.Fatalf("open reader conn: %v", err)
	}

	for _, stmt := range []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA wal_autocheckpoint = 0",
		"CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT NOT NULL)",
		"INSERT INTO projects (id, name) VALUES (1, 'demo')",
	} {
		if err := sqlitex.ExecuteTransient(writer, stmt, nil); err != nil {
			_ = reader.Close()
			_ = writer.Close()
			t.Fatalf("execute %q: %v", stmt, err)
		}
	}

	// Copy the main file and its WAL/SHM sidecars while the WAL still holds the
	// committed schema and row, then close both seed connections.
	for _, dstDir := range []string{brokenDir, fixedDir} {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			copyFileIfExists(t, seedDB+suffix, filepath.Join(dstDir, "peasant.db"+suffix))
		}
	}
	if err := reader.Close(); err != nil {
		_ = writer.Close()
		t.Fatalf("close reader conn: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer conn: %v", err)
	}

	walInfo, err := os.Stat(filepath.Join(fixedDir, "peasant.db-wal"))
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty peasant.db-wal in snapshot, got err=%v size=%v", err, walInfo)
	}

	// 1. Reproduce the failure mode: renaming only the main file loses the WAL
	//    frames, so ATTACH sees an empty database with no projects table.
	brokenSrc := filepath.Join(brokenDir, "peasant.db")
	brokenDst := brokenSrc + ".ingested-fixture"
	if err := os.Rename(brokenSrc, brokenDst); err != nil {
		t.Fatalf("rename main file only: %v", err)
	}
	if err := attachAndCountProjects(filepath.Join(brokenDir, "dest.db"), brokenDst); err == nil || !strings.Contains(err.Error(), "no such table: ingested.projects") {
		t.Fatalf("expected 'no such table: ingested.projects' when renaming main file without WAL, got: %v", err)
	}

	// 2. Verify the fix: moveSQLiteDatabase checkpoints the WAL before moving,
	//    leaving no stale sidecars at src and preserving all rows in dst.
	fixedSrc := filepath.Join(fixedDir, "peasant.db")
	fixedDst := fixedSrc + ".ingested-fixture"
	moveSQLiteDatabase(t, fixedSrc, fixedDst)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(fixedSrc + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be gone after move, got err=%v", fixedSrc+suffix, err)
		}
	}
	if err := attachAndCountProjects(filepath.Join(fixedDir, "dest.db"), fixedDst); err != nil {
		t.Fatalf("expected attached database after moveSQLiteDatabase to have projects table: %v", err)
	}
	removeSQLiteDatabase(t, fixedDst)
}

func attachAndCountProjects(destPath, ingestedPath string) error {
	conn, err := sqlite.OpenConn(destPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		return fmt.Errorf("open dest: %w", err)
	}
	defer conn.Close()

	if err := sqlitex.ExecuteTransient(conn, "ATTACH DATABASE ? AS ingested", &sqlitex.ExecOptions{Args: []any{ingestedPath}}); err != nil {
		return fmt.Errorf("attach: %w", err)
	}
	var count int
	if err := sqlitex.ExecuteTransient(conn, "SELECT COUNT(*) FROM ingested.projects", &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			count = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("got %d projects, want 1", count)
	}
	return nil
}

func copyFileIfExists(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		t.Fatalf("copy %s to %s: %v", src, dst, err)
	}
}
