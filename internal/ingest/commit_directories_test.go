package ingest

import (
	"testing"
)

func TestCommitCommandDirectories(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		line string
		want []string
	}{
		{
			name: "cd then commit in one command",
			line: `{"command":"cd /srv/repo && git add -A && git commit -m \"work\""} unlocking`,
			want: []string{"/srv/repo"},
		},
		{
			name: "quoted cd directory",
			line: `{"command":"cd \"/srv/my repo\" && git commit -m work"}`,
			want: []string{"/srv/my repo"},
		},
		{
			name: "dash c form with global options",
			line: `{"command":"git -C /srv/repo -c core.quotePath=false commit -m work"}`,
			want: []string{"/srv/repo"},
		},
		{
			name: "cd without a commit is not evidence",
			line: `{"command":"cd /srv/repo && git status"}`,
			want: nil,
		},
		{
			name: "git -c option is not the directory form",
			line: `{"command":"git -c commit.gpgsign=false commit -m work"}`,
			want: nil,
		},
		{
			name: "directory is taken once",
			line: `{"command":"cd /srv/repo && git commit -m a"} {"command":"git -C /srv/repo commit -m b"}`,
			want: []string{"/srv/repo"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := commitCommandDirectories([]byte(tc.line))
			if len(got) != len(tc.want) {
				t.Fatalf("commitCommandDirectories = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("commitCommandDirectories = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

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
