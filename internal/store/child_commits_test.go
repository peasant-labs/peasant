package store_test

import (
	"context"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

// TestStore_ChildCommitSessions answers the ingest child-commit roll-up pass:
// the stored children of one parent come back with the canonical remote each
// child's project resolved, so a parent can merge a child's commits with the
// repository they belong to.
func TestStore_ChildCommitSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)

	projectHash := string(testutil.TestProjectHash)
	// projects.canonical_remote stores the normalized remote form.
	remote := testutil.TestGitRemote
	var normalizedRemote string
	if n, err := ingest.NormalizeRemoteURL(remote); err == nil {
		normalizedRemote = n
	} else {
		t.Fatalf("normalize fixture remote %q: %v", remote, err)
	}
	parent := makeStoreEntry(t, testutil.TestSessionUUID, projectHash, "rollup-host", defaults.HarnessClaudeCode, 1000, 1, 1)
	childID := "44444444-4444-4444-8444-444444444444"
	child := makeStoreEntry(t, childID, projectHash, "rollup-host", defaults.HarnessClaudeCode, 1100, 1, 1)
	child.Metadata.Git.Remote = &remote
	child.Metadata.ParentUUID = func() *ingest.SessionID {
		id := ingest.SessionID(testutil.TestSessionUUID)
		return &id
	}()
	if err := database.InsertSessions(ctx, []ingest.StoreEntry{parent, child}); err != nil {
		t.Fatalf("InsertSessions: %v", err)
	}

	children, err := database.ChildCommitSessions(ctx, ingest.SessionID(testutil.TestSessionUUID))
	if err != nil {
		t.Fatalf("ChildCommitSessions: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("ChildCommitSessions returned %d children, want 1", len(children))
	}
	if children[0].SessionID.String() != childID {
		t.Errorf("child session id = %s, want %s", children[0].SessionID, childID)
	}
	if children[0].Remote != normalizedRemote {
		t.Errorf("child remote = %q, want %q", children[0].Remote, normalizedRemote)
	}

	// A parent with no stored children reads as an empty answer, not an error.
	orphans, err := database.ChildCommitSessions(ctx, ingest.SessionID("55555555-5555-4555-8555-555555555555"))
	if err != nil {
		t.Fatalf("ChildCommitSessions (no children): %v", err)
	}
	if len(orphans) != 0 {
		t.Fatalf("ChildCommitSessions returned %d children for a childless parent, want 0", len(orphans))
	}
}

// TestStore_MergeSessionCommits_RecordsRepository checks that a roll-up merge
// (the append-only path) stores the repository a commit was recorded against
// alongside its hash, so the publication associations name the repository.
func TestStore_MergeSessionCommits_RecordsRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)

	entry := makeStoreEntry(t, testutil.TestSessionUUID, string(testutil.TestProjectHash), "rollup-host", defaults.HarnessClaudeCode, 1000, 1, 1)
	if err := database.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
		t.Fatalf("InsertSessions: %v", err)
	}

	repository := "git.example.com/org/repo"
	commit := ingest.CommitInfo{Hash: "abc123", Message: "fix the bug", AuthorEmail: testutil.TestEmail, Repository: repository}
	if err := database.MergeSessionCommits(ctx, ingest.SessionID(testutil.TestSessionUUID), []ingest.CommitInfo{commit}); err != nil {
		t.Fatalf("MergeSessionCommits: %v", err)
	}
	commits, err := database.ListSessionCommits(ctx, ingest.SessionID(testutil.TestSessionUUID))
	if err != nil {
		t.Fatalf("ListSessionCommits: %v", err)
	}
	if len(commits) != 1 || commits[0].Repository != repository {
		t.Fatalf("stored commits = %+v, want one commit with repository %q", commits, repository)
	}
}
