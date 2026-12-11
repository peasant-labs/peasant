package mock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
)

// TestTranscriptStore_CloseRemovesItsDirectory pins the store's lifetime: it
// lives in one directory under the OS temporary directory while open, and
// Close leaves nothing behind.
func TestTranscriptStore_CloseRemovesItsDirectory(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	transcripts, err := OpenTranscriptStore(context.Background(), NewProvider(), t.TempDir())
	if err != nil {
		t.Fatalf("open the mock transcript store: %v", err)
	}
	open, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || !strings.HasPrefix(open[0].Name(), "peasant-mock-transcripts-") {
		t.Fatalf("while open the temporary directory holds %v, want the store's one directory", open)
	}
	if err := transcripts.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	assertEmptyDirectory(t, tmp, "after Close")
}

// TestOpenTranscriptStore_FailureRemovesItsDirectory pins the error path: a
// mock session the store cannot write fails the open, and the directory it
// made is removed with the store closed.
func TestOpenTranscriptStore_FailureRemovesItsDirectory(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	provider := &Provider{sessions: []ingest.Session{{ID: "sess_unregisteredharness", Harness: "no-such-harness"}}}
	transcripts, err := OpenTranscriptStore(context.Background(), provider, t.TempDir())
	if err == nil {
		_ = transcripts.Close()
		t.Fatal("a mock session with an unregistered harness opened the store; want the open to fail")
	}
	if !strings.Contains(err.Error(), "HarvesterVersionRegistry") {
		t.Fatalf("open failed for another reason: %v", err)
	}
	assertEmptyDirectory(t, tmp, "after a failed open")
}

// TestOpenTranscriptStore_RefusesTheDataDirectory pins where the store may
// live: with the temporary directory inside the real data directory, the open
// fails and writes nothing there.
func TestOpenTranscriptStore_RefusesTheDataDirectory(t *testing.T) {
	data := t.TempDir()
	tmp := filepath.Join(data, "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	transcripts, err := OpenTranscriptStore(context.Background(), NewProvider(), data)
	if err == nil {
		_ = transcripts.Close()
		t.Fatal("the store opened in a temporary directory inside the data directory; want the open refused")
	}
	if !strings.Contains(err.Error(), "lies inside the data directory") {
		t.Fatalf("open failed for another reason: %v", err)
	}
	assertEmptyDirectory(t, tmp, "after a refused open")
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	assertEmptyDirectory(t, data, "after a refused open")
}

func assertEmptyDirectory(t *testing.T, dir, when string) {
	t.Helper()
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("%s the temporary directory still holds %v", when, left)
	}
}
