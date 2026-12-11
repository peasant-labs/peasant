package api_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/claude_subagent_outline.yaml
var claudeSubagentOutlineYAML []byte

//go:embed testdata/claude_subagent_outline.manifest.yaml
var claudeSubagentOutlineManifestYAML []byte

type claudeSubagentOutlineManifest struct {
	RequiredNames []string `yaml:"requiredNames"`
}

type claudeSubagentOutlineFixture struct {
	Cases []claudeSubagentOutlineCase `yaml:"cases"`
}

type claudeSubagentSpawn struct {
	AgentID            string `yaml:"agent_id"`
	ChildSessionID     string `yaml:"child_session_id"`
	ToolUseID          string `yaml:"tool_use_id"`
	ToolName           string `yaml:"tool_name"`
	UserPrompt         string `yaml:"user_prompt"`
	ChildPrompt        string `yaml:"child_prompt"`
	ChildReply         string `yaml:"child_reply"`
	ToolResultSummary  string `yaml:"tool_result_summary"`
	AssistantFollowup  string `yaml:"assistant_followup"`
	ExpectedPosition   int    `yaml:"expected_position"`
	ExpectedMinSegment int    `yaml:"expected_min_segment"`
	ExpectedMaxSegment int    `yaml:"expected_max_segment"`
}

type claudeSubagentOutlineCase struct {
	Name                     string                `yaml:"name"`
	ParentSessionID          string                `yaml:"parent_session_id"`
	ProjectDir               string                `yaml:"project_dir"`
	ProjectSlug              string                `yaml:"project_slug"`
	MinSegments              int                   `yaml:"min_segments"`
	FillerPairsBetweenSpawns int                   `yaml:"filler_pairs_between_spawns"`
	FillerReplyBytes         int                   `yaml:"filler_reply_bytes"`
	Spawns                   []claudeSubagentSpawn `yaml:"spawns"`
}

func loadClaudeSubagentOutlineFixture(t *testing.T) []claudeSubagentOutlineCase {
	t.Helper()
	var manifest claudeSubagentOutlineManifest
	if err := yaml.Unmarshal(claudeSubagentOutlineManifestYAML, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var fixture claudeSubagentOutlineFixture
	if err := yaml.Unmarshal(claudeSubagentOutlineYAML, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		present[tc.Name] = true
	}
	for _, req := range manifest.RequiredNames {
		if !present[req] {
			t.Fatalf("fixture missing required case %q", req)
		}
	}
	return fixture.Cases
}

// TestClaudeSubagentOutlineRealIngest exercises a real-shaped Claude Code
// parent JSONL (Agent tool_use + tool_result with toolUseResult.agentId and
// agentId text) + subagents/agent-<id>.jsonl through ingest.ClaudeAdapter,
// store activation, and GET /api/v1/sessions/{id}/transcript/outline +
// /children.
func TestClaudeSubagentOutlineRealIngest(t *testing.T) {
	cases := loadClaudeSubagentOutlineFixture(t)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			runClaudeSubagentOutlineCase(t, tc)
		})
	}
}

func runClaudeSubagentOutlineCase(t *testing.T, tc claudeSubagentOutlineCase) {
	t.Helper()

	root := t.TempDir()
	claudeProjects := filepath.Join(root, ".claude", "projects", tc.ProjectSlug)
	subagentsDir := filepath.Join(claudeProjects, tc.ParentSessionID, "subagents")
	if err := os.MkdirAll(subagentsDir, 0o755); err != nil {
		t.Fatalf("mkdir subagents: %v", err)
	}

	parentPath := filepath.Join(claudeProjects, tc.ParentSessionID+".jsonl")

	var parentLines []string
	prevUUID := "null"
	tsSec := 0
	nextTimestamp := func() string {
		h := 10 + tsSec/3600
		m := (tsSec % 3600) / 60
		s := tsSec % 60
		tsSec += 10
		return fmt.Sprintf("2026-11-29T%02d:%02d:%02d.000Z", h, m, s)
	}
	fillerBody := ""
	if tc.FillerReplyBytes > 0 {
		fillerBody = strings.Repeat("segment-budget-padding-line ", (tc.FillerReplyBytes/28)+1)[:tc.FillerReplyBytes]
	}
	for i, sp := range tc.Spawns {
		if i > 0 && tc.FillerPairsBetweenSpawns > 0 {
			for f := 0; f < tc.FillerPairsBetweenSpawns; f++ {
				fu := fmt.Sprintf("fu-%d-%d", i, f+1)
				fa := fmt.Sprintf("fa-%d-%d", i, f+1)
				parentLines = append(parentLines,
					fmt.Sprintf(`{"type":"user","uuid":%q,"parentUuid":%s,"isSidechain":false,"cwd":%q,"sessionId":%q,"version":"2.1.0","timestamp":%q,"message":{"role":"user","content":%q}}`,
						fu, prevUUID, tc.ProjectDir, tc.ParentSessionID, nextTimestamp(), fmt.Sprintf("Continue step %d.%d.", i, f+1)),
					fmt.Sprintf(`{"type":"assistant","uuid":%q,"parentUuid":%q,"isSidechain":false,"cwd":%q,"sessionId":%q,"version":"2.1.0","timestamp":%q,"message":{"id":"fmsg_%d_%d","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":200}}}`,
						fa, fu, tc.ProjectDir, tc.ParentSessionID, nextTimestamp(), i, f+1, fillerBody),
				)
				prevUUID = fmt.Sprintf("%q", fa)
			}
		}
		u1 := fmt.Sprintf("u-%d-1", i+1)
		a1 := fmt.Sprintf("a-%d-1", i+1)
		u2 := fmt.Sprintf("u-%d-2", i+1)
		a2 := fmt.Sprintf("a-%d-2", i+1)
		tsU1 := nextTimestamp()
		tsA1 := nextTimestamp()
		tsChildStart := nextTimestamp()
		tsChildEnd := nextTimestamp()
		tsU2 := nextTimestamp()
		tsA2 := nextTimestamp()
		parentLines = append(parentLines,
			fmt.Sprintf(`{"type":"user","uuid":%q,"parentUuid":%s,"isSidechain":false,"cwd":%q,"sessionId":%q,"version":"2.1.0","timestamp":%q,"message":{"role":"user","content":%q}}`,
				u1, prevUUID, tc.ProjectDir, tc.ParentSessionID, tsU1, sp.UserPrompt),
			fmt.Sprintf(`{"type":"assistant","uuid":%q,"parentUuid":%q,"isSidechain":false,"cwd":%q,"sessionId":%q,"version":"2.1.0","timestamp":%q,"message":{"id":"msg_%d_01","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"Launching an explorer agent."},{"type":"tool_use","id":%q,"name":%q,"input":{"description":"Explore outline join","prompt":%q}}],"stop_reason":"tool_use","usage":{"input_tokens":120,"output_tokens":45}}}`,
				a1, u1, tc.ProjectDir, tc.ParentSessionID, tsA1, i+1, sp.ToolUseID, sp.ToolName, sp.ChildPrompt),
			fmt.Sprintf(`{"type":"user","uuid":%q,"parentUuid":%q,"isSidechain":false,"cwd":%q,"sessionId":%q,"version":"2.1.0","timestamp":%q,"toolUseResult":{"status":"completed","agentId":%q,"totalTokens":500,"totalToolUseCount":2},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":[{"type":"text","text":%q},{"type":"text","text":"agentId: %s (for resuming to continue this agent's work if needed)\n<usage>total_tokens: 500\ntool_uses: 2\nduration_ms: 55000</usage>"}]}]}}`,
				u2, a1, tc.ProjectDir, tc.ParentSessionID, tsU2, sp.AgentID, sp.ToolUseID, sp.ToolResultSummary, sp.AgentID),
			fmt.Sprintf(`{"type":"assistant","uuid":%q,"parentUuid":%q,"isSidechain":false,"cwd":%q,"sessionId":%q,"version":"2.1.0","timestamp":%q,"message":{"id":"msg_%d_02","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":200,"output_tokens":30}}}`,
				a2, u2, tc.ProjectDir, tc.ParentSessionID, tsA2, i+1, sp.AssistantFollowup),
		)
		prevUUID = fmt.Sprintf("%q", a2)

		childPath := filepath.Join(subagentsDir, sp.ChildSessionID+".jsonl")
		childLines := []string{
			fmt.Sprintf(`{"type":"user","uuid":"cu-%d-1","parentUuid":null,"isSidechain":true,"cwd":%q,"sessionId":%q,"agentId":%q,"version":"2.1.0","timestamp":%q,"message":{"role":"user","content":%q}}`,
				i+1, tc.ProjectDir, tc.ParentSessionID, sp.AgentID, tsChildStart, sp.ChildPrompt),
			fmt.Sprintf(`{"type":"assistant","uuid":"ca-%d-1","parentUuid":"cu-%d-1","isSidechain":true,"cwd":%q,"sessionId":%q,"agentId":%q,"version":"2.1.0","timestamp":%q,"message":{"id":"cmsg_%d_01","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":300,"output_tokens":50}}}`,
				i+1, i+1, tc.ProjectDir, tc.ParentSessionID, sp.AgentID, tsChildEnd, i+1, sp.ChildReply),
		}
		if err := os.WriteFile(childPath, []byte(strings.Join(childLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write child jsonl %s: %v", sp.ChildSessionID, err)
		}
	}
	if err := os.WriteFile(parentPath, []byte(strings.Join(parentLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write parent jsonl: %v", err)
	}

	adapter := ingest.NewClaudeAdapter(&ingest.OSFileSystem{}, testutil.DefaultGitResolver(), salt.Salt{})
	ctx := context.Background()
	discovered, err := adapter.Discover(ctx, ingest.SourceConfig{
		Paths: []ingest.ResolvedPath{ingest.ResolvedPath(filepath.Join(root, ".claude", "projects"))},
	})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	wantDiscovered := 1 + len(tc.Spawns)
	if len(discovered) != wantDiscovered {
		t.Fatalf("Discover len = %d, want %d (parent + %d children)", len(discovered), wantDiscovered, len(tc.Spawns))
	}

	dbPath := filepath.Join(root, "peasant.db")
	managedBase := filepath.Join(root, "managed")
	storeOpts, err := store.ManagedGenerationOptions(managedBase)
	if err != nil {
		t.Fatalf("ManagedGenerationOptions: %v", err)
	}
	db, err := store.Open(dbPath, storeOpts...)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var storeEntries []ingest.StoreEntry
	type discoveredRecord struct {
		disc ingest.DiscoveredSession
		meta *ingest.UnifiedMetadata
	}
	var records []discoveredRecord
	var parentFound bool
	for _, d := range discovered {
		meta, metaErr := adapter.ExtractMetadata(ctx, d)
		if metaErr != nil {
			t.Fatalf("ExtractMetadata(%s): %v", d.SessionID, metaErr)
		}
		entry := ingest.StoreEntry{
			Metadata: meta,
			Session:  d,
		}
		if d.ParentUUID != nil {
			parent := *d.ParentUUID
			entry.SchedulingParentID = &parent
			entry.SchedulingParentResolved = true
		}
		storeEntries = append(storeEntries, entry)
		records = append(records, discoveredRecord{disc: d, meta: meta})
		if string(d.SessionID) == tc.ParentSessionID {
			parentFound = true
		}
	}
	if !parentFound {
		t.Fatalf("parent session %s not discovered", tc.ParentSessionID)
	}
	if err := db.InsertSessions(ctx, storeEntries); err != nil {
		t.Fatalf("InsertSessions: %v", err)
	}

	// Index both parent and child through the production ClaudeIndexer and
	// activate their generations, matching real Claude Code ingest (populating
	// sessions.parent_id, session_relationship_evidence, and
	// session_generation_subagents).
	indexer := ingest.NewClaudeIndexer(&ingest.OSFileSystem{})
	for _, rec := range records {
		raw, err := os.ReadFile(string(rec.disc.SourcePath))
		if err != nil {
			t.Fatalf("read jsonl %s: %v", rec.disc.SourcePath, err)
		}
		candidate, err := indexer.BuildGeneration(ctx, ingest.GenerationBuildInput{
			Session:            rec.disc,
			GenerationID:       "g-real-claude-" + string(rec.disc.SessionID),
			RecordedMetadata:   rec.meta,
			CapturedTranscript: raw,
			Allocator:          ingest.RandomRefAllocator{},
		})
		if err != nil {
			t.Fatalf("BuildGeneration(%s): %v", rec.disc.SessionID, err)
		}
		assessment, err := ingest.AssessCapture(ingest.CaptureFacts{
			Harness:       defaults.HarnessClaudeCode,
			Result:        candidate.Result,
			Policy:        ingest.CaptureFreshCandidate,
			Authoritative: true,
		})
		if err != nil {
			t.Fatalf("AssessCapture(%s): %v", rec.disc.SessionID, err)
		}
		capture, err := assessment.ContentCapture(ingest.ContentSourceNewIngest, ingest.TranscriptOriginFile, 1)
		if err != nil {
			t.Fatalf("ContentCapture(%s): %v", rec.disc.SessionID, err)
		}
		outcome, err := db.ActivateGenerationCandidate(ctx, ingest.GenerationActivation{
			Generation:     candidate.Result,
			Blobs:          candidate.Blobs,
			PriorEvidence:  candidate.PriorEvidence,
			IndexerVersion: 1,
			IndexedAtMs:    1,
			ContentCapture: capture,
		})
		if err != nil || outcome.Disposition != ingest.ActivationCommittedNow {
			t.Fatalf("ActivateGenerationCandidate(%s): outcome=%+v err=%v", rec.disc.SessionID, outcome, err)
		}
	}

	// Mount real server and verify GET /transcript/outline + GET /children.
	prov := api.NewStoreDataProvider(db, sessionvisibility.Browsing(), managedBase)
	hub := api.NewHub(prov)
	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cfg := config.BaseConfig()
	cfg.Output.BasePath = managedBase
	srv := api.NewServer(api.ServerConfig{
		Port:       0,
		Store:      db,
		Config:     cfg,
		ConfigHome: filepath.Join(root, "config"),
		Provider:   prov,
		Hub:        hub,
	})
	if err := srv.Listen(srvCtx); err != nil {
		t.Fatalf("srv.Listen: %v", err)
	}
	go func() { _ = srv.Serve(srvCtx) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	addr := srv.Addr().String()
	outlinePath, err := route.LocalGetSessionTranscriptOutlinePath(tc.ParentSessionID)
	if err != nil {
		t.Fatalf("LocalGetSessionTranscriptOutlinePath: %v", err)
	}
	outlineBody := fetchHTTPBody(t, "http://"+addr+outlinePath)
	var outline schema.TranscriptPageOutline
	if err := json.Unmarshal(outlineBody, &outline); err != nil {
		t.Fatalf("unmarshal outline: %v", err)
	}
	if err := outline.Validate(); err != nil {
		t.Fatalf("outline.Validate: %v", err)
	}

	expectedByPos := make(map[int]claudeSubagentSpawn, len(tc.Spawns))
	wantChildIDs := make([]string, 0, len(tc.Spawns))
	for _, sp := range tc.Spawns {
		expectedByPos[sp.ExpectedPosition] = sp
		wantChildIDs = append(wantChildIDs, sp.ChildSessionID)
	}

	matchedPositions := make(map[int]bool, len(tc.Spawns))
	wantOutlineMatches := 0
	for _, sp := range tc.Spawns {
		if sp.ExpectedPosition < len(outline.Rows) {
			wantOutlineMatches++
		}
	}
	for _, row := range outline.Rows {
		if row.Role == schema.RoleUser {
			if len(row.SubagentStubs) != 0 {
				t.Fatalf("user row at position %d unexpectedly owns subagentStubs = %+v", row.Position, row.SubagentStubs)
			}
			continue
		}
		sp, expected := expectedByPos[row.Position]
		if !expected {
			if len(row.SubagentStubs) != 0 {
				t.Fatalf("non-spawning row at position %d (role=%q, toolNames=%v) unexpectedly owns subagentStubs = %+v",
					row.Position, row.Role, row.ToolNames, row.SubagentStubs)
			}
			continue
		}
		if row.Role != schema.RoleAssistant {
			t.Fatalf("spawning row at position %d has role = %q, want %q", row.Position, row.Role, schema.RoleAssistant)
		}
		wantTools := []string{sp.ToolName}
		if !slices.Equal(row.ToolNames, wantTools) {
			t.Fatalf("spawning row at position %d has toolNames = %v, want %v", row.Position, row.ToolNames, wantTools)
		}
		if len(row.SubagentStubs) != 1 || string(row.SubagentStubs[0].SubagentSessionID) != sp.ChildSessionID {
			t.Fatalf("spawning row at position %d has subagentStubs = %+v, want [{SubagentSessionID:%q}]",
				row.Position, row.SubagentStubs, sp.ChildSessionID)
		}
		matchedPositions[row.Position] = true
	}
	if len(matchedPositions) != wantOutlineMatches {
		t.Fatalf("matched outline spawning positions = %v, want %d spawns across %d outline rows",
			matchedPositions, wantOutlineMatches, len(outline.Rows))
	}

	// Verify HTTP v=2 positioned directory + every segment row carries the exact
	// server-resolved subagentStubs (including segments past page 1).
	dirPath, err := route.LocalGetSessionTranscriptSegmentsPath(tc.ParentSessionID)
	if err != nil {
		t.Fatalf("LocalGetSessionTranscriptSegmentsPath: %v", err)
	}
	dirBody := fetchHTTPBody(t, "http://"+addr+dirPath+"?v=2&partition=main")
	var dir schema.PositionedDirectory
	if err := json.Unmarshal(dirBody, &dir); err != nil {
		t.Fatalf("unmarshal positioned directory: %v", err)
	}
	if err := dir.Validate(); err != nil {
		t.Fatalf("positioned directory Validate: %v", err)
	}
	minSegments := max(tc.MinSegments, 1)
	if len(dir.Segments) < minSegments {
		t.Fatalf("positioned directory has %d segment(s), want at least %d", len(dir.Segments), minSegments)
	}
	matchedSegPos := make(map[int]int, len(tc.Spawns))
	for _, ref := range dir.Segments {
		segPath, pathErr := route.LocalGetSessionTranscriptSegmentPath(tc.ParentSessionID, ref.Index)
		if pathErr != nil {
			t.Fatalf("LocalGetSessionTranscriptSegmentPath(%d): %v", ref.Index, pathErr)
		}
		segBody := fetchHTTPBody(t, "http://"+addr+segPath+"?v=2&partition=main")
		var seg schema.PositionedSegment
		if err := json.Unmarshal(segBody, &seg); err != nil {
			t.Fatalf("unmarshal positioned segment %d: %v", ref.Index, err)
		}
		if err := schema.ValidatePositionedSegmentBoundaries(seg, ref); err != nil {
			t.Fatalf("ValidatePositionedSegmentBoundaries(%d): %v", ref.Index, err)
		}
		for _, row := range seg.Rows {
			sp, expected := expectedByPos[row.Position]
			if !expected {
				if len(row.SubagentStubs) != 0 {
					t.Fatalf("segment %d non-spawning row at position %d unexpectedly owns subagentStubs = %+v",
						ref.Index, row.Position, row.SubagentStubs)
				}
				continue
			}
			if len(row.SubagentStubs) != 1 || string(row.SubagentStubs[0].SubagentSessionID) != sp.ChildSessionID {
				t.Fatalf("segment %d spawning row at position %d has subagentStubs = %+v, want [{SubagentSessionID:%q}]",
					ref.Index, row.Position, row.SubagentStubs, sp.ChildSessionID)
			}
			if sp.ExpectedMinSegment > 0 && ref.Index < sp.ExpectedMinSegment {
				t.Fatalf("spawning row at position %d landed in segment %d, want >= %d",
					row.Position, ref.Index, sp.ExpectedMinSegment)
			}
			if sp.ExpectedMaxSegment > 0 && ref.Index > sp.ExpectedMaxSegment {
				t.Fatalf("spawning row at position %d landed in segment %d, want <= %d",
					row.Position, ref.Index, sp.ExpectedMaxSegment)
			}
			if tc.MinSegments > 1 && sp.ExpectedMinSegment == 0 && sp.ExpectedMaxSegment == 0 && ref.Index != 0 {
				t.Fatalf("page-1 spawning row at position %d landed in segment %d, want 0",
					row.Position, ref.Index)
			}
			matchedSegPos[row.Position] = ref.Index
		}
	}
	if len(matchedSegPos) != len(tc.Spawns) {
		t.Fatalf("matched segment spawning positions = %v, want %d spawns across %d segment(s)",
			matchedSegPos, len(tc.Spawns), len(dir.Segments))
	}

	childrenPath, err := route.LocalListSessionChildrenPath(tc.ParentSessionID)
	if err != nil {
		t.Fatalf("LocalListSessionChildrenPath: %v", err)
	}
	childrenPage := fetchChildSessionsPage(t, "http://"+addr+childrenPath+"?page=1&perPage=25")
	if childrenPage.Total != len(tc.Spawns) || len(childrenPage.Items) != len(tc.Spawns) {
		t.Fatalf("children page = %+v, want %d children %v", childrenPage, len(tc.Spawns), wantChildIDs)
	}
	gotPageIDs := make([]string, len(childrenPage.Items))
	for i, item := range childrenPage.Items {
		gotPageIDs[i] = string(item.ID)
	}
	if !slices.Equal(gotPageIDs, wantChildIDs) {
		t.Fatalf("children page IDs = %v, want %v", gotPageIDs, wantChildIDs)
	}

	// Lossless GET /api/v1/sessions/{id} (also used by Download JSON) must carry
	// every stored child session ref for real Claude Code ingest.
	detailPath, err := route.LocalGetSessionPath(tc.ParentSessionID)
	if err != nil {
		t.Fatalf("LocalGetSessionPath: %v", err)
	}
	detailBody := fetchHTTPBody(t, "http://"+addr+detailPath)
	var detail schema.SessionDetailReadPayload
	if err := json.Unmarshal(detailBody, &detail); err != nil {
		t.Fatalf("unmarshal lossless detail: %v", err)
	}
	if err := detail.Validate(); err != nil {
		t.Fatalf("lossless detail validation failed: %v", err)
	}
	gotDetailIDs := make([]string, len(detail.ChildSessions))
	for i, ref := range detail.ChildSessions {
		gotDetailIDs[i] = ref.ID
	}
	if !slices.Equal(gotDetailIDs, wantChildIDs) {
		t.Fatalf("lossless detail childSessions IDs = %v, want %v", gotDetailIDs, wantChildIDs)
	}
}
