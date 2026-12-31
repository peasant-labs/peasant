package ingest

import (
	"context"
	"errors"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Per-directory commit evidence.
//
// A session can record work in a repository other than the one it ran in: the
// workspace guide has agents work from a workspace root and commit inside a
// repository's worktree through tool calls such as `cd <dir> && git commit`
// and `git -C <dir> commit`. The session's own directory answers for itself
// only (ResolveGitRemote never adopts a parent directory's repository), so
// detection reads the working directory each git-commit command names and
// queries every distinct repository it can place: each commit is recorded with
// the canonical repository it belongs to (CommitInfo.Repository), empty when
// that is the session's own git_remote.
//
// Like CommandParser, the extraction is intentionally coarse: it scans the
// transcript bytes for the two command shapes and does not reconstruct tool
// calls. A directory it cannot place (no usable remote of its own) contributes
// nothing — a repository with no remote has no canonical identity to record.

var (
	// commitCDDirectoryRe matches `cd <dir> &&` with the directory quoted or
	// bare; the caller checks the rest of the command line for a git commit.
	// The command may open a JSON string value or a quoted argument, so a
	// quote may stand where a shell metacharacter would, and a shell quote
	// inside a JSON string value arrives backslash-escaped.
	commitCDDirectoryRe = regexp.MustCompile(`(?:\A|["'(]|[;&|]\s*|\s)cd\s+(?:\\?"((?:[^"\\]|\\.)*)\\?"|'([^']+)'|([^\s&|;]+))\s*&&`)
	// commitDashCDirectoryRe matches `git -C <dir>` followed by git's global
	// options and the commit subcommand, quoted or bare. Only option tokens
	// (and their values) may appear between the directory and `commit`.
	commitDashCDirectoryRe = regexp.MustCompile(`\bgit\s+-C\s+(?:\\?"((?:[^"\\]|\\.)*)\\?"|'([^']+)'|(\S+))\s+(?:(?:-{1,2}[\w-]+(?:=[^\s&|;]+|\s+\S+)?\s+)*)commit\b`)
	// commitCommandRe is the git-commit occurrence the `cd` form looks for
	// after the directory change.
	commitCommandRe = regexp.MustCompile(`\bgit\s+commit\b`)
)

// commitCommandDirectories returns the distinct working directories the
// transcript's git-commit commands name, in the order first seen. The raw
// forms are returned: paths may still carry quotes, JSON string escapes, or be
// relative to the session's working directory.
func commitCommandDirectories(data []byte) []string {
	var directories []string
	seen := make(map[string]struct{})
	add := func(dir string) {
		if dir == "" {
			return
		}
		if _, duplicate := seen[dir]; duplicate {
			return
		}
		seen[dir] = struct{}{}
		directories = append(directories, dir)
	}
	for _, match := range commitDashCDirectoryRe.FindAllSubmatch(data, -1) {
		add(unescapeShellPath(match[1], match[2], match[3]))
	}
	for _, loc := range commitCDDirectoryRe.FindAllSubmatchIndex(data, -1) {
		dir := unescapeShellPath(submatch(data, loc, 1), submatch(data, loc, 2), submatch(data, loc, 3))
		// The `cd` form names the working directory only when a git commit
		// follows in the same command: the rest of the line after the change.
		lineEnd := slices.Index(data[loc[1]:], '\n')
		var rest []byte
		if lineEnd < 0 {
			rest = data[loc[1]:]
		} else {
			rest = data[loc[1] : loc[1]+lineEnd]
		}
		if commitCommandRe.Match(rest) {
			add(dir)
		}
	}
	return directories
}

// submatch returns the bytes of the zero-based submatch index, or nil when the
// group did not participate.
func submatch(data []byte, loc []int, index int) []byte {
	start, end := loc[2*index], loc[2*index+1]
	if start < 0 || end < start {
		return nil
	}
	return data[start:end]
}

// unescapeShellPath renders one captured shell argument: it drops the quotes
// the capture may still carry and resolves the JSON string escapes the
// transcript bytes hold (a path separator arrives as `\\`, a quote as `\"`).
func unescapeShellPath(doubleQuoted, singleQuoted, bare []byte) string {
	switch {
	case doubleQuoted != nil:
		return unescapeJSONString(string(doubleQuoted))
	case singleQuoted != nil:
		return string(singleQuoted)
	default:
		// A bare token inside a JSON string cannot contain a quote; it can
		// still carry escaped separators.
		return unescapeJSONString(string(bare))
	}
}

// unescapeJSONString resolves the escape sequences a JSON string value writes,
// for a value that has already been cut out of its quotes.
func unescapeJSONString(value string) string {
	if !strings.ContainsRune(value, '\\') {
		return value
	}
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' || i+1 >= len(value) {
			out.WriteByte(value[i])
			continue
		}
		i++
		switch value[i] {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		default:
			// \\, \", \/ and any other escaped byte keep the escaped byte
			// itself.
			out.WriteByte(value[i])
		}
	}
	return out.String()
}

// resolveCommitDirectories cleans the raw evidence directories into absolute
// paths a git resolver can answer: a relative directory is resolved against
// the session's own working directory, because that is where the tool call
// ran. The result is deduplicated and sorted, so detection visits a stable
// order on every replay.
func resolveCommitDirectories(data []byte, sessionDirectory string) []string {
	resolved := make([]string, 0, 4)
	for _, dir := range commitCommandDirectories(data) {
		if dir == "~" || strings.HasPrefix(dir, "~/") {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				if dir == "~" {
					dir = home
				} else {
					dir = filepath.Join(home, dir[2:])
				}
			}
		} else if !strings.HasPrefix(dir, "/") && !strings.Contains(dir, ":") && sessionDirectory != "" {
			dir = sessionDirectory + string(filepath.Separator) + dir
		}
		if dir = filepath.Clean(dir); dir == "" || dir == "." {
			continue
		}
		if !slices.Contains(resolved, dir) {
			resolved = append(resolved, dir)
		}
	}
	slices.Sort(resolved)
	return resolved
}

// detectCommitsAcrossRepositories runs commit detection for one session across
// every repository the transcript's git-commit commands name.
//
// The session's own repository (repoPath) is read first, exactly as
// CommitDetector.LayeredDetection does. Each additional directory the evidence
// names is then answered for itself with ResolveGitRemoteURL — a directory's
// own remote is used, never a parent's — and read with the same timestamp
// window. A directory with no usable remote contributes nothing: without a
// canonical identity there is nothing to record a commit against. Directories
// whose remote matches the session's own remote under NormalizeRemoteForMatch
// are skipped too: the main read already covers that repository's worktrees.
//
// Every commit from a directory other than the session's working repository is
// stamped with that directory's remote (CommitInfo.Repository); commits from
// the session's own repository carry an empty Repository, meaning "the
// enclosing metadata defines the remote".
//
// When the session itself has no remote and the evidence places commits in
// exactly one repository — and nowhere else — that remote is adopted as the
// session's GitContext.Remote and returned as adoptedRemote; the commit
// records stop carrying it because the enclosing metadata now defines it. A
// session with evidence in several repositories keeps an empty remote and
// relies on the per-commit values. Adoption never runs when timestamp
// detection already returned commits with an empty Repository: those belong to
// a repository read that did resolve, and claiming them for the adopted remote
// would mislabel them.
//
// Non-fatal like LayeredDetection: a transcript that cannot be read falls back
// to timestamp-only detection for the session's own repository plus a
// diagnostic; a directory whose git read fails yields a diagnostic and no
// commits from that directory.
func detectCommitsAcrossRepositories(
	ctx context.Context,
	detector *CommitDetector,
	resolver GitResolver,
	repoPath string,
	sessionRemote string,
	sessionDirectory string,
	start, end time.Time,
	transcriptPath string,
) (commits []CommitInfo, adoptedRemote string, diags []DiagnosticEntry) {
	// Per-directory attribution needs a resolver that can answer for the named
	// directories; without one the session's own repository is all that can be
	// read, so keep the layered behavior.
	if resolver == nil {
		commits, diags = detector.LayeredDetection(ctx, repoPath, start, end, transcriptPath)
		return commits, "", diags
	}

	// Command parsing — both commit validation and working-directory
	// extraction — only runs on a provider transcript, exactly as
	// LayeredDetection scopes it. With no transcript path the evidence is
	// not a parsed transcript (DB/WAL/SHM paths never reach parsing), so
	// keep the timestamp-only fallback.
	if transcriptPath == "" {
		commits, diags = detector.TimestampDetection(ctx, repoPath, start, end)
		return commits, "", diags
	}

	data, readErr := detector.transcripts.ReadTranscript(ctx, transcriptPath)
	if readErr != nil {
		// Same non-fatal fallback as LayeredDetection: timestamp-only
		// results for the session's own repository.
		candidates, diags := detector.TimestampDetection(ctx, repoPath, start, end)
		errorType := "transcript_read_failed"
		if errors.Is(readErr, context.DeadlineExceeded) {
			errorType = "transcript_read_timeout"
		}
		diags = append(diags, DiagnosticEntry{
			ErrorType:   errorType,
			Location:    "commit_detector.LayeredDetection",
			Message:     fmt.Sprintf("command parsing skipped: %v", readErr),
			Remediation: "transcript may be on a slow or network filesystem; timestamp-only results returned",
		})
		return candidates, "", diags
	}

	// The session's own repository first, then each named directory.
	candidates, diags := detector.TimestampDetection(ctx, repoPath, start, end)
	var parser *CommandParser
	var main []CommitInfo
	if data != nil {
		parser = newCommandParser()
		main = parser.ValidateCommits(data, candidates)
	} else {
		main = candidates
	}

	merged := main
	for _, dir := range resolveCommitDirectories(data, sessionDirectory) {
		if sameCommitDirectory(dir, repoPath) {
			continue
		}
		remote := ResolveGitRemoteURL(ctx, resolver, dir, "", "")
		if remote == "" {
			// The directory answers for itself and has no remote: no
			// canonical repository to record commits against.
			continue
		}
		if sessionRemote != "" && NormalizeRemoteForMatch(remote) == NormalizeRemoteForMatch(sessionRemote) {
			// The main repository read already covers this repository's
			// worktrees.
			continue
		}
		dirCommits, dirDiags := detector.TimestampDetection(ctx, dir, start, end)
		if parser != nil {
			dirCommits = parser.ValidateCommits(data, dirCommits)
		}
		diags = append(diags, dirDiags...)
		for i := range dirCommits {
			dirCommits[i].Repository = remote
		}
		merged = append(merged, dirCommits...)
	}
	merged = dedupeCommitInfos(merged)
	diags = dedupeDiagnostics(diags)

	if sessionRemote == "" {
		if adopted, only := singleCommitRepository(merged); only {
			adoptedRemote = adopted
			for i := range merged {
				if merged[i].Repository == adopted {
					merged[i].Repository = ""
				}
			}
		}
	}
	return merged, adoptedRemote, diags
}

// sameCommitDirectory reports whether two paths name the same directory.
func sameCommitDirectory(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// dedupeCommitInfos collapses commits recorded more than once (the same commit
// object read from the session's repository and from a worktree directory of
// it). The record that carries a Repository wins: it is the more specific
// attribution.
func dedupeCommitInfos(commits []CommitInfo) []CommitInfo {
	if len(commits) < 2 {
		return commits
	}
	index := make(map[string]int, len(commits))
	deduped := make([]CommitInfo, 0, len(commits))
	for _, commit := range commits {
		if i, seen := index[commit.Hash]; seen {
			if deduped[i].Repository == "" && commit.Repository != "" {
				deduped[i] = commit
			}
			continue
		}
		index[commit.Hash] = len(deduped)
		deduped = append(deduped, commit)
	}
	return deduped
}

// dedupeDiagnostics collapses identical diagnostics. Timestamp detection runs
// once per directory, so a missing user email would otherwise be reported once
// per repository instead of once per session.
func dedupeDiagnostics(diags []DiagnosticEntry) []DiagnosticEntry {
	if len(diags) < 2 {
		return diags
	}
	seen := make(map[DiagnosticEntry]struct{}, len(diags))
	deduped := make([]DiagnosticEntry, 0, len(diags))
	for _, diag := range diags {
		if _, duplicate := seen[diag]; duplicate {
			continue
		}
		seen[diag] = struct{}{}
		deduped = append(deduped, diag)
	}
	return deduped
}

// singleCommitRepository reports the one distinct non-empty repository the
// commits carry, if there is exactly one and no commit is left without a
// repository (an unattributed commit belongs to a repository read of its own,
// and adopting a remote over it would mislabel it).
func singleCommitRepository(commits []CommitInfo) (repository string, only bool) {
	for _, commit := range commits {
		if commit.Repository == "" {
			return "", false
		}
		if repository != "" && repository != commit.Repository {
			return "", false
		}
		repository = commit.Repository
	}
	return repository, repository != ""
}

// detectSessionCommitsAcrossLanes runs user-email lookup and per-directory
// commit detection for one session across the native, retained-input, and
// refresh lanes. When adoptOnMeta is true, detected commits, adopted remote,
// and warnings are recorded on meta; when false (the refresh lane),
// adoptedRemote is preserved on each commit with an empty Repository instead
// of mutating meta.
func (p *Pipeline) detectSessionCommitsAcrossLanes(
	ctx context.Context,
	meta *UnifiedMetadata,
	repoPath string,
	transcriptPath string,
	reader CommitTranscriptReader,
	adoptOnMeta bool,
) ([]CommitInfo, []DiagnosticEntry) {
	userEmail := ""
	if p.git != nil {
		emailCtx, emailCancel := context.WithTimeout(ctx, commitRefreshEmailTimeout)
		userEmail, _ = p.git.UserEmail(emailCtx)
		emailCancel()
	}
	if meta.ModelHarness == HarnessClaudeCode {
		if reader == nil {
			reader = osCommitTranscriptReader{}
		}
		reader = claudeConversationReader{transcripts: reader}
	}
	detector := newCommitDetectorWithReader(p.gitAnalyzer, userEmail, reader)
	sessionRemote := ""
	if meta.Git.Remote != nil {
		sessionRemote = *meta.Git.Remote
	}
	commits, adoptedRemote, diags := detectCommitsAcrossRepositories(
		ctx, detector, p.git, repoPath, sessionRemote, meta.CWD,
		time.UnixMilli(meta.Timestamp.Start), time.UnixMilli(meta.Timestamp.End),
		transcriptPath,
	)
	if adoptOnMeta {
		meta.Git.Commits = commits
		if adoptedRemote != "" {
			meta.Git.Remote = &adoptedRemote
		}
		// A refresh starts from the stored metadata, which has the warnings of
		// the last run. The same one again would make the session look changed.
		for _, diag := range diags {
			if !slices.Contains(meta.Diagnostics.Warnings, diag) {
				meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, diag)
			}
		}
	} else if adoptedRemote != "" {
		// Detection clears CommitInfo.Repository when it adopts a single
		// repository for an empty-remote session, expecting the extraction
		// path to write adoptedRemote to the session's metadata. Refresh does
		// not rewrite session metadata, so keep the repository on each commit.
		for i := range commits {
			if commits[i].Repository == "" {
				commits[i].Repository = adoptedRemote
			}
		}
	}
	return commits, diags
}
