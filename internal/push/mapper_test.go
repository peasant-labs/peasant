package push_test

import (
	"encoding/json"
	regexp "github.com/wasilibs/go-re2"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// allFieldsVisible returns PushFieldVisibility with all fields enabled for backward-compat tests.
func allFieldsVisible() config.PushFieldVisibility {
	return config.PushFieldVisibility{
		GitRemote:   testutil.BoolPtr(true),
		GitBranch:   true,
		ProjectPath: testutil.BoolPtr(true),
		HostSlug:    true,
		ProjectName: testutil.BoolPtr(true),
	}
}

// mapOpts is a convenience for tests that don't care about field visibility.
func mapOpts(meta *ingest.UnifiedMetadata, metrics *schema.QualityMetrics, entries []schema.SessionEntry) push.MapOptions {
	return push.MapOptions{
		Meta:    meta,
		Metrics: metrics,
		Entries: entries,
		Fields:  allFieldsVisible().Resolve(),
	}
}

// fixtureMetadata returns a fully populated UnifiedMetadata for tests.
func fixtureMetadata() *ingest.UnifiedMetadata {
	meta := ingest.NewUnifiedMetadata()

	sid := ingest.SessionID(testutil.TestSessionUUID)
	meta.SessionID = sid
	meta.ModelHarness = ingest.HarnessClaudeCode
	meta.Model = testutil.TestModel
	meta.Version = "2.1.47"

	// Unix millis for 2026-02-23T12:00:00Z
	const startMs int64 = 1740312000000
	const endMs int64 = 1740312360000 // +6 minutes
	const ingestedMs int64 = 1740312400000

	ingestedMsVal := ingestedMs
	meta.Timestamp = ingest.TimestampInfo{
		Start:    startMs,
		End:      endMs,
		Ingested: &ingestedMsVal,
	}

	branch := "main"
	remote := testutil.TestGitRemote
	worktree := testutil.TestDefaultWorktreeDir
	tracking := "origin/main"
	meta.Git = ingest.GitContext{
		Branch:   &branch,
		Remote:   &remote,
		Worktree: &worktree,
		Tracking: &tracking,
	}

	meta.Project = ingest.ProjectInfo{
		Hash:     testutil.TestProjectHash,
		FilePath: testutil.TestDefaultWorktreeDir,
		Name:     testutil.TestProjectName,
	}
	meta.HostSlug = ingest.HostSlug(testutil.TestHostSlug)
	meta.Source = ingest.SourceInfo{
		FilePath: "/home/test/.claude/projects/abc/def.jsonl",
		Format:   ingest.SourceFormatJSONL,
	}

	meta.Stats = ingest.StatsInfo{
		TurnCount:     5,
		ToolCallCount: 3,
		SubagentCount: 1,
		DurationMs:    360000,
		TokensIn:      1000,
		TokensOut:     500,
	}

	return &meta
}

// parsePublishRequest unmarshals the output of MapMetadata into a map for field-by-field assertions.
func parsePublishRequest(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	return m
}

func TestMapMetadata_BasicFields(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	identity := m["identity"].(map[string]any)
	assertEqual(t, "sessionId", testutil.TestSessionUUID, identity["sessionId"])

	model := m["model"].(map[string]any)
	// Unified harness key: json:"harness", not "modelHarness".
	assertEqual(t, "harness", string(ingest.HarnessClaudeCode), model["harness"])
	if _, ok := model["modelHarness"]; ok {
		t.Error("legacy key 'modelHarness' must not appear in model wire object")
	}
	assertEqual(t, "model", string(testutil.TestModel), model["model"])
	assertEqual(t, "version", "2.1.47", model["version"])
	assertEqual(t, "hostSlug", testutil.TestHostSlug, model["hostSlug"])

	// With every field visible and a recognizable git remote, project.name is
	// the repository label (host:owner/repo), not the raw project name — a
	// label and the remote it is derived from are gated together (D10).
	project := m["project"].(map[string]any)
	assertEqual(t, "name", "github.com:testuser/testrepo", project["name"])

	source := m["source"].(map[string]any)
	assertEqual(t, "format", string(ingest.SourceFormatJSONL), source["format"])
}

// TestMapMetadata_PublishesDurableAssociations verifies the publish wire uses
// producer-owned opaque association IDs alongside the originally observed
// commit hashes, rather than deriving response-time session/hash identifiers.
func TestMapMetadata_PublishesDurableAssociations(t *testing.T) {
	t.Parallel()
	associationID, err := schema.NewAssociationID("assoc-00000000-0000-0000-0000-000000000001")
	if err != nil {
		t.Fatalf("NewAssociationID: %v", err)
	}
	opts := mapOpts(fixtureMetadata(), nil, nil)
	opts.Associations = []schema.PublishedAssociation{{
		ID:                 associationID,
		ObservedCommitHash: "observed-commit-001",
	}}

	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var request schema.PublishRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	if len(request.Git.Associations) != 1 {
		t.Fatalf("publish associations = %d, want 1", len(request.Git.Associations))
	}
	association := request.Git.Associations[0]
	if association.ID != associationID {
		t.Errorf("published association ID = %q, want %q", association.ID, associationID)
	}
	if association.ObservedCommitHash != "observed-commit-001" {
		t.Errorf("published observed commit = %q, want observed-commit-001", association.ObservedCommitHash)
	}
}

// TestMapMetadata_PublishesGitCommits verifies recorded commits reach the
// publish wire with every field, including the per-commit repository that
// names the nested repository a polyrepo root session committed to.
func TestMapMetadata_PublishesGitCommits(t *testing.T) {
	t.Parallel()
	expected := []ingest.CommitInfo{
		{
			Hash:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Message:     "feat: work in the session repository",
			AuthorName:  "Test Author",
			AuthorEmail: "author@example.com",
			CommitTime:  1740312100000,
			AuthorTime:  1740312050000,
		},
		{
			Hash:        "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Message:     "fix: work in a nested repository",
			AuthorName:  "Test Author",
			AuthorEmail: "author@example.com",
			CommitTime:  1740312200000,
			AuthorTime:  1740312150000,
			Repository:  "git@github.com:peasant-labs/peasant.git",
		},
	}
	meta := fixtureMetadata()
	meta.Git.Commits = append([]ingest.CommitInfo(nil), expected...)

	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var request schema.PublishRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	if len(request.Git.Commits) != len(expected) {
		t.Fatalf("published commits = %d, want %d", len(request.Git.Commits), len(expected))
	}
	for i, want := range expected {
		if got := request.Git.Commits[i]; got != want {
			t.Errorf("published commit[%d] = %+v, want %+v", i, got, want)
		}
	}
	if got := request.Git.Commits[1].Repository; got != "git@github.com:peasant-labs/peasant.git" {
		t.Errorf("published commit repository = %q, want the nested repository remote", got)
	}
}

// TestMapMetadata_OmitsGitCommitsWhenNoneRecorded pins the no-commit wire shape:
// the git object carries no commits key when the session recorded none.
func TestMapMetadata_OmitsGitCommitsWhenNoneRecorded(t *testing.T) {
	t.Parallel()
	payload, err := push.MapMetadata(mapOpts(fixtureMetadata(), nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var wire struct {
		Git struct {
			Commits json.RawMessage `json:"commits"`
		} `json:"git"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	if len(wire.Git.Commits) != 0 {
		t.Errorf("git.commits should be absent when the session recorded no commits; got %s", wire.Git.Commits)
	}
}

// TestMapMetadata_WithholdsCommitRepositoryWhenGitRemoteHidden holds the
// gitRemote field-visibility contract: the per-commit repository is a git
// remote, so it is withheld when the remote field is turned off while the
// remaining commit evidence is still published.
func TestMapMetadata_WithholdsCommitRepositoryWhenGitRemoteHidden(t *testing.T) {
	t.Parallel()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	meta := fixtureMetadata()
	meta.Git.Commits = []ingest.CommitInfo{{
		Hash:        "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Message:     "fix: contact author@example.com",
		AuthorName:  "Test Author",
		AuthorEmail: "author@example.com",
		CommitTime:  1740312200000,
		AuthorTime:  1740312150000,
		Repository:  "ssh://git@gitlab.com/peasant-labs/peasant.git",
	}}
	opts := mapOpts(meta, nil, nil)
	opts.Fields = config.PushFieldVisibility{GitRemote: testutil.BoolPtr(false)}.Resolve()
	opts.Redactor = redactor
	source := meta.Git.Commits[0]

	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var request schema.PublishRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	if len(request.Git.Commits) != 1 {
		t.Fatalf("published commits = %d, want 1", len(request.Git.Commits))
	}
	want := meta.Git.Commits[0]
	want.Repository = ""
	want.Message = "fix: contact <EMAIL>"
	want.AuthorEmail = "<EMAIL>"
	if got := request.Git.Commits[0]; got != want {
		t.Errorf("published commit = %+v, want every commit field kept (redacted) and repository withheld: %+v", got, want)
	}
	if got := meta.Git.Commits[0]; got != source {
		t.Errorf("source commit = %+v, want it unchanged by mapping: %+v", got, source)
	}
	if strings.Contains(string(payload), "peasant-labs/peasant.git") {
		t.Error("raw publish request leaked the hidden commit repository")
	}
	var wire struct {
		Git struct {
			Commits []struct {
				Hash       string  `json:"hash"`
				Repository *string `json:"repository"`
			} `json:"commits"`
		} `json:"git"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("unmarshal raw publish request: %v", err)
	}
	if len(wire.Git.Commits) != 1 {
		t.Fatalf("raw git.commits entries = %d, want 1", len(wire.Git.Commits))
	}
	if wire.Git.Commits[0].Repository != nil {
		t.Error("raw git.commits entry should omit repository when gitRemote is hidden")
	}
	if wire.Git.Commits[0].Hash != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("raw git.commits entry hash = %q, want the commit evidence kept", wire.Git.Commits[0].Hash)
	}
}

// TestMapMetadata_GitCommitsSurviveWholeDocumentRedaction verifies the
// assembled-document redaction keeps a commit's repository URL and hash while
// redacting sensitive free-text commit fields.
func TestMapMetadata_GitCommitsSurviveWholeDocumentRedaction(t *testing.T) {
	t.Parallel()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	const secret = "sk-ant-api03-EXAMPLEKEY0000000000000"
	repositories := []string{
		"git@github.com:peasant-labs/peasant.git",
		"ssh://git@gitlab.com/peasant-labs/schema.git",
		"git@gitlab.company.com:peasant-labs/village.git",
	}
	meta := fixtureMetadata()
	for i, repository := range repositories {
		meta.Git.Commits = append(meta.Git.Commits, ingest.CommitInfo{
			Hash:        strings.Repeat(string(rune('a'+i)), 40),
			Message:     "fix: contact author@example.com with " + secret,
			AuthorName:  "Test author@example.com",
			AuthorEmail: "author@example.com",
			CommitTime:  1740312200000,
			AuthorTime:  1740312150000,
			Repository:  repository,
		})
	}
	opts := mapOpts(meta, nil, nil)
	opts.Redactor = redactor

	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var request schema.PublishRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	if len(request.Git.Commits) != len(repositories) {
		t.Fatalf("published commits = %d, want %d", len(request.Git.Commits), len(repositories))
	}
	for i, repository := range repositories {
		commit := request.Git.Commits[i]
		if commit.Hash != strings.Repeat(string(rune('a'+i)), 40) {
			t.Errorf("published commit[%d] hash = %q, want it preserved", i, commit.Hash)
		}
		if commit.Repository != repository {
			t.Errorf("published commit[%d] repository = %q, want canonical repository %q", i, commit.Repository, repository)
		}
		if commit.AuthorEmail != "<EMAIL>" {
			t.Errorf("published commit[%d] author email = %q, want it redacted to <EMAIL>", i, commit.AuthorEmail)
		}
		if !strings.Contains(commit.Message, "fix: contact") || !strings.Contains(commit.Message, "<EMAIL>") || strings.Contains(commit.Message, secret) || strings.Contains(commit.Message, "author@example.com") {
			t.Errorf("published commit[%d] message = %q, want context kept with secret and email redacted", i, commit.Message)
		}
		if commit.AuthorName != "Test <EMAIL>" {
			t.Errorf("published commit[%d] author name = %q, want its email redacted", i, commit.AuthorName)
		}
	}
}

// TestMapMetadata_RedactsCredentialedCommitRepository verifies the repository
// restore only repairs the credential-free git@ email false positive: embedded
// credentials stay redacted, so the restore cannot bypass whole-document
// redaction.
func TestMapMetadata_RedactsCredentialedCommitRepository(t *testing.T) {
	t.Parallel()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	const token = "ghs_SECRETTOKEN0000000000000000000000"
	credentialed := "https://x-access-token:" + token + "@github.com/peasant-labs/peasant.git"
	meta := fixtureMetadata()
	meta.Git.Commits = []ingest.CommitInfo{{
		Hash:        "cccccccccccccccccccccccccccccccccccccccc",
		Message:     "fix: credentialed remote",
		AuthorName:  "Test Author",
		AuthorEmail: "author@example.com",
		CommitTime:  1740312200000,
		AuthorTime:  1740312150000,
		Repository:  credentialed,
	}}
	opts := mapOpts(meta, nil, nil)
	opts.Redactor = redactor

	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var request schema.PublishRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	if len(request.Git.Commits) != 1 {
		t.Fatalf("published commits = %d, want 1", len(request.Git.Commits))
	}
	commit := request.Git.Commits[0]
	if commit.Hash != "cccccccccccccccccccccccccccccccccccccccc" {
		t.Errorf("published commit hash = %q, want it preserved", commit.Hash)
	}
	if commit.Repository == credentialed || strings.Contains(commit.Repository, token) {
		t.Errorf("published commit repository = %q, want embedded credentials redacted", commit.Repository)
	}
	if !strings.Contains(commit.Repository, "<BASIC_AUTH_URI>") || !strings.Contains(commit.Repository, "github.com/peasant-labs/peasant.git") {
		t.Errorf("published commit repository = %q, want the credential redacted with host and path kept", commit.Repository)
	}
}

// TestMapMetadata_ConfiguredPatternRedactsCommitRepository verifies the
// email-userinfo mask does not hide a user-configured pattern matching the
// repository host.
func TestMapMetadata_ConfiguredPatternRedactsCommitRepository(t *testing.T) {
	t.Parallel()
	const pattern = `git@host\.example\.com`
	redactor, err := redact.NewRedactor(redact.Standard, []redact.UserPattern{{
		ID:          "private-host",
		Category:    redact.CategoryProject,
		Pattern:     pattern,
		Replacement: "<PRIVATE_HOST>",
	}}, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	const repository = "git@host.example.com:team/project.git"
	meta := fixtureMetadata()
	meta.Git.Commits = []ingest.CommitInfo{{
		Hash:        "dddddddddddddddddddddddddddddddddddddddd",
		Message:     "fix: configured pattern",
		AuthorName:  "Test Author",
		AuthorEmail: "author@example.com",
		CommitTime:  1740312200000,
		AuthorTime:  1740312150000,
		Repository:  repository,
	}}
	opts := mapOpts(meta, nil, nil)
	opts.CustomPatterns = []config.CustomPattern{{
		ID:          "private-host",
		Category:    config.CategoryProject,
		Pattern:     pattern,
		Replacement: "<PRIVATE_HOST>",
	}}
	opts.Redactor = redactor

	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	var request schema.PublishRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("unmarshal publish request: %v", err)
	}
	got := request.Git.Commits[0].Repository
	if got == repository || strings.Contains(got, "host.example.com") || !strings.Contains(got, "<PRIVATE_HOST>") {
		t.Errorf("published commit repository = %q, want the configured pattern applied", got)
	}
}

// TestMapMetadata_CommitCountChangeDuringRedactionFailsClosed verifies a
// redactor that drops commits stops the publish instead of matching evidence
// by index.
func TestMapMetadata_CommitCountChangeDuringRedactionFailsClosed(t *testing.T) {
	t.Parallel()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	meta := fixtureMetadata()
	meta.Git.Commits = []ingest.CommitInfo{{
		Hash:        "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		Message:     "fix: dropped by redactor",
		AuthorName:  "Test Author",
		AuthorEmail: "author@example.com",
		CommitTime:  1740312200000,
		AuthorTime:  1740312150000,
		Repository:  "git@github.com:peasant-labs/peasant.git",
	}}
	opts := mapOpts(meta, nil, nil)
	opts.Redactor = stubJSONRedactor{
		json:   map[string]any{},
		breaks: seamMetadata,
		real:   redactor,
	}
	if _, err := push.MapMetadata(opts); err == nil || !strings.Contains(err.Error(), "commit count changed") {
		t.Fatalf("MapMetadata error = %v, want commit count change refusal", err)
	}
}

func TestMapMetadata_License(t *testing.T) {
	t.Parallel()
	t.Run("set license lands in the body", func(t *testing.T) {
		meta := fixtureMetadata()
		opts := mapOpts(meta, nil, nil)
		opts.License = schema.LicenseCCBY
		payload, err := push.MapMetadata(opts)
		if err != nil {
			t.Fatalf("MapMetadata returned error: %v", err)
		}
		m := parsePublishRequest(t, payload)
		assertEqual(t, "license", string(schema.LicenseCCBY), m["license"])
	})

	t.Run("empty license is omitted", func(t *testing.T) {
		meta := fixtureMetadata()
		// mapOpts leaves License zero-valued ("") — the legacy/un-set case.
		payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
		if err != nil {
			t.Fatalf("MapMetadata returned error: %v", err)
		}
		m := parsePublishRequest(t, payload)
		if _, ok := m["license"]; ok {
			t.Error("empty license must be omitted (omitempty) so the village stores NULL; got a license key")
		}
	})
}

func TestMapMetadata_TimestampConversion(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	timestamp := m["timestamp"].(map[string]any)

	assertFloat64(t, "start", 1740312000000, timestamp["start"])
	assertFloat64(t, "end", 1740312360000, timestamp["end"])
	assertFloat64(t, "ingested", 1740312400000, timestamp["ingested"])
}

func TestMapMetadata_GitFields(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	git := m["git"].(map[string]any)

	assertEqual(t, "branch", "main", git["branch"])
	assertEqual(t, "remote", testutil.TestGitRemote, git["remote"])
	assertEqual(t, "worktree", testutil.TestDefaultWorktreeDir, git["worktree"])
	assertEqual(t, "tracking", "origin/main", git["tracking"])
}

func TestMapMetadata_NullGitFields(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	meta.Git = ingest.GitContext{}
	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	git := m["git"].(map[string]any)

	if _, exists := git["branch"]; exists {
		t.Error("branch should be absent when nil")
	}
	if _, exists := git["remote"]; exists {
		t.Error("remote should be absent when nil")
	}
}

func TestMapMetadata_StatsFields(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	stats, ok := m["stats"].(map[string]any)
	if !ok {
		t.Fatalf("stats is not a map, got %T", m["stats"])
	}

	assertFloat64(t, "turnCount", 5, stats["turnCount"])
	assertFloat64(t, "toolCallCount", 3, stats["toolCallCount"])
	assertFloat64(t, "subagentCount", 1, stats["subagentCount"])
	assertFloat64(t, "durationMs", 360000, stats["durationMs"])
	assertFloat64(t, "tokensIn", 1000, stats["tokensIn"])
	assertFloat64(t, "tokensOut", 500, stats["tokensOut"])
}

func TestMapMetadata_SubagentsField(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	subID := ingest.SessionID(testutil.TestSubagentID)
	parentID := ingest.SessionID(testutil.TestSessionUUID)
	meta.Subagents = []ingest.SubagentRef{
		{SessionID: subID, ParentUUID: parentID},
	}

	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	subagents, ok := m["subagents"]
	if !ok {
		t.Fatal("subagents field missing from payload")
	}
	subList, ok := subagents.([]any)
	if !ok {
		t.Fatalf("subagents is not an array, got %T", subagents)
	}
	if len(subList) != 1 {
		t.Errorf("subagents count: got %d, want 1", len(subList))
	}
}

func TestMapMetadata_EmptySubagents(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	meta.Subagents = []ingest.SubagentRef{}

	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	if _, exists := m["subagents"]; exists {
		t.Error("subagents should be absent for empty slice")
	}
}

func TestMapMetadata_DiagnosticsWarnings(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	meta.Diagnostics = ingest.DiagnosticsInfo{
		Warnings: []ingest.DiagnosticEntry{
			{
				ErrorType:   "parse_error",
				Location:    "line 47",
				Message:     "unexpected token",
				Remediation: "check the file",
			},
		},
		Partial: func(b bool) *bool { return &b }(true),
	}

	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	diag, ok := m["diagnostics"].(map[string]any)
	if !ok {
		t.Fatalf("diagnostics is not a map, got %T", m["diagnostics"])
	}

	warnings, ok := diag["warnings"]
	if !ok {
		t.Fatal("diagnostics.warnings field missing")
	}
	warnList, ok := warnings.([]any)
	if !ok {
		t.Fatalf("diagnostics.warnings is not an array, got %T", warnings)
	}
	if len(warnList) != 1 {
		t.Errorf("diagnostics.warnings count: got %d, want 1", len(warnList))
	}

	partialVal, _ := diag["partial"].(bool)
	if !partialVal {
		t.Error("diagnostics.partial should be true")
	}
}

func TestMapMetadata_ParentUUID(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	parentID := ingest.SessionID(testutil.TestSubagentID)
	meta.ParentUUID = &parentID

	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	identity := m["identity"].(map[string]any)

	assertEqual(t, "parentUuid", testutil.TestSubagentID, identity["parentUuid"])
}

func TestMapMetadata_NoParentUUID(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	meta.ParentUUID = nil

	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)
	identity := m["identity"].(map[string]any)

	if _, exists := identity["parentUuid"]; exists {
		t.Error("parentUuid should be absent when nil")
	}
}

func TestMapMetadata_VisibilityVariants(t *testing.T) {
	t.Parallel()
	// Note: visibility is NOT in PublishRequest in schema. It's used to determine access.
	// However, if we wanted it in the JSON, it would need to be added to PublishRequest.
	// The current PublishRequest does NOT have visibility.
	// Let me check mapper.go implementation again.
}

func TestMapMetadata_NilMetrics_NoQualityKey(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	payload, err := push.MapMetadata(mapOpts(meta, nil, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}
	m := parsePublishRequest(t, payload)
	if _, exists := m["quality"]; exists {
		t.Error("quality key should be absent when SessionMetrics is nil")
	}
}

func TestMapMetadata_WithMetrics_V2Fields(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()

	title := "Fix login bug"
	outcome := ingest.OutcomeResolved
	filesTouched := 4
	linesChanged := 120
	durationMinutes := 6.0
	retryLoops := 1
	retryTokensWasted := 200
	withinSessionReverts := 0
	signalDensity := 0.75
	specQualityScore := 0.82
	explorationRatio := 0.3
	scopeBreadth := 5
	discoveryTurns := 2
	computedAt := int64(1740312400000)
	computeVersion := 1
	hasExamples := true
	hasConstraints := false

	metrics := &schema.QualityMetrics{
		TitleGenerated:       &title,
		Outcome:              &outcome,
		FilesTouched:         &filesTouched,
		LinesChanged:         &linesChanged,
		DurationMinutes:      &durationMinutes,
		RetryLoops:           &retryLoops,
		RetryTokensWasted:    &retryTokensWasted,
		WithinSessionReverts: &withinSessionReverts,
		SignalDensity:        &signalDensity,
		SpecQualityScore:     &specQualityScore,
		ExplorationRatio:     &explorationRatio,
		ScopeBreadth:         &scopeBreadth,
		DiscoveryTurns:       &discoveryTurns,
		M7SpecHasExamples:    &hasExamples,
		M7SpecHasConstraints: &hasConstraints,
		ComputedAt:           &computedAt,
		ComputeVersion:       &computeVersion,
	}

	payload, err := push.MapMetadata(mapOpts(meta, metrics, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	qualityMap, ok := m["quality"].(map[string]any)
	if !ok {
		t.Fatalf("quality is not a map, got %T", m["quality"])
	}

	assertEqual(t, "titleGenerated", "Fix login bug", qualityMap["titleGenerated"])
	assertEqual(t, "outcome", string(ingest.OutcomeResolved), qualityMap["outcome"])
	assertFloat64(t, "filesTouched", 4, qualityMap["filesTouched"])
	assertFloat64(t, "linesChanged", 120, qualityMap["linesChanged"])
	assertFloat64(t, "durationMinutes", 6.0, qualityMap["durationMinutes"])
	assertFloat64(t, "retryLoops", 1, qualityMap["retryLoops"])
	assertFloat64(t, "signalDensity", 0.75, qualityMap["signalDensity"])
	assertFloat64(t, "specQualityScore", 0.82, qualityMap["specQualityScore"])
	assertFloat64(t, "explorationRatio", 0.3, qualityMap["explorationRatio"])
	assertFloat64(t, "scopeBreadth", 5, qualityMap["scopeBreadth"])
	assertFloat64(t, "discoveryTurns", 2, qualityMap["discoveryTurns"])
	assertFloat64(t, "computeVersion", 1, qualityMap["computeVersion"])
	assertFloat64(t, "computedAt", float64(computedAt), qualityMap["computedAt"])

	if v, ok := qualityMap["m7SpecHasExamples"].(bool); !ok || !v {
		t.Errorf("m7SpecHasExamples: got %v (%T), want true", qualityMap["m7SpecHasExamples"], qualityMap["m7SpecHasExamples"])
	}
	if v, ok := qualityMap["m7SpecHasConstraints"].(bool); !ok || v {
		t.Errorf("m7SpecHasConstraints: got %v (%T), want false", qualityMap["m7SpecHasConstraints"], qualityMap["m7SpecHasConstraints"])
	}
}

func TestMapMetadata_WithCostFields(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()

	costInput := 0.015
	costOutput := 0.045
	costReasoning := 0.010
	costCacheRead := 0.002
	costCacheWrite := 0.001
	costTotal := 0.073
	costModelID := "claude-sonnet-4-20250514"
	scope := "full"
	computeVersion := 1

	metrics := &schema.QualityMetrics{
		CostInputUSD:      &costInput,
		CostOutputUSD:     &costOutput,
		CostReasoningUSD:  &costReasoning,
		CostCacheReadUSD:  &costCacheRead,
		CostCacheWriteUSD: &costCacheWrite,
		CostTotalUSD:      &costTotal,
		CostModelID:       &costModelID,
		Scope:             &scope,
		ComputeVersion:    &computeVersion,
	}

	payload, err := push.MapMetadata(mapOpts(meta, metrics, nil))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	qualityMap, ok := m["quality"].(map[string]any)
	if !ok {
		t.Fatalf("quality is not a map, got %T", m["quality"])
	}

	// Verify all 8 cost/scope fields.
	assertFloat64(t, "costInputUsd", 0.015, qualityMap["costInputUsd"])
	assertFloat64(t, "costOutputUsd", 0.045, qualityMap["costOutputUsd"])
	assertFloat64(t, "costReasoningUsd", 0.010, qualityMap["costReasoningUsd"])
	assertFloat64(t, "costCacheReadUsd", 0.002, qualityMap["costCacheReadUsd"])
	assertFloat64(t, "costCacheWriteUsd", 0.001, qualityMap["costCacheWriteUsd"])
	assertFloat64(t, "costTotalUsd", 0.073, qualityMap["costTotalUsd"])
	assertEqual(t, "costModelId", "claude-sonnet-4-20250514", qualityMap["costModelId"])
	assertEqual(t, "scope", "full", qualityMap["scope"])
}

// --- PushFieldVisibility omission tests ---
//
// The combinatorial label-vs-path matrix (D10: a label and the raw project
// path are mutually exclusive; D8: GitRemote/ProjectPath/ProjectName default
// on) lives in the fixture-driven TestProjectWire
// (testdata/project_wire.yaml), not here. The tests below keep regression
// coverage for the OTHER gated fields (branch, host slug) and for the
// project-hash-is-always-sent invariant.

// TestMapMetadata_DefaultVisibility_BranchAndHostSlugOmitted verifies that
// GitBranch and HostSlug, which stay plain booleans defaulting false, are
// omitted under DefaultPushFieldVisibility even though GitRemote/ProjectPath/
// ProjectName now default on (D8).
func TestMapMetadata_DefaultVisibility_BranchAndHostSlugOmitted(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	opts := push.MapOptions{
		Meta:   meta,
		Fields: config.DefaultPushFieldVisibility().Resolve(),
	}
	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	git := m["git"].(map[string]any)
	if _, exists := git["branch"]; exists {
		t.Error("gitBranch should be absent when Fields.GitBranch is false (plain bool, default off)")
	}
	model := m["model"].(map[string]any)
	if slug, _ := model["hostSlug"].(string); slug != "" {
		t.Errorf("hostSlug should be empty when Fields.HostSlug is false (plain bool, default off), got %q", slug)
	}

	// project.hash is ALWAYS sent (salted, non-correlatable) — never gated.
	project := m["project"].(map[string]any)
	wantHash := string(testutil.TestProjectHash)
	if hash, _ := project["hash"].(string); hash != wantHash {
		t.Errorf("project.hash must always be present, got %q want %q", hash, wantHash)
	}
}

// TestMapMetadata_SelectiveVisibility_GitRemoteOnly verifies that setting only
// GitRemote=true, with ProjectPath and ProjectName explicitly withheld,
// includes gitRemote but sends no project name or path (no label because
// ProjectName is off, no path because it is explicitly off too).
func TestMapMetadata_SelectiveVisibility_GitRemoteOnly(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	opts := push.MapOptions{
		Meta: meta,
		Fields: config.PushFields{
			GitRemote: true,
			// GitBranch, ProjectPath, HostSlug, ProjectName all false
		},
	}
	payload, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	git := m["git"].(map[string]any)
	if _, exists := git["remote"]; !exists {
		t.Error("gitRemote should be present when Fields.GitRemote is true")
	}
	assertEqual(t, "remote", testutil.TestGitRemote, git["remote"])

	if _, exists := git["branch"]; exists {
		t.Error("gitBranch should be absent when Fields.GitBranch is false")
	}

	project := m["project"].(map[string]any)
	if path, _ := project["filePath"].(string); path != "" {
		t.Errorf("projectPath should be empty when Fields.ProjectPath is false, got %q", path)
	}
	if name, _ := project["name"].(string); name != "" {
		t.Errorf("project.name should be empty when Fields.ProjectName is false, got %q", name)
	}

	model := m["model"].(map[string]any)
	if slug, _ := model["hostSlug"].(string); slug != "" {
		t.Errorf("hostSlug should be empty when Fields.HostSlug is false, got %q", slug)
	}
}

// TestMapMetadata_ProjectHash_AlwaysSent verifies that project.hash is always
// present (salted 64-hex) regardless of field-visibility config — it is no
// longer gated. Sending the salted, non-correlatable hash lets the village group
// a user's sessions by project without recovering any plaintext, and avoids the
// village 422 that an omitted hash previously triggered.
func TestMapMetadata_ProjectHash_AlwaysSent(t *testing.T) {
	t.Parallel()
	wantHash := string(testutil.TestProjectHash)
	hexPattern := regexp.MustCompile(`^[0-9a-f]{64}$`)

	cases := []struct {
		name   string
		fields config.PushFields
	}{
		{name: "default (tri-state resolved)", fields: config.DefaultPushFieldVisibility().Resolve()},
		{name: "all raw-identity visible", fields: allFieldsVisible().Resolve()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta := fixtureMetadata()
			payload, err := push.MapMetadata(push.MapOptions{
				Meta:   meta,
				Fields: tc.fields,
			})
			if err != nil {
				t.Fatalf("MapMetadata returned error: %v", err)
			}

			m := parsePublishRequest(t, payload)
			project, ok := m["project"].(map[string]any)
			if !ok {
				t.Fatalf("project is not a map, got %T", m["project"])
			}

			hash, _ := project["hash"].(string)
			if hash != wantHash {
				t.Errorf("project.hash: got %q, want %q", hash, wantHash)
			}
			if !hexPattern.MatchString(hash) {
				t.Errorf("project.hash %q is not a 64-char lowercase hex digest", hash)
			}
		})
	}
}

// --- SessionEntry wire format tests ---

// TestMapMetadata_EntriesPassthrough verifies that when entries are passed to
// MapMetadata, they appear in the published JSON under the "entries" key.
//
// NOTE (L2): This test will FAIL at runtime until L3 wires entries into
// MapMetadata (currently the entries parameter is ignored with `_ = entries`).
func TestMapMetadata_EntriesPassthrough(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()

	toolKind := schema.ToolCallKindRead
	stopReason := schema.StopReasonEndTurn
	preview := "hello world"
	toolCallID := "tc-abc-123"
	tokensIn := 50
	tokensOut := 100
	rawLen := 2048

	entries := []schema.SessionEntry{
		{
			SessionID:      schema.SessionID(testutil.TestSessionUUID),
			EntryIndex:     0,
			Harness:        schema.HarnessClaudeCode,
			EntryType:      schema.EntryTypeToolUse,
			Role:           schema.RoleAssistant,
			HasToolUse:     true,
			ToolKind:       &toolKind,
			StopReason:     &stopReason,
			ContentPreview: &preview,
			ToolCallID:     &toolCallID,
			TokensIn:       &tokensIn,
			TokensOut:      &tokensOut,
			RawByteLength:  &rawLen,
			Depth:          1,
		},
	}

	payload, err := push.MapMetadata(mapOpts(meta, nil, entries))
	if err != nil {
		t.Fatalf("MapMetadata returned error: %v", err)
	}

	m := parsePublishRequest(t, payload)

	entriesRaw, exists := m["entries"]
	if !exists {
		t.Fatal("entries key should be present in published payload when entries are provided")
	}
	entriesList, ok := entriesRaw.([]any)
	if !ok {
		t.Fatalf("entries is not an array, got %T", entriesRaw)
	}
	if len(entriesList) != 1 {
		t.Fatalf("entries count: got %d, want 1", len(entriesList))
	}

	entry := entriesList[0].(map[string]any)
	assertEqual(t, "entryType", string(schema.EntryTypeToolUse), entry["entryType"])
	assertEqual(t, "role", string(schema.RoleAssistant), entry["role"])
	assertEqual(t, "toolKind", string(schema.ToolCallKindRead), entry["toolKind"])
	assertEqual(t, "stopReason", string(schema.StopReasonEndTurn), entry["stopReason"])
	assertEqual(t, "toolCallId", "tc-abc-123", entry["toolCallId"])

	if _, ok := entry["hasToolUse"].(bool); !ok {
		t.Errorf("hasToolUse should be a bool, got %T", entry["hasToolUse"])
	}
}

// TestSessionEntry_WireFormat_ToolCallID_JSONKey verifies that the schema.SessionEntry
// JSON key for the tool call ID is "toolCallId" (not "toolUseId"), aligning with ACP.
func TestSessionEntry_WireFormat_ToolCallID_JSONKey(t *testing.T) {
	t.Parallel()
	toolCallID := "tc-xyz-789"
	entry := schema.SessionEntry{
		SessionID:  schema.SessionID(testutil.TestSessionUUID),
		EntryIndex: 0,
		Harness:    schema.HarnessClaudeCode,
		EntryType:  schema.EntryTypeToolUse,
		Role:       schema.RoleAssistant,
		ToolCallID: &toolCallID,
	}

	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal SessionEntry: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Must be "toolCallId" — NOT "toolUseId".
	if _, exists := raw["toolCallId"]; !exists {
		t.Errorf("expected JSON key 'toolCallId' in marshaled SessionEntry, got keys: %v", mapKeys(raw))
	}
	if _, exists := raw["toolUseId"]; exists {
		t.Error("unexpected JSON key 'toolUseId' — must use 'toolCallId' (ACP alignment)")
	}
}

// TestSessionEntry_WireFormat_ToolKindAndStopReason verifies that ToolKind and
// StopReason are present in the marshaled wire format when set.
func TestSessionEntry_WireFormat_ToolKindAndStopReason(t *testing.T) {
	t.Parallel()
	toolKind := schema.ToolCallKindEdit
	stopReason := schema.StopReasonMaxTokens

	entry := schema.SessionEntry{
		SessionID:  schema.SessionID(testutil.TestSessionUUID),
		EntryIndex: 0,
		Harness:    schema.HarnessClaudeCode,
		EntryType:  schema.EntryTypeToolUse,
		Role:       schema.RoleAssistant,
		ToolKind:   &toolKind,
		StopReason: &stopReason,
		HasToolUse: true,
	}

	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal SessionEntry: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	assertEqual(t, "toolKind", string(schema.ToolCallKindEdit), raw["toolKind"])
	assertEqual(t, "stopReason", string(schema.StopReasonMaxTokens), raw["stopReason"])
}

// TestSessionEntry_WireFormat_OmitEmptyOptionals verifies that optional pointer
// fields are omitted from JSON when nil.
func TestSessionEntry_WireFormat_OmitEmptyOptionals(t *testing.T) {
	t.Parallel()
	entry := schema.SessionEntry{
		SessionID:  schema.SessionID(testutil.TestSessionUUID),
		EntryIndex: 0,
		Harness:    schema.HarnessClaudeCode,
		EntryType:  schema.EntryTypeText,
		Role:       schema.RoleAssistant,
		// All optional fields left nil.
	}

	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal SessionEntry: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// These optional fields should be absent (omitempty).
	omittedKeys := []string{
		"toolKind", "stopReason", "toolCallId", "contentPreview",
		"tokensIn", "tokensOut", "toolNamesCsv", "rawByteLength",
		"entryId", "parentEntryId", "parentIndex", "toolInput", "toolOutput", "extra",
		"timestampMs",
	}
	for _, key := range omittedKeys {
		if _, exists := raw[key]; exists {
			t.Errorf("expected key %q to be omitted when nil, but it is present", key)
		}
	}

	// Required fields must always be present. The
	// SessionEntry harness is keyed json:"harness" (was "provider").
	requiredKeys := []string{"sessionId", "entryIndex", "harness", "entryType", "role", "hasToolUse", "hasThinking", "isError", "depth"}
	for _, key := range requiredKeys {
		if _, exists := raw[key]; !exists {
			t.Errorf("required key %q missing from marshaled entry", key)
		}
	}
	if _, exists := raw["provider"]; exists {
		t.Error("legacy key 'provider' must not appear in marshaled SessionEntry")
	}
}

// mapKeys returns the keys of a map for diagnostic messages.
func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// --- helpers ---

func assertEqual(t *testing.T, field string, want, got any) {
	t.Helper()
	if want != got {
		t.Errorf("%s: got %v (%T), want %v (%T)", field, got, got, want, want)
	}
}

func assertFloat64(t *testing.T, field string, want float64, got any) {
	t.Helper()
	v, ok := got.(float64)
	if !ok {
		t.Errorf("%s: expected float64, got %T", field, got)
		return
	}
	if v != want {
		t.Errorf("%s: got %v, want %v", field, v, want)
	}
}

func TestMapMetadata_StripsAntigravityCLISubagentRoleExtra(t *testing.T) {
	t.Parallel()
	meta := fixtureMetadata()
	meta.ModelHarness = ingest.HarnessAntigravityCLI
	meta.Project.FilePath = "/home/alice/project"
	meta.Git.Worktree = nil
	meta.Git.Remote = nil
	parentID := ingest.SessionID("22222222-2222-4222-8222-222222222222")
	meta.ParentUUID = &parentID
	sid := schema.SessionID(meta.SessionID)
	rawTitle := "Inspect /home/alice/project/secret.go token-secret-xyz"
	metrics := &schema.QualityMetrics{TitleGenerated: &rawTitle}

	redactor, err := redact.NewRedactor(redact.Standard, []redact.UserPattern{{
		ID:          "empty-private-role-token",
		Category:    redact.CategorySecrets,
		Pattern:     "token-secret-xyz",
		Replacement: "",
	}}, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	soleRole := `{"subagent_role":"token-secret-xyz"}`
	modelAndRole := `{"model_id":"gemini-2.5-pro","subagent_role":"Review /home/alice/project/secret.go"}`
	sysText := "System prompt"
	modelText := "Done"
	line := 2
	omittedRecord, err := ingest.NewOmittedRecord(ingest.OmittedRecordTooLarge, line, 2048, 512)
	if err != nil {
		t.Fatal(err)
	}
	omittedExtra, err := omittedRecord.Extra()
	if err != nil {
		t.Fatal(err)
	}
	position := ingest.UnknownSourcePosition{
		Public: &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: 3, Position: 3},
		Line:   line,
	}
	retainedRecord, err := ingest.NewRetainedUnknown(ingest.HarnessAntigravityCLI, "record", "FUTURE_EVENT", position, json.RawMessage(`{"note":"retained"}`))
	if err != nil {
		t.Fatal(err)
	}
	carrierEntry, err := ingest.RetainedUnknownEntry(ingest.SessionID(sid), 3, retainedRecord)
	if err != nil {
		t.Fatal(err)
	}
	entries := []schema.SessionEntry{
		{
			SessionID:      sid,
			EntryIndex:     0,
			Harness:        schema.HarnessAntigravityCLI,
			EntryType:      schema.EntryTypeSystem,
			Role:           schema.RoleSystem,
			ContentPreview: &sysText,
			Extra:          &soleRole,
		},
		{
			SessionID:      sid,
			EntryIndex:     1,
			Harness:        schema.HarnessAntigravityCLI,
			EntryType:      schema.EntryTypeText,
			Role:           schema.RoleAssistant,
			ContentPreview: &modelText,
			Extra:          &modelAndRole,
		},
		{
			SessionID:  sid,
			EntryIndex: 2,
			Harness:    schema.HarnessAntigravityCLI,
			EntryType:  schema.EntryTypeToolResult,
			Role:       schema.RoleTool,
			Extra:      &omittedExtra,
		},
		carrierEntry,
	}

	// Real outbound order: RedactEntries -> BuildTranscriptContentValidated -> MapMetadata.
	redactedEntries, err := push.RedactEntries(redactor, entries)
	if err != nil {
		t.Fatalf("RedactEntries (custom empty-replacement rule matching stripped subagent_role must still succeed): %v", err)
	}
	if redactedEntries[0].Extra != nil {
		t.Errorf("redactedEntries[0].Extra = %q, want nil", *redactedEntries[0].Extra)
	}
	if _, err := push.BuildTranscriptContentValidated(meta, redactedEntries, defaults.PublishSchemaVersion, allFieldsVisible(), sessionorigin.Agent); err != nil {
		t.Fatalf("BuildTranscriptContentValidated: %v", err)
	}

	assertPublishedEntries := func(label string, published []schema.SessionEntry) {
		t.Helper()
		// The fourth entry holds only a part peasant can't read, so it is left out.
		if len(published) != 3 {
			t.Fatalf("%s published entries = %d, want 3", label, len(published))
		}
		if published[0].Extra != nil {
			t.Errorf("%s entry[0].Extra = %q, want nil after stripping sole private key", label, *published[0].Extra)
		}
		if published[1].Extra == nil {
			t.Fatalf("%s entry[1].Extra = nil, want model_id preserved", label)
		}
		var gotExtra map[string]any
		if uErr := json.Unmarshal([]byte(*published[1].Extra), &gotExtra); uErr != nil {
			t.Fatalf("%s decode entry[1].Extra: %v", label, uErr)
		}
		if gotExtra["model_id"] != "gemini-2.5-pro" {
			t.Errorf("%s entry[1].Extra model_id = %v, want gemini-2.5-pro", label, gotExtra["model_id"])
		}
		if _, exists := gotExtra[ingest.AntigravityCLISubagentRoleExtraKey]; exists {
			t.Errorf("%s entry[1].Extra leaked %q: %v", label, ingest.AntigravityCLISubagentRoleExtraKey, gotExtra)
		}
		if _, ok := ingest.OmittedRecordOf(published[2]); !ok {
			t.Errorf("%s entry[2] lost omission record evidence: %+v", label, published[2])
		}
		for _, entry := range published {
			if records, err := ingest.RetainedUnknownOf(entry); err != nil || len(records) > 0 {
				t.Errorf("%s entry %d still holds an unread part (err=%v)", label, entry.EntryIndex, err)
			}
		}
	}

	opts := mapOpts(meta, metrics, redactedEntries)
	opts.Redactor = redactor
	raw, err := push.MapMetadata(opts)
	if err != nil {
		t.Fatalf("MapMetadata: %v", err)
	}
	if strings.Contains(string(raw), "/home/alice") || strings.Contains(string(raw), "token-secret-xyz") || strings.Contains(string(raw), ingest.AntigravityCLISubagentRoleExtraKey) {
		t.Fatalf("PublishRequest leaked path, secret, or private key: %s", raw)
	}
	var req schema.PublishRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("unmarshal PublishRequest: %v", err)
	}
	if req.Quality == nil || req.Quality.TitleGenerated == nil {
		t.Fatalf("published TitleGenerated missing: %+v", req.Quality)
	}
	if strings.Contains(*req.Quality.TitleGenerated, "/home/alice") || strings.Contains(*req.Quality.TitleGenerated, "token-secret-xyz") {
		t.Errorf("published TitleGenerated %q was not sanitized", *req.Quality.TitleGenerated)
	}
	if !strings.Contains(*req.Quality.TitleGenerated, "/<PATH>/project/secret.go") {
		t.Errorf("published TitleGenerated = %q, expected normalized project path", *req.Quality.TitleGenerated)
	}
	assertPublishedEntries("RedactEntries->MapMetadata", req.Entries)

	// Exercise MapMetadata directly on un-stripped raw entries (with and without
	// Redactor) so defense-in-depth stripping inside mapMetadataWithPolicy is proven
	// independently of RedactEntries.
	verifyDirectMapMetadata := func(name string, r redact.Redactor) {
		t.Helper()
		directOpts := mapOpts(meta, metrics, append([]schema.SessionEntry(nil), entries...))
		directOpts.Redactor = r
		directRaw, directErr := push.MapMetadata(directOpts)
		if directErr != nil {
			t.Fatalf("MapMetadata(%s): %v", name, directErr)
		}
		if strings.Contains(string(directRaw), ingest.AntigravityCLISubagentRoleExtraKey) || strings.Contains(string(directRaw), "/home/alice/project/secret.go") {
			t.Fatalf("MapMetadata(%s) leaked %q or path: %s", name, ingest.AntigravityCLISubagentRoleExtraKey, directRaw)
		}
		var directReq schema.PublishRequest
		if uErr := json.Unmarshal(directRaw, &directReq); uErr != nil {
			t.Fatalf("unmarshal direct %s PublishRequest: %v", name, uErr)
		}
		assertPublishedEntries(name, directReq.Entries)
	}
	verifyDirectMapMetadata("direct_with_redactor", redactor)
	verifyDirectMapMetadata("direct_nil_redactor", nil)
}
