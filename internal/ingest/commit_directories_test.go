package ingest

import (
	"testing"
)

func TestResolveCommitDirectories(t *testing.T) {
	t.Parallel()
	line := `{"command":"cd repo-a && git commit -m a"} {"command":"cd /srv/repo-b && git commit -m b"} {"command":"cd .. && git commit -m c"}`
	got := resolveCommitDirectories([]byte(line), "/home/user/workspace")
	want := []string{"/home/user", "/home/user/workspace/repo-a", "/srv/repo-b"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("resolveCommitDirectories = %q, want %q", got, want)
		}
	}
}

func TestDedupeCommitInfosPrefersRepository(t *testing.T) {
	t.Parallel()
	commits := []CommitInfo{
		{Hash: "aaa", Message: "same commit", Repository: ""},
		{Hash: "aaa", Message: "same commit", Repository: "git.example.com/org/repo"},
		{Hash: "bbb", Message: "other", Repository: ""},
	}
	deduped := dedupeCommitInfos(commits)
	if len(deduped) != 2 {
		t.Fatalf("dedupeCommitInfos kept %d commits, want 2", len(deduped))
	}
	if deduped[0].Repository == "" {
		t.Errorf("the repository-carrying record was dropped, want it kept over the bare one")
	}
}

func TestSingleCommitRepository(t *testing.T) {
	t.Parallel()
	if _, only := singleCommitRepository(nil); only {
		t.Errorf("no commits: adoption must not fire")
	}
	if _, only := singleCommitRepository([]CommitInfo{{Hash: "a", Repository: ""}}); only {
		t.Errorf("a commit without a repository must not be adopted")
	}
	repo, only := singleCommitRepository([]CommitInfo{{Hash: "a", Repository: "r1"}})
	if !only || repo != "r1" {
		t.Errorf("single repository = (%q, %v), want (r1, true)", repo, only)
	}
	if _, only := singleCommitRepository([]CommitInfo{{Hash: "a", Repository: "r1"}, {Hash: "b", Repository: "r2"}}); only {
		t.Errorf("two repositories must not be adopted")
	}
	if _, only := singleCommitRepository([]CommitInfo{{Hash: "a", Repository: "r1"}, {Hash: "b", Repository: ""}}); only {
		t.Errorf("an unattributed commit must block adoption: it belongs to a read of its own")
	}
}

func TestDedupeDiagnosticsCollapsesRepeats(t *testing.T) {
	t.Parallel()
	repeat := DiagnosticEntry{ErrorType: "missing_user_email", Message: "same"}
	diags := dedupeDiagnostics([]DiagnosticEntry{repeat, {ErrorType: "git_failure", Message: "one"}, repeat})
	if len(diags) != 2 {
		t.Fatalf("dedupeDiagnostics kept %d diagnostics, want 2", len(diags))
	}
}
