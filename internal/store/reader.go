package store

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// ---------------------------------------------------------------------------
// Store-native row types for the read path
// ---------------------------------------------------------------------------

// SessionRow is a store-native session representation.
// Joins sessions + session_metrics + projects for common queries.
type SessionRow struct {
	SessionID    string
	ModelHarness string
	ModelID      string
	HostSlug     string
	ProjectHash  string
	ProjectName  string
	StartMs      int64
	EndMs        int64
	GitBranch    *string
	ToolVersion  *string
	// TurnCount is the number of folded turns, system and tool rows included.
	// It feeds the wire turnCount only.
	TurnCount int
	// ConversationTurnCount is the conversation turn count: the number a
	// reader is shown and every list sorts, bounds and averages by.
	ConversationTurnCount int
	ToolCalls             int
	InputTokens           int
	OutputTokens          int
	TokensTotal           int
	DurationMinutes       float64

	// Quality-specific columns from session_metrics (nullable).
	Title                *string
	Outcome              *string
	Scope                *string
	FilesTouched         int
	LinesChanged         int
	RetryLoops           int
	RetryTokensWasted    int
	WithinSessionReverts int
	SignalDensity        float64
	SpecQualityScore     float64
	ExplorationRatio     float64
	ScopeBreadth         int
	DiscoveryTurns       int

	// ParentID is set for subagent sessions; nil for top-level sessions.
	ParentID *string

	// CanonicalRemote is the git remote URL from the projects table (nullable).
	CanonicalRemote *string
	// GitWorktree is the session's recorded worktree path. It is empty when the
	// session predates worktree capture or did not come from Git. A reader that
	// projects a recorded directory (the worktree when one exists, otherwise the
	// canonical project directory) may put that directory here instead; see
	// RecordedWorktree for the stored Git evidence.
	GitWorktree string
	// RecordedWorktree is the Git worktree Git recorded for the session. It is
	// empty when no worktree was captured, in which case GitWorktree may carry
	// the canonical project directory as path evidence. Repository topology is
	// only required when this field is non-empty: a directory that is not a Git
	// checkout was never ambiguous topology.
	RecordedWorktree string

	// IndexedAt is the Unix-ms time the session last completed an index pass,
	// or nil when it has never been indexed. A nil value means the session row
	// and its metrics exist but its entries are not yet populated, so the
	// transcript viewer would show no turns. Discovery uses it to withhold such
	// a session from lists until it is actually viewable; it is NOT an access
	// control (a deep link still resolves the session, see SessionSummariesByID).
	IndexedAt *int64

	// HasActiveGeneration reports whether sessions.active_generation_id is
	// populated. A session with an active managed generation (including
	// incomplete_new) has materialized entries and a servable transcript preview
	// even while IndexedAt remains nil until the generation settles.
	HasActiveGeneration bool

	// SessionOrigin is who drove the session (sessionorigin.User / Agent /
	// Unknown, stored as its wire token) — the sessions.session_origin column
	// written at ingest. Consumers that need the typed value parse it through
	// sessionorigin.Parse; the raw stored string always round-trips through
	// that parse, because the column CHECK admits no other token.
	SessionOrigin string

	// ThinkingLevel is the sessions.thinking_level seed; empty when the column
	// is NULL, which means unknown and is distinct from the canonical "off".
	// The column CHECK admits only schema.AllThinkingLevels.
	ThinkingLevel schema.ThinkingLevel
	// ThinkingLevelRaw is the sessions.thinking_level_raw native spelling,
	// returned exactly as stored; empty when NULL.
	ThinkingLevelRaw schema.ThinkingLevelRaw
	// ThinkingLevelHistory is the sessions.thinking_level_history JSON array of
	// later in-session changes, in source order with consecutive duplicates
	// collapsed. Nil when the column is NULL (no change observed).
	ThinkingLevelHistory []schema.ThinkingLevelChange

	// OwnerClaimID is the sessions.owner_claim_id claim-log pointer, or nil
	// when the session is unclaimed. It is the only input (besides the local
	// owner and the claim entry it names) to the projected artifact identity.
	OwnerClaimID *string
	// AdapterVersion is the sessions.adapter_version producer stamp, or nil
	// when the column is NULL (unknown producer revision).
	AdapterVersion *int
}

// DashboardRow holds global aggregate metrics from daily_summary.
type DashboardRow struct {
	TotalSessions int
	TotalTokens   int
	AvgDurationMs float64
	AvgTurns      float64
	ToolCallCount int
}

// DailySummaryRow is a single row from daily_summary.
type DailySummaryRow struct {
	DateUTC       string
	SessionCount  int
	TokensIn      int
	TokensOut     int
	TokensTotal   int
	AvgDurationMs float64
	AvgTurns      float64
	ToolCallCount int
}

// SessionDetailRow extends SessionRow with extra fields for the detail view.
// These come from additional JOINs that are only needed for the session_detail channel.
type SessionDetailRow struct {
	SessionRow          // all standard session fields
	GitRemote   *string // from host_slugs.git_remote (via opaque_id JOIN)
	PushedAt    *int64  // from sessions.pushed_at
	ProjectPath string  // from projects.canonical_cwd (V23+: was project_path)
}

// SessionFilter constrains which sessions FilteredSessions returns.
type SessionFilter struct {
	ModelHarness *string // nil = all harnesses
	ProjectHash  *string // nil = all projects
	// HostSlug filters by the human-readable host slug (h.host_slug via JOIN host_slugs).
	// V23+: sessions stores opaque_host_id FK, but callers still filter by slug string.
	HostSlug    *string
	StartFrom   *int64 // nil = no lower bound (unix ms, inclusive)
	StartBefore *int64 // nil = no upper bound (unix ms, exclusive)
}

// SessionListFilter extends SessionFilter with additional constraints for the
// sessions list command. All nil pointer fields mean "no constraint".
type SessionListFilter struct {
	SessionFilter                           // embed base filter (ModelHarness, ProjectHash, HostSlug, StartFrom, StartBefore)
	SessionID     *string                   // filter to one exact session id (s.session_id = X); nil = all sessions
	Tag           *string                   // filter by session tag (matches any tag in the JSON tags array)
	ProjectName   *string                   // filter by project: canonical_remote LIKE '%X%' first, fallback basename(canonical_cwd) = X
	SortField     defaults.SessionSortField // column to sort by (date, turns, tokens, project)
	SortDesc      bool                      // true = DESC (default), false = ASC
	Limit         int                       // 0 = no limit
	MainOnly      bool                      // leave out sessions that LogicalChildSQL calls a child; SessionID, naming one row exactly, overrides it

	Facets   []defaults.SessionWorkflowFacet // empty = no facet constraint; all must hold
	MinTurns *int                            // nil = no lower bound, inclusive
	MaxTurns *int                            // nil = no upper bound, inclusive
}

// ---------------------------------------------------------------------------
// SQL constants for the read path
// ---------------------------------------------------------------------------

const (
	// sqlSessionTurnCount is the stored folded turn count: every folded turn
	// of the session's main partition, system and tool rows included. It
	// feeds the wire turnCount and nothing else; no query sorts, bounds,
	// filters, averages or classifies by it. It needs the
	// session_captured_stats c join.
	sqlSessionTurnCount = `COALESCE(c.turn_count, 0)`

	// sqlSessionConversationTurnCount is the one turn count a reader is shown:
	// the producer's stored conversation turn count. It feeds the wire
	// conversationTurnCount and everything that sorts, bounds, filters,
	// averages or classifies by turns. It needs the session_captured_stats c
	// join. Every such surface splices this one expression, so no query can
	// use a different definition of a conversation turn.
	sqlSessionConversationTurnCount = `COALESCE(c.conversation_turn_count, 0)`

	// sqlDashboardAggregates is the dashboard aggregate query.
	sqlDashboardAggregates = `SELECT
    COALESCE(SUM(session_count), 0),
    COALESCE(SUM(tokens_total), 0),
    CASE WHEN COUNT(*) = 0 THEN 0.0
         ELSE SUM(avg_duration_ms * session_count) / SUM(session_count)
    END,
    CASE WHEN COUNT(*) = 0 THEN 0.0
         ELSE SUM(avg_turns * session_count) / SUM(session_count)
    END,
    COALESCE(SUM(tool_call_count), 0)
FROM daily_summary`

	sqlHarnessCounts = `SELECT model_harness, SUM(session_count)
FROM daily_summary_harness
GROUP BY model_harness`

	sqlDailySummaries = `SELECT
    date_utc, session_count, tokens_in, tokens_out, tokens_total,
    avg_duration_ms, avg_turns, tool_call_count
FROM daily_summary
ORDER BY date_utc DESC`
)

// The list, row and reverse-filter statements render the logical-parent rule
// instead of reading the availability cache, so every list surface answers the
// same parent the accessor answers. They are vars, not consts, because the
// rendering is spliced in.
var (
	// sqlAllSessions is the base query joining sessions, session_metrics, projects, host_slugs.
	// Column order: session_id(0), model_harness(1), model_id(2), host_slug(3),
	// project_hash(4), project_display_name(5), start_ms(6), end_ms(7), git_branch(8),
	// tool_version(9), turn_count(10), tool_calls(11), input_tokens(12),
	// output_tokens(13), tokens_total(14), duration_minutes(15),
	// title(16), outcome(17), scope(18), files_touched(19), lines_changed(20),
	// retry_loops(21), retry_tokens_wasted(22), within_session_reverts(23),
	// signal_density(24), spec_quality_score(25), exploration_ratio(26),
	// scope_breadth(27), discovery_turns(28), parent_id(29), canonical_remote(30),
	// git_worktree(31), session_origin(32), indexed_at(33), thinking_level(34),
	// thinking_level_raw(35), thinking_level_history(36),
	// conversation_turn_count(37), active_generation(38),
	// owner_claim_id(39), adapter_version(40)
	//
	// V23+: sessions stores opaque_host_id FK, but we JOIN host_slugs and return
	// the human-readable h.host_slug at col 3 for backward-compatible SessionRow.HostSlug.
	// project_name removed; project display name is COALESCE(p.canonical_cwd, p.project_hash).
	//
	// tokens_total = peak context window usage (input_tokens stores MAX, not SUM).
	//
	// Native sessions (an active generation) read their moved measurements
	// from the captured stats row; sessions without one keep the legacy
	// metrics columns. Input tokens stay on the analysis record everywhere:
	// they are peak context usage, not the harness-reported total.
	// The SQL duration division mirrors ingest.DurationMsToMinutes.
	//
	// Column 29 is the logical-parent rule, not the raw cache: a child whose
	// generation carries started_by evidence answers its target even while the
	// availability cache is NULL.
	sqlAllSessions = `SELECT
    s.session_id, s.model_harness, s.model_id, COALESCE(h.host_slug, s.opaque_host_id),
    s.project_hash, COALESCE(p.canonical_cwd, p.project_hash), s.start_ms, s.end_ms,
    s.git_branch, s.tool_version,
    ` + sqlSessionTurnCount + `,
    CASE WHEN s.active_generation_id IS NOT NULL THEN c.tool_call_count ELSE m.tool_calls END,
    m.input_tokens,
    CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END,
    COALESCE(m.input_tokens, 0) + COALESCE(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END, 0),
    CASE WHEN s.active_generation_id IS NOT NULL THEN CAST(c.duration_ms AS REAL) / 60000.0 ELSE m.duration_minutes END,
    m.title, m.outcome, m.scope,
    m.files_touched, m.lines_changed,
    m.retry_loops, m.retry_tokens_wasted, m.within_session_reverts,
    m.signal_density, m.spec_quality_score, m.exploration_ratio,
    m.scope_breadth, m.discovery_turns,
    ` + LogicalParentSQL("s") + `,
    p.canonical_remote,
    COALESCE(s.git_worktree, ''),
    s.session_origin,
    s.indexed_at,
    s.thinking_level, s.thinking_level_raw, s.thinking_level_history,
    ` + sqlSessionConversationTurnCount + `,
    s.active_generation_id IS NOT NULL,
    s.owner_claim_id, s.adapter_version
FROM sessions s
JOIN session_metrics m ON s.session_id = m.session_id
JOIN projects p ON s.project_hash = p.project_hash
LEFT JOIN host_slugs h ON s.opaque_host_id = h.opaque_id
LEFT JOIN session_captured_stats c ON c.session_id = s.session_id`

	sqlSessionByID = sqlAllSessions + ` WHERE s.session_id = ?`

	// sqlChildSessions is the reverse filter: the children of one logical
	// parent. It embeds the SAME rendering as every other parent answer, so the
	// filter can never answer a parent the accessor would not. The plan is a
	// bounded scan of sessions (a local table this read already touches) plus
	// ONE correlated probe of session_relationship_evidence per row; the
	// withdrawn two-arm OR form measured worse (two probes, and a scan of the
	// evidence autoindex rather than a seek), so no index claim is made here.
	sqlChildSessions = `SELECT s.session_id, s.start_ms, COALESCE(p.canonical_cwd, p.project_hash), COALESCE(p.canonical_remote, '')
FROM sessions s
JOIN projects p ON s.project_hash = p.project_hash
WHERE ` + LogicalParentSQL("s") + ` = ?
ORDER BY s.start_ms ASC`
)

// sqlSessionDetailByID extends sqlAllSessions with extra columns for the detail
// view. Columns 0-40 are the sqlAllSessions shape (scanned by scanSessionRow),
// including column 33 s.indexed_at, columns 34-36 the thinking level,
// column 37 the conversation turn count, column 38 active_generation_id,
// column 39 s.owner_claim_id, and column 40 s.adapter_version;
// column 41 is h.git_remote (nullable, from the host_slugs JOIN on opaque_id);
// column 42 is s.pushed_at (nullable); and column 43 is p.canonical_cwd (the
// project working dir).
var sqlSessionDetailByID = sqlSessionDetailByIDQuery(false)

// sqlSessionDetailByIDLatestAttempt is the available-mode detail row for a session
// that has a latest attempt. Its count columns resolve the latest
// attempt's own producer stats document instead of the active authority's
// captured stats row, so an available preview reports the latest attempt's
// counts. Every other detail read uses sqlSessionDetailByID and keeps the
// active authority's counts: the substitution is scoped to this one query and
// never reaches a full, export or publication read of the same row.
var sqlSessionDetailByIDLatestAttempt = sqlSessionDetailByIDQuery(true)

// sqlSessionDetailByIDQuery builds the extended detail row. latestAttemptCounts
// selects the available-mode count resolution described above.
func sqlSessionDetailByIDQuery(latestAttemptCounts bool) string {
	// The authority expressions are the dual-path CASE the stats drop guard
	// recognizes: a managed active generation reads the captured stats row, and
	// every other session reads the legacy analysis record.
	turnAuthority := sqlSessionTurnCount
	toolAuthority := "CASE WHEN s.active_generation_id IS NOT NULL THEN c.tool_call_count ELSE m.tool_calls END"
	outAuthority := "CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END"
	// SQL duration divisions mirror ingest.DurationMsToMinutes.
	durationAuthority := "CASE WHEN s.active_generation_id IS NOT NULL THEN CAST(c.duration_ms AS REAL) / 60000.0 ELSE m.duration_minutes END"
	latestAttemptExpr := func(key, fallback string) string {
		if !latestAttemptCounts {
			return fallback
		}
		return "CASE WHEN s.latest_attempt_generation_id IS NOT NULL THEN json_extract(s.latest_attempt_stats_json,'$." + key + "') ELSE " + fallback + " END"
	}
	turnCount := latestAttemptExpr("turnCount", turnAuthority)
	// A latest attempt recorded before producers wrote conversationTurnCount
	// has no such key in its stats document. That attempt falls back to the
	// session's stored conversation count instead of reading as 0.
	conversationTurnCount := sqlSessionConversationTurnCount
	if latestAttemptCounts {
		conversationTurnCount = "CASE WHEN s.latest_attempt_generation_id IS NOT NULL THEN COALESCE(json_extract(s.latest_attempt_stats_json,'$.conversationTurnCount'), " + sqlSessionConversationTurnCount + ") ELSE " + sqlSessionConversationTurnCount + " END"
	}
	toolCalls := latestAttemptExpr("toolCallCount", toolAuthority)
	tokensOut := latestAttemptExpr("tokensOut", outAuthority)
	// The latest attempt's producer stats record the attempt duration in
	// milliseconds while this detail column carries minutes, so the
	// latest-attempt branch converts exactly like the authority branch beside it.
	duration := durationAuthority
	if latestAttemptCounts {
		duration = "CASE WHEN s.latest_attempt_generation_id IS NOT NULL THEN CAST(json_extract(s.latest_attempt_stats_json,'$.durationMs') AS REAL) / 60000.0 ELSE " + durationAuthority + " END"
	}
	return `SELECT
    s.session_id, s.model_harness, s.model_id, COALESCE(h.host_slug, s.opaque_host_id),
    s.project_hash, COALESCE(p.canonical_cwd, p.project_hash), s.start_ms, s.end_ms,
    s.git_branch, s.tool_version,
    ` + turnCount + `,
    ` + toolCalls + `,
    m.input_tokens,
    ` + tokensOut + `,
    COALESCE(m.input_tokens, 0) + COALESCE(` + tokensOut + `, 0),
    ` + duration + `,
    m.title, m.outcome, m.scope,
    m.files_touched, m.lines_changed,
    m.retry_loops, m.retry_tokens_wasted, m.within_session_reverts,
    m.signal_density, m.spec_quality_score, m.exploration_ratio,
    m.scope_breadth, m.discovery_turns,
    ` + LogicalParentSQL("s") + `,
    p.canonical_remote,
    COALESCE(s.git_worktree, ''),
    s.session_origin,
    s.indexed_at,
    s.thinking_level, s.thinking_level_raw, s.thinking_level_history,
    ` + conversationTurnCount + `,
    s.active_generation_id IS NOT NULL,
    s.owner_claim_id, s.adapter_version,
    h.git_remote, s.pushed_at, COALESCE(p.canonical_cwd, '')
FROM sessions s
JOIN session_metrics m ON s.session_id = m.session_id
JOIN projects p ON s.project_hash = p.project_hash
LEFT JOIN host_slugs h ON s.opaque_host_id = h.opaque_id
LEFT JOIN session_captured_stats c ON c.session_id = s.session_id
WHERE s.session_id = ?`
}

// ChildSessionRow is a lightweight row for child (subagent) session references.
type ChildSessionRow struct {
	SessionID       string
	StartMs         int64
	ProjectName     string
	CanonicalRemote string // "" when the project has no recorded git remote
}

// Viewable reports whether the session has indexed entries or an active
// managed generation that can be opened and served.
func (r SessionRow) Viewable() bool {
	return r.IndexedAt != nil || r.HasActiveGeneration
}

// ---------------------------------------------------------------------------
// Read methods
// ---------------------------------------------------------------------------

// AllSessions returns all sessions ordered by start_ms DESC.
func (s *Store) AllSessions(ctx context.Context) ([]SessionRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: all sessions take connection: %w", err)
	}
	defer s.pool.Put(conn)

	query := sqlAllSessions + " ORDER BY s.start_ms DESC"

	var rows []SessionRow
	err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, scanSessionRow(stmt))
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: all sessions query: %w", err)
	}
	return rows, nil
}

// SessionsByIDs returns the stored rows for exactly the named session
// identifiers, bounded to that identifier set by a parameterized IN query. It
// applies NEITHER selection scope NOR origin scope: its callers already hold
// the identifiers (a deep link or a relationship target) and are not browsing.
// Identifiers that name no stored row are omitted; the caller decides how to
// report an unresolved target. The whole-library AllSessions scan is
// deliberately not used here, so resolving at most a couple of link targets
// never materializes the entire stored library. It shares scanSessionRow with
// the list path, so a row's projection cannot drift between the two.
func (s *Store) SessionsByIDs(ctx context.Context, sessionIDs []string) ([]SessionRow, error) {
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: sessions by ids take connection: %w", err)
	}
	defer s.pool.Put(conn)

	// Read through the same base projection the list path uses, so both paths
	// see one shape of a session rather than two that can disagree. Batch the
	// IN lists to stay below SQLite's bound-variable limit.
	rows := make([]SessionRow, 0, len(sessionIDs))
	for start := 0; start < len(sessionIDs); start += indexFormatReadBatchSize {
		end := min(start+indexFormatReadBatchSize, len(sessionIDs))
		selected := sessionIDs[start:end]
		placeholders := make([]string, len(selected))
		args := make([]any, len(selected))
		for i, id := range selected {
			placeholders[i] = "?"
			args[i] = id
		}
		query := sqlAllSessions + ` WHERE s.session_id IN (` + strings.Join(placeholders, ", ") + `)`
		err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				rows = append(rows, scanSessionRow(stmt))
				return nil
			},
		})
		if err != nil {
			return nil, fmt.Errorf("store: sessions by ids query: %w", err)
		}
	}
	return rows, nil
}

// ChildSessionsForParent returns child (subagent) sessions for a given parent session ID.
func (s *Store) ChildSessionsForParent(ctx context.Context, parentID string) ([]ChildSessionRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: child sessions take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var rows []ChildSessionRow
	err = sqlitex.ExecuteTransient(conn, sqlChildSessions, &sqlitex.ExecOptions{
		Args: []any{parentID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, ChildSessionRow{
				SessionID:       stmt.ColumnText(0),
				StartMs:         stmt.ColumnInt64(1),
				ProjectName:     stmt.ColumnText(2),
				CanonicalRemote: stmt.ColumnText(3),
			})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: child sessions query: %w", err)
	}
	return rows, nil
}

// ChildCommitSessions answers the ingest child-commit roll-up pass: the stored
// children of one parent with the canonical remote each child's project
// resolved. It reads the same rendering as ChildSessionsForParent (a parent
// answer the accessor would give), mapped onto the ingest-side row type.
func (s *Store) ChildCommitSessions(ctx context.Context, parentID ingest.SessionID) ([]ingest.ChildCommitSession, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: child commit sessions take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var rows []ingest.ChildCommitSession
	err = sqlitex.ExecuteTransient(conn, sqlChildSessions, &sqlitex.ExecOptions{
		Args: []any{string(parentID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, ingest.ChildCommitSession{
				SessionID: ingest.SessionID(stmt.ColumnText(0)),
				Remote:    stmt.ColumnText(3),
			})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: child commit sessions query: %w", err)
	}
	return rows, nil
}

// AllSessionIDs returns all session IDs from the sessions table.
// Unlike AllSessions, this does NOT join on session_metrics, so it returns
// sessions that have not yet been computed — exactly what metrics compute needs.
func (s *Store) AllSessionIDs(ctx context.Context) ([]string, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: all session ids take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var ids []string
	err = sqlitex.ExecuteTransient(conn, `SELECT session_id FROM sessions ORDER BY start_ms DESC`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			ids = append(ids, stmt.ColumnText(0))
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: all session ids query: %w", err)
	}
	return ids, nil
}

// IngestedSessionRow is the store-recorded view of one ingested session: the
// display and identity values a re-scan or selection projection can reuse
// instead of resolving them from git again, plus the two columns the diff stage
// classifies a discovered source against.
type IngestedSessionRow struct {
	SessionID     string
	Harness       string // sessions.model_harness
	ProjectHash   string // sessions.project_hash
	GitRemote     string // host_slugs.git_remote as ingest resolved it ("" when the project has no remote)
	Branch        string // sessions.git_branch ("" when unknown or non-git)
	GitWorktree   string // sessions.git_worktree ("" when unknown or non-git)
	CanonicalCwd  string // projects.canonical_cwd ("" when unknown)
	Title         string // session_metrics.title ("" when metrics have not been computed)
	IngestedMs    int64
	SchemaVersion int
}

// knownSessionsReuseFloor is the first version whose harness names and other
// values selected by sqlAllIngestedSessions survive the remaining migrations.
// Version 33 renamed the legacy harness values in that query's result.
const knownSessionsReuseFloor = 33

// sqlAllIngestedSessions reads every session with the dimension values a
// re-scan reuses. The metrics join is LEFT because a session can outlive its
// metrics row (prune deletes the metrics row before the session row), and a
// session dropped here is one a caller reading this as "everything the store
// holds" would treat as new and pay to resolve again. The dimension joins are
// LEFT to match the sibling session queries; a foreign key already guarantees
// the host slug row exists.
const sqlAllIngestedSessions = `SELECT
    s.session_id,
    s.model_harness,
    s.project_hash,
    COALESCE(h.git_remote, ''),
    COALESCE(s.git_branch, ''),
    COALESCE(s.git_worktree, ''),
    COALESCE(p.canonical_cwd, ''),
    COALESCE(m.title, ''),
    s.ingested_ms,
    s.schema_version
FROM sessions s
LEFT JOIN host_slugs h ON s.opaque_host_id = h.opaque_id
LEFT JOIN projects p ON s.project_hash = p.project_hash
LEFT JOIN session_metrics m ON s.session_id = m.session_id
ORDER BY s.start_ms DESC`

// AllIngestedSessions returns the recorded harness, stable project hash, remote,
// branch, worktree, canonical project directory, and title for every session in
// the store, with the ingest timestamp and metadata schema version the diff
// stage needs. It is the read a re-scan uses to answer "what do I already know
// about this session" without walking git again.
func (s *Store) AllIngestedSessions(ctx context.Context) ([]IngestedSessionRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: all ingested sessions take connection: %w", err)
	}
	defer s.pool.Put(conn)

	return allIngestedSessionsOnConn(conn)
}

func allIngestedSessionsOnConn(conn *sqlite.Conn) ([]IngestedSessionRow, error) {
	var rows []IngestedSessionRow
	err := sqlitex.ExecuteTransient(conn, sqlAllIngestedSessions, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, IngestedSessionRow{
				SessionID:     stmt.ColumnText(0),
				Harness:       stmt.ColumnText(1),
				ProjectHash:   stmt.ColumnText(2),
				GitRemote:     stmt.ColumnText(3),
				Branch:        stmt.ColumnText(4),
				GitWorktree:   stmt.ColumnText(5),
				CanonicalCwd:  stmt.ColumnText(6),
				Title:         stmt.ColumnText(7),
				IngestedMs:    stmt.ColumnInt64(8),
				SchemaVersion: int(stmt.ColumnInt64(9)),
			})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: all ingested sessions query: %w", err)
	}
	return rows, nil
}

// SessionByID returns a single session by ID, or nil if not found.
func (s *Store) SessionByID(ctx context.Context, sessionID string) (*SessionRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: session by id take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var row *SessionRow
	err = sqlitex.ExecuteTransient(conn, sqlSessionByID, &sqlitex.ExecOptions{
		Args: []any{sessionID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			r := scanSessionRow(stmt)
			row = &r
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: session by id query: %w", err)
	}
	return row, nil
}

// SessionDetailByID returns an extended session row with extra fields for the
// detail view (git_remote, pushed_at, canonical_cwd). Returns nil if not found.
func (s *Store) SessionDetailByID(ctx context.Context, sessionID string) (*SessionDetailRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: session detail by id take connection: %w", err)
	}
	defer s.pool.Put(conn)
	return sessionDetailByIDOnConn(conn, sessionID)
}

func sessionDetailByIDOnConn(conn *sqlite.Conn, sessionID string) (*SessionDetailRow, error) {
	return sessionDetailByIDOnConnMode(conn, sessionID, false)
}

// sessionDetailByIDOnConnMode reads the extended detail row. latestAttemptCounts
// selects the available-mode variant whose count columns resolve the latest
// attempt's own producer stats; it is set only by the available read
// of a session that actually has an attempt.
func sessionDetailByIDOnConnMode(conn *sqlite.Conn, sessionID string, latestAttemptCounts bool) (*SessionDetailRow, error) {
	query := sqlSessionDetailByID
	if latestAttemptCounts {
		query = sqlSessionDetailByIDLatestAttempt
	}
	var row *SessionDetailRow
	err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: []any{sessionID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			r := scanSessionDetailRow(stmt)
			row = &r
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: session detail by id query: %w", err)
	}
	return row, nil
}

// DashboardAggregates returns global aggregate metrics from daily_summary.
// When daily_summary has no rows, returns a zeroed DashboardRow (not nil, not error).
func (s *Store) DashboardAggregates(ctx context.Context) (*DashboardRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: dashboard aggregates take connection: %w", err)
	}
	defer s.pool.Put(conn)

	row := &DashboardRow{}
	err = sqlitex.ExecuteTransient(conn, sqlDashboardAggregates, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			row.TotalSessions = stmt.ColumnInt(0)
			row.TotalTokens = stmt.ColumnInt(1)
			row.AvgDurationMs = stmt.ColumnFloat(2)
			row.AvgTurns = stmt.ColumnFloat(3)
			row.ToolCallCount = stmt.ColumnInt(4)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: dashboard aggregates query: %w", err)
	}
	return row, nil
}

// HarnessCounts returns session counts grouped by model_harness from daily_summary_harness.
func (s *Store) HarnessCounts(ctx context.Context) (map[string]int, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: harness counts take connection: %w", err)
	}
	defer s.pool.Put(conn)

	counts := make(map[string]int)
	err = sqlitex.ExecuteTransient(conn, sqlHarnessCounts, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			counts[stmt.ColumnText(0)] = stmt.ColumnInt(1)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: harness counts query: %w", err)
	}
	return counts, nil
}

// DailySummaries returns all daily_summary rows ordered by date_utc DESC.
func (s *Store) DailySummaries(ctx context.Context) ([]DailySummaryRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: daily summaries take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var rows []DailySummaryRow
	err = sqlitex.ExecuteTransient(conn, sqlDailySummaries, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, DailySummaryRow{
				DateUTC:       stmt.ColumnText(0),
				SessionCount:  stmt.ColumnInt(1),
				TokensIn:      stmt.ColumnInt(2),
				TokensOut:     stmt.ColumnInt(3),
				TokensTotal:   stmt.ColumnInt(4),
				AvgDurationMs: stmt.ColumnFloat(5),
				AvgTurns:      stmt.ColumnFloat(6),
				ToolCallCount: stmt.ColumnInt(7),
			})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: daily summaries query: %w", err)
	}
	return rows, nil
}

// FilteredSessions returns sessions matching the given filter, ordered by start_ms DESC.
// Nil filter fields are ignored (no constraint applied for that field).
func (s *Store) FilteredSessions(ctx context.Context, f SessionFilter) ([]SessionRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: filtered sessions take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var conditions []string
	var args []any
	if f.ModelHarness != nil {
		conditions = append(conditions, "s.model_harness = ?")
		args = append(args, *f.ModelHarness)
	}
	if f.ProjectHash != nil {
		conditions = append(conditions, "s.project_hash = ?")
		args = append(args, *f.ProjectHash)
	}
	if f.HostSlug != nil {
		// V23+: sessions stores opaque_host_id; sqlAllSessions already JOINs host_slugs h.
		// Filter on the human-readable slug column from the JOIN.
		conditions = append(conditions, "h.host_slug = ?")
		args = append(args, *f.HostSlug)
	}
	if f.StartFrom != nil {
		conditions = append(conditions, "s.start_ms >= ?")
		args = append(args, *f.StartFrom)
	}
	if f.StartBefore != nil {
		conditions = append(conditions, "s.start_ms < ?")
		args = append(args, *f.StartBefore)
	}

	query := sqlAllSessions
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY s.start_ms DESC"

	var rows []SessionRow
	err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, scanSessionRow(stmt))
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: filtered sessions query: %w", err)
	}
	return rows, nil
}

// SessionSourceInfo holds the source file location and provider for a session transcript.
type SessionSourceInfo struct {
	SourcePath   string
	SourceFormat schema.SourceFormat
	Harness      string // model_harness value (e.g. "claude-code", "opencode")
}

// SessionSourceInfo returns the source file path, format, and provider for a session.
// Returns nil, nil if the session ID does not exist in the store.
func (s *Store) SessionSourceInfo(ctx context.Context, sessionID string) (*SessionSourceInfo, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store.SessionSourceInfo: take connection for session %q: %w", sessionID, err)
	}
	defer s.pool.Put(conn)

	var info *SessionSourceInfo
	err = sqlitex.ExecuteTransient(conn,
		`SELECT source_path, source_format, model_harness FROM sessions WHERE session_id = ?`,
		&sqlitex.ExecOptions{
			Args: []any{sessionID},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				sf := schema.SourceFormat(stmt.ColumnText(1))
				if !sf.IsValid() {
					slog.Warn("store: invalid source_format in DB", "session_id", sessionID, "value", stmt.ColumnText(1))
				}
				info = &SessionSourceInfo{
					SourcePath:   stmt.ColumnText(0),
					SourceFormat: sf,
					Harness:      stmt.ColumnText(2),
				}
				return nil
			},
		})
	if err != nil {
		return nil, fmt.Errorf("store.SessionSourceInfo: query for session %q: %w", sessionID, err)
	}
	return info, nil
}

// BulkLookupSessionLocations returns host_slug and parent_id for all given
// session IDs in a single query. Sessions not found in the DB are omitted
// from the returned map (not an error).
//
// As with LookupSessionLocation, the parent_id is the availability cache, not
// the parent answer: it exists so callers can locate on-disk directories. A
// consumer that answers a parent question reads the parent rule instead.
func (s *Store) BulkLookupSessionLocations(ctx context.Context, sessionIDs []ingest.SessionID) (map[ingest.SessionID]ingest.SessionLocation, error) {
	if len(sessionIDs) == 0 {
		return map[ingest.SessionID]ingest.SessionLocation{}, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("bulk lookup session locations: take conn: %w", err)
	}
	defer s.pool.Put(conn)

	// Build: SELECT s.session_id, h.host_slug, COALESCE(s.parent_id,''), s.ingested_ms, s.schema_version
	//        FROM sessions s JOIN host_slugs h ON s.opaque_host_id = h.opaque_id
	//        WHERE s.session_id IN (?,?,?,...)
	// V23+: host_slug is no longer a column on sessions; must JOIN host_slugs.
	// V8 diff: ingested_ms and schema_version are also fetched for DB-first diff stage.
	placeholders := make([]string, len(sessionIDs))
	args := make([]any, len(sessionIDs))
	for i, id := range sessionIDs {
		placeholders[i] = "?"
		args[i] = string(id)
	}
	// Readiness is the publication binding plus a metadata schema this build
	// reads as current. The binding half is shared, so it cannot drift from the
	// binding that captured index state reports. The schema half binds the
	// readable set rather than the current version exactly, so a declared
	// refresh-free schema bump does not make every stored capture read as
	// needing a re-ingest.
	readableVersions := ingest.ReadableMetadataSchemaVersions()
	schemaPlaceholders := make([]string, len(readableVersions))
	schemaArgs := make([]any, len(readableVersions))
	for i, version := range readableVersions {
		schemaPlaceholders[i] = "?"
		schemaArgs[i] = version
	}
	q := `SELECT s.session_id, h.host_slug, COALESCE(s.parent_id,''), s.ingested_ms, s.schema_version,
s.project_hash,s.opaque_host_id,h.git_remote,s.publication_capture_revision,
CASE WHEN ` + publicationBindingSQL + ` AND p.schema_version IN (` + strings.Join(schemaPlaceholders, ",") + `) THEN 1 ELSE 0 END,
p.metadata_json,p.metadata_hash,p.content_hash,COALESCE(s.session_cwd,''),s.cwd_provenance_kind,s.source_fingerprint,
c.status,c.full_capture_sha256,c.publication_capture_revision,COALESCE(c.failure_code,''),COALESCE(c.capture_format,''),s.adapter_version,
s.index_version,s.indexed_input_hash,COALESCE(c.transcript_origin,0)
FROM sessions s
JOIN host_slugs h ON s.opaque_host_id = h.opaque_id
LEFT JOIN session_publication_metadata p ON p.session_id=s.session_id
LEFT JOIN session_content_captures c ON c.session_id=s.session_id
WHERE s.session_id IN (` +
		strings.Join(placeholders, ",") + ")"

	result := make(map[ingest.SessionID]ingest.SessionLocation, len(sessionIDs))
	err = sqlitex.ExecuteTransient(conn, q, &sqlitex.ExecOptions{
		Args: append(schemaArgs, args...),
		ResultFunc: func(stmt *sqlite.Stmt) error {
			id, parseErr := schema.NewSessionID(stmt.ColumnText(0))
			if parseErr != nil {
				return parseErr
			}
			projectHash, parseErr := schema.NewProjectHash(stmt.ColumnText(5))
			if parseErr != nil {
				return parseErr
			}
			readiness := ingest.PublicationNeedsIngest
			contentPublishable, contentRevision, captureErr := publicationContentCertificate(stmt, 16)
			eligible := publicationContentBound(contentPublishable, contentRevision, stmt.ColumnInt64(8))
			if stmt.ColumnInt(9) == 1 && publicationLocationSnapshotValid(stmt) && captureErr == nil && eligible {
				readiness = ingest.PublicationReady
			}
			ingestedMs := stmt.ColumnInt64(3)
			schemaVersion := int(stmt.ColumnInt64(4))
			var adapterVersion *int
			if stmt.ColumnType(21) != sqlite.TypeNull {
				value := stmt.ColumnInt(21)
				adapterVersion = &value
			}
			var sourceFingerprint []byte
			if stmt.ColumnType(15) != sqlite.TypeNull {
				sourceFingerprint = make([]byte, stmt.ColumnLen(15))
				stmt.ColumnBytes(15, sourceFingerprint)
			}
			// The capture failure code is read in the same bulk snapshot as the
			// rest of the location. An unknown code fails the whole lookup: the
			// DIFF classifier acts on this value, so a code this build cannot
			// name must never read as "no refusal" and let a refusal be
			// re-parsed on every harvest.
			failureCode, codeErr := ingest.NewContentCaptureFailureCode(stmt.ColumnText(19))
			if codeErr != nil {
				return fmt.Errorf("bulk lookup session locations: stored content capture failure code for session %s is not recognized: %w; restore valid capture state", id, codeErr)
			}
			var indexedInputHash *string
			if stmt.ColumnType(23) != sqlite.TypeNull {
				hash := stmt.ColumnText(23)
				indexedInputHash = &hash
			}
			transcriptOrigin, originErr := ingest.NewTranscriptOrigin(stmt.ColumnInt(24))
			if originErr != nil {
				return fmt.Errorf("bulk lookup session locations: stored transcript origin for session %s is not recognized: %w; restore valid capture state", id, originErr)
			}
			result[id] = ingest.SessionLocation{
				ProjectHash:             projectHash,
				OpaqueHostID:            stmt.ColumnText(6),
				GitRemote:               nullableColumnText(stmt, 7),
				CaptureRevision:         stmt.ColumnInt64(8),
				PublicationBound:        stmt.ColumnInt(9) == 1,
				PublicationReadiness:    readiness,
				HostSlug:                stmt.ColumnText(1),
				ParentID:                stmt.ColumnText(2),
				IngestedMs:              &ingestedMs,
				AdapterVersion:          adapterVersion,
				SchemaVersion:           schemaVersion,
				SourceFingerprint:       sourceFingerprint,
				SourceEvidenceSupported: true,
				ContentFailureCode:      failureCode,
				ContentPublishable:      captureErr == nil && contentPublishable,
				IndexerVersion:          stmt.ColumnInt(22),
				IndexedInputHash:        indexedInputHash,
				TranscriptOrigin:        transcriptOrigin,
			}
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("bulk lookup session locations: %w", err)
	}
	return result, nil
}

// buildSessionListFilterWhere constructs the WHERE conditions and bind arguments for a
// SessionListFilter. It is the single source of truth for filter → SQL mapping shared by
// ListSessionsFiltered and CountSessionsFiltered; keeping them in sync is guaranteed by
// delegation — neither re-implements the predicate independently.
//
// Project name matching (f.ProjectName) uses a two-step priority:
//  1. canonical_remote LIKE '%X%'  (preferred: git remote URL contains name)
//  2. fallback: basename(canonical_cwd) = X when canonical_remote is NULL or no match
//
// Tag filtering (f.Tag) uses SQLite json_each() over the sessions.tags JSON array.
func buildSessionListFilterWhere(f SessionListFilter) (conditions []string, args []any) {
	return buildSessionListFilterWhereForSchema(f, true)
}

func buildSessionListFilterWhereForSchema(f SessionListFilter, hasMappingSet bool) (conditions []string, args []any) {
	// Exact session id — the most selective filter (primary key).
	if f.SessionID != nil {
		conditions = append(conditions, "s.session_id = ?")
		args = append(args, *f.SessionID)
	}

	// Main sessions only. An exact session id still answers its row, child or not.
	if f.MainOnly && f.SessionID == nil {
		conditions = append(conditions, "NOT "+LogicalChildSQL("s"))
	}

	// Base SessionFilter conditions.
	if f.ModelHarness != nil {
		conditions = append(conditions, "s.model_harness = ?")
		args = append(args, *f.ModelHarness)
	}
	if f.ProjectHash != nil {
		conditions = append(conditions, "s.project_hash = ?")
		args = append(args, *f.ProjectHash)
	}
	if f.HostSlug != nil {
		conditions = append(conditions, "h.host_slug = ?")
		args = append(args, *f.HostSlug)
	}
	if f.StartFrom != nil {
		conditions = append(conditions, "s.start_ms >= ?")
		args = append(args, *f.StartFrom)
	}
	if f.StartBefore != nil {
		conditions = append(conditions, "s.start_ms < ?")
		args = append(args, *f.StartBefore)
	}

	// Tag filter: use json_each over the sessions.tags JSON array.
	// tags is a JSON array like ["bugfix","wip"]. json_each() treats s.tags as a virtual table.
	if f.Tag != nil {
		conditions = append(conditions,
			"EXISTS (SELECT 1 FROM json_each(s.tags) WHERE json_each.value = ?)")
		args = append(args, *f.Tag)
	}

	// ProjectName filter: canonical_remote LIKE '%X%' first, fallback to basename(canonical_cwd).
	// The fallback fires when canonical_remote IS NULL OR when it exists but does NOT contain X.
	// SUBSTR trick: extracts the last N characters of canonical_cwd where N = LENGTH(pname),
	// then compares case-insensitively. This avoids SQLite's lack of a basename() function.
	if f.ProjectName != nil {
		pname := *f.ProjectName
		conditions = append(conditions,
			"(p.canonical_remote LIKE '%' || ? || '%'"+
				" OR ("+
				"   (p.canonical_remote IS NULL OR p.canonical_remote NOT LIKE '%' || ? || '%')"+
				"   AND p.canonical_cwd IS NOT NULL"+
				"   AND LOWER(?) = LOWER(SUBSTR(p.canonical_cwd, LENGTH(p.canonical_cwd) - LENGTH(?) + 1))"+
				" ))",
		)
		args = append(args, pname, pname, pname, pname)
	}

	// Workflow facets: every named facet must hold.
	for _, facet := range f.Facets {
		conditions = append(conditions, sessionFacetSQL(facet, hasMappingSet))
	}

	// Turn bounds read the turns column a row shows, which prints a missing
	// count as 0, so a session with no count is a session with no turns.
	if f.MinTurns != nil {
		conditions = append(conditions, "COALESCE("+sqlSessionConversationTurnCount+", 0) >= ?")
		args = append(args, *f.MinTurns)
	}
	if f.MaxTurns != nil {
		conditions = append(conditions, "COALESCE("+sqlSessionConversationTurnCount+", 0) <= ?")
		args = append(args, *f.MaxTurns)
	}
	return conditions, args
}

// ListSessionsFiltered returns sessions matching the given SessionListFilter,
// ordered per f.SortField and f.SortDesc. All nil/zero filter fields are ignored.
func (s *Store) ListSessionsFiltered(ctx context.Context, f SessionListFilter) ([]SessionRow, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: ListSessionsFiltered take connection: %w", err)
	}
	defer s.pool.Put(conn)

	hasMappingSet := true
	if len(f.Facets) > 0 {
		hasMappingSet, err = mappingSetColumnOnConn(conn)
		if err != nil {
			return nil, fmt.Errorf("store: ListSessionsFiltered inspect schema: %w", err)
		}
	}
	conditions, args := buildSessionListFilterWhereForSchema(f, hasMappingSet)

	// Build ORDER BY clause.
	sortCol := sortFieldToColumn(f.SortField)
	dir := "DESC"
	if !f.SortDesc {
		dir = "ASC"
	}

	query := sqlAllSessions
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY " + sortCol + " " + dir

	if f.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", f.Limit)
	}

	var rows []SessionRow
	err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rows = append(rows, scanSessionRow(stmt))
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: ListSessionsFiltered query: %w", err)
	}
	return rows, nil
}

// CountSessionsFiltered returns the number of sessions that match f (ignoring Limit).
// It uses the same WHERE predicate as ListSessionsFiltered via the shared
// buildSessionListFilterWhere helper, so the two counts can never drift.
func (s *Store) CountSessionsFiltered(ctx context.Context, f SessionListFilter) (int, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return 0, fmt.Errorf("store: CountSessionsFiltered take connection: %w", err)
	}
	defer s.pool.Put(conn)

	hasMappingSet := true
	if len(f.Facets) > 0 {
		hasMappingSet, err = mappingSetColumnOnConn(conn)
		if err != nil {
			return 0, fmt.Errorf("store: CountSessionsFiltered inspect schema: %w", err)
		}
	}
	conditions, args := buildSessionListFilterWhereForSchema(f, hasMappingSet)

	// COUNT(*) over the same JOIN as sqlAllSessions. We omit session_metrics columns
	// because COUNT only needs the FK join for WHERE predicates that reference metric cols.
	// The base FROM+JOIN is identical so the WHERE clause applies identically.
	query := `SELECT COUNT(*) FROM sessions s
JOIN session_metrics m ON s.session_id = m.session_id
JOIN projects p ON s.project_hash = p.project_hash
LEFT JOIN host_slugs h ON s.opaque_host_id = h.opaque_id
LEFT JOIN session_captured_stats c ON c.session_id = s.session_id`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	var count int
	err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			count = stmt.ColumnInt(0)
			return nil
		},
	})
	if err != nil {
		return 0, fmt.Errorf("store: CountSessionsFiltered query: %w", err)
	}
	return count, nil
}

// sortFieldToColumn maps a SessionSortField to the SQL column expression used for ORDER BY.
func sortFieldToColumn(f defaults.SessionSortField) string {
	switch f {
	case defaults.SessionSortTurns:
		// Sorts by the conversation turn count, the turns column a row shows.
		// sqlAllSessions carries the captured stats join, so this expression
		// is valid wherever it sorts.
		return sqlSessionConversationTurnCount
	case defaults.SessionSortTokens:
		// tokens_total in sqlAllSessions is COALESCE(m.input_tokens, 0); use m.input_tokens for sort.
		return "COALESCE(m.input_tokens, 0)"
	case defaults.SessionSortProject:
		return "COALESCE(p.canonical_cwd, p.project_hash)"
	default: // SessionSortDate and any unknown value
		return "s.start_ms"
	}
}

// FirstUserMessage returns the content_preview of the first user message (depth=0)
// in a session, shortened by listPreview for a list to show. Returns "" if
// no user entries exist or the session does not exist.
func (s *Store) FirstUserMessage(ctx context.Context, sessionID string) (_ string, retErr error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return "", fmt.Errorf("store: FirstUserMessage take connection: %w", err)
	}
	defer s.pool.Put(conn)
	endSnapshot := sqlitex.Save(conn)
	defer endSnapshot(&retErr)
	if err := s.validateIndexFormatIDsOnConn(conn, []string{sessionID}); err != nil {
		return "", err
	}

	shimmed, err := shimmedOnConn(conn, sessionID)
	if err != nil {
		return "", err
	}
	if shimmed {
		return shimFirstUserPreview(conn, sessionID)
	}

	const q = `SELECT content_preview FROM session_entries
WHERE session_id = ? AND role = 'user' AND depth = 0
ORDER BY entry_index ASC LIMIT 1`

	var preview string
	err = sqlitex.ExecuteTransient(conn, q, &sqlitex.ExecOptions{
		Args: []any{sessionID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			if stmt.ColumnType(0) != sqlite.TypeNull {
				preview = stmt.ColumnText(0)
			}
			return nil
		},
	})
	if err != nil {
		return "", fmt.Errorf("store: FirstUserMessage query for session %q: %w", sessionID, err)
	}

	return listPreview(preview), nil
}

// FirstUserMessageBulk returns the content_preview of the first user message (depth=0)
// for each session in sessionIDs, using bounded IN(...) queries. Sessions that have no
// user entry are OMITTED from the returned map (the caller should treat a missing key as
// an empty preview — this matches the current behavior of FirstUserMessage returning "").
//
// All previews are shortened by listPreview, as the single-row FirstUserMessage
// is.
func (s *Store) FirstUserMessageBulk(ctx context.Context, sessionIDs []string) (_ map[string]string, retErr error) {
	if len(sessionIDs) == 0 {
		return map[string]string{}, nil
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: FirstUserMessageBulk take connection: %w", err)
	}
	defer s.pool.Put(conn)
	endSnapshot := sqlitex.Save(conn)
	defer endSnapshot(&retErr)
	if err := s.validateIndexFormatIDsOnConn(conn, sessionIDs); err != nil {
		return nil, err
	}

	// Bulk previews span both representations: partition the batch once,
	// then run each side's bounded query and merge the maps.
	shimmed, err := shimmedIDsOnConn(conn, sessionIDs)
	if err != nil {
		return nil, err
	}
	var mirrorIDs, shimIDs []string
	for _, id := range sessionIDs {
		if shimmed[id] {
			shimIDs = append(shimIDs, id)
		} else {
			mirrorIDs = append(mirrorIDs, id)
		}
	}
	result := make(map[string]string, len(sessionIDs))
	if len(shimIDs) > 0 {
		shimResult, err := shimFirstUserPreviewBulk(conn, shimIDs)
		if err != nil {
			return nil, err
		}
		for sid, preview := range shimResult {
			result[sid] = preview
		}
	}
	sessionIDs = mirrorIDs

	for start := 0; start < len(sessionIDs); start += indexFormatReadBatchSize {
		selectedIDs := sessionIDs[start:min(start+indexFormatReadBatchSize, len(sessionIDs))]
		// Keep every projection query below SQLite's variable limit.
		// The subquery per-session MIN(entry_index) picks the first user message per session.
		placeholders := make([]string, len(selectedIDs))
		args := make([]any, len(selectedIDs))
		for i, id := range selectedIDs {
			placeholders[i] = "?"
			args[i] = id
		}
		q := `SELECT session_id, content_preview FROM session_entries
WHERE role = 'user' AND depth = 0
  AND (session_id, entry_index) IN (
    SELECT session_id, MIN(entry_index)
    FROM session_entries
    WHERE session_id IN (` + strings.Join(placeholders, ", ") + `) AND role = 'user' AND depth = 0
    GROUP BY session_id
  )`

		err = sqlitex.ExecuteTransient(conn, q, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				sid := stmt.ColumnText(0)
				var preview string
				if stmt.ColumnType(1) != sqlite.TypeNull {
					preview = stmt.ColumnText(1)
				}
				result[sid] = listPreview(preview)
				return nil
			},
		})
		if err != nil {
			return nil, fmt.Errorf("store: FirstUserMessageBulk query: %w", err)
		}
	}
	return result, nil
}

// SessionTitlesBulk returns the stored display title for each named session
// that has one, keyed by session id. A session with no stored title is absent
// from the map so a caller falls back to its preview or identifier. It is one
// bounded statement per batch, so a grouped page carries titles without a
// per-row read.
func (s *Store) SessionTitlesBulk(ctx context.Context, sessionIDs []string) (map[string]string, error) {
	if len(sessionIDs) == 0 {
		return map[string]string{}, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: SessionTitlesBulk take connection: %w; no stored titles were read; restore database access and retry", err)
	}
	defer s.pool.Put(conn)

	result := make(map[string]string, len(sessionIDs))
	for start := 0; start < len(sessionIDs); start += indexFormatReadBatchSize {
		selected := sessionIDs[start:min(start+indexFormatReadBatchSize, len(sessionIDs))]
		placeholders := make([]string, len(selected))
		args := make([]any, len(selected))
		for i, id := range selected {
			placeholders[i] = "?"
			args[i] = id
		}
		query := `SELECT session_id, title FROM session_metrics
WHERE title IS NOT NULL AND session_id IN (` + strings.Join(placeholders, ", ") + `)`
		if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				if stmt.ColumnType(1) != sqlite.TypeNull {
					result[stmt.ColumnText(0)] = stmt.ColumnText(1)
				}
				return nil
			},
		}); err != nil {
			return nil, fmt.Errorf("store: SessionTitlesBulk query: %w; no stored titles were read; inspect the store and retry", err)
		}
	}
	return result, nil
}

// LeadingUserMessagesBulk returns at most perSession leading depth-zero user
// previews per session, in entry_index order. Sessions without user entries are
// omitted; NULL previews are empty elements, not missing records. Each element
// is cut at SessionPreviewMaxChars runes and carries no mark of the cut, because
// origin rules match on this text; FirstUserMessage is for a list to show.
func (s *Store) LeadingUserMessagesBulk(ctx context.Context, sessionIDs []string, perSession int) (_ map[string][]string, retErr error) {
	if perSession < 1 {
		return nil, fmt.Errorf("store: LeadingUserMessagesBulk cannot read leading previews with perSession=%d: a non-positive cap would discard all evidence while reporting success; no previews were read; pass a per-session cap of at least 1", perSession)
	}
	if len(sessionIDs) == 0 {
		return map[string][]string{}, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: LeadingUserMessagesBulk take connection: %w", err)
	}
	defer s.pool.Put(conn)
	endSnapshot := sqlitex.Save(conn)
	defer endSnapshot(&retErr)
	if err := s.validateIndexFormatIDsOnConn(conn, sessionIDs); err != nil {
		return nil, err
	}

	shimmed, err := shimmedIDsOnConn(conn, sessionIDs)
	if err != nil {
		return nil, err
	}
	var mirrorIDs, shimIDs []string
	for _, id := range sessionIDs {
		if shimmed[id] {
			shimIDs = append(shimIDs, id)
		} else {
			mirrorIDs = append(mirrorIDs, id)
		}
	}
	result := make(map[string][]string, len(sessionIDs))
	if len(shimIDs) > 0 {
		shimResult, err := shimLeadingUserPreviewsBulk(conn, shimIDs, perSession)
		if err != nil {
			return nil, err
		}
		for sid, previews := range shimResult {
			result[sid] = previews
		}
	}
	sessionIDs = mirrorIDs

	for start := 0; start < len(sessionIDs); start += indexFormatReadBatchSize {
		selectedIDs := sessionIDs[start:min(start+indexFormatReadBatchSize, len(sessionIDs))]
		placeholders := make([]string, len(selectedIDs))
		args := make([]any, len(selectedIDs), len(selectedIDs)+1)
		for i, id := range selectedIDs {
			placeholders[i] = "?"
			args[i] = id
		}
		args = append(args, perSession)
		q := `SELECT session_id, content_preview, rn FROM (
  SELECT session_id, content_preview,
    ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY entry_index ASC) AS rn
  FROM session_entries
  WHERE session_id IN (` + strings.Join(placeholders, ", ") + `) AND role = 'user' AND depth = 0
) WHERE rn <= ? ORDER BY session_id, rn`
		err = sqlitex.ExecuteTransient(conn, q, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				sid := stmt.ColumnText(0)
				// Repeated requested IDs in later batches must not duplicate records.
				if stmt.ColumnInt(2) == 1 {
					result[sid] = nil
				}
				var preview string
				if stmt.ColumnType(1) != sqlite.TypeNull {
					preview = stmt.ColumnText(1)
				}
				result[sid] = append(result[sid], TruncateToRunes(preview, defaults.SessionPreviewMaxChars))
				return nil
			},
		})
		if err != nil {
			return nil, fmt.Errorf("store: LeadingUserMessagesBulk query: %w", err)
		}
	}
	return result, nil
}

// previewCutMark ends a preview that leaves out the rest of its message.
const previewCutMark = "…"

// listPreview shortens a first message to one a list can show: at most
// SessionPreviewMaxChars runes, the mark included, and cut between words where
// it can. A message that fits is returned as it is, so the mark always means
// that something is left out. It is display text: nothing matches on it.
func listPreview(s string) string {
	if utf8.RuneCountInString(s) <= defaults.SessionPreviewMaxChars {
		return s
	}
	room := defaults.SessionPreviewMaxChars - utf8.RuneCountInString(previewCutMark)
	cut := TruncateToRunes(s, room)
	next, _ := utf8.DecodeRuneInString(s[len(cut):])
	if !unicode.IsSpace(next) {
		// Without a word to end on in the second half, such as in a long path or
		// in a language written without spaces, the cut stays where it is.
		if at := strings.LastIndexFunc(cut, unicode.IsSpace); at >= len(cut)/2 {
			cut = cut[:at]
		}
	}
	return strings.TrimRightFunc(cut, unicode.IsSpace) + previewCutMark
}

// TruncateToRunes truncates s to at most maxRunes Unicode code points.
// It always returns a valid UTF-8 string (no split multi-byte sequences).
// Exported so that other packages, including CLI formatting, can reuse the
// canonical rune-safe truncator without spawning a second implementation.
func TruncateToRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	i := 0
	count := 0
	for j := range s {
		if count == maxRunes {
			i = j
			break
		}
		count++
	}
	return s[:i]
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// scanSessionDetailRow reads a SessionDetailRow from the current statement.
// Columns 0-40 are scanned by scanSessionRow (33 = s.indexed_at, 34-36 = the
// thinking level, 37 = the conversation turn count, 38 = active_generation_id,
// 39 = owner_claim_id, 40 = adapter_version);
// columns 41-43 are the extra detail fields.
func scanSessionDetailRow(stmt *sqlite.Stmt) SessionDetailRow {
	row := SessionDetailRow{
		SessionRow: scanSessionRow(stmt),
	}
	// Column 41: h.git_remote (nullable)
	if stmt.ColumnType(41) != sqlite.TypeNull {
		v := stmt.ColumnText(41)
		row.GitRemote = &v
	}
	// Column 42: s.pushed_at (nullable)
	if stmt.ColumnType(42) != sqlite.TypeNull {
		v := stmt.ColumnInt64(42)
		row.PushedAt = &v
	}
	// Column 43: p.canonical_cwd (V23+: was project_path)
	row.ProjectPath = stmt.ColumnText(43)
	return row
}

// scanSessionRow reads a SessionRow from the current statement position.
// Column order must match sqlAllSessions.
func scanSessionRow(stmt *sqlite.Stmt) SessionRow {
	row := SessionRow{
		SessionID:             stmt.ColumnText(0),
		ModelHarness:          stmt.ColumnText(1),
		ModelID:               stmt.ColumnText(2),
		HostSlug:              stmt.ColumnText(3),
		ProjectHash:           stmt.ColumnText(4),
		ProjectName:           stmt.ColumnText(5),
		StartMs:               stmt.ColumnInt64(6),
		EndMs:                 stmt.ColumnInt64(7),
		TurnCount:             stmt.ColumnInt(10),
		ConversationTurnCount: stmt.ColumnInt(37),
		ToolCalls:             stmt.ColumnInt(11),
		InputTokens:           stmt.ColumnInt(12),
		OutputTokens:          stmt.ColumnInt(13),
		TokensTotal:           stmt.ColumnInt(14),
		DurationMinutes:       stmt.ColumnFloat(15),
	}

	// Nullable columns: git_branch (col 8), tool_version (col 9)
	if stmt.ColumnType(8) != sqlite.TypeNull {
		v := stmt.ColumnText(8)
		row.GitBranch = &v
	}
	if stmt.ColumnType(9) != sqlite.TypeNull {
		v := stmt.ColumnText(9)
		row.ToolVersion = &v
	}

	// Quality columns from session_metrics (cols 16–28, all nullable).
	if stmt.ColumnType(16) != sqlite.TypeNull {
		v := stmt.ColumnText(16)
		row.Title = &v
	}
	if stmt.ColumnType(17) != sqlite.TypeNull {
		v := stmt.ColumnText(17)
		row.Outcome = &v
	}
	if stmt.ColumnType(18) != sqlite.TypeNull {
		v := stmt.ColumnText(18)
		row.Scope = &v
	}
	if stmt.ColumnType(19) != sqlite.TypeNull {
		row.FilesTouched = stmt.ColumnInt(19)
	}
	if stmt.ColumnType(20) != sqlite.TypeNull {
		row.LinesChanged = stmt.ColumnInt(20)
	}
	if stmt.ColumnType(21) != sqlite.TypeNull {
		row.RetryLoops = stmt.ColumnInt(21)
	}
	if stmt.ColumnType(22) != sqlite.TypeNull {
		row.RetryTokensWasted = stmt.ColumnInt(22)
	}
	if stmt.ColumnType(23) != sqlite.TypeNull {
		row.WithinSessionReverts = stmt.ColumnInt(23)
	}
	if stmt.ColumnType(24) != sqlite.TypeNull {
		row.SignalDensity = stmt.ColumnFloat(24)
	}
	if stmt.ColumnType(25) != sqlite.TypeNull {
		row.SpecQualityScore = stmt.ColumnFloat(25)
	}
	if stmt.ColumnType(26) != sqlite.TypeNull {
		row.ExplorationRatio = stmt.ColumnFloat(26)
	}
	if stmt.ColumnType(27) != sqlite.TypeNull {
		row.ScopeBreadth = stmt.ColumnInt(27)
	}
	if stmt.ColumnType(28) != sqlite.TypeNull {
		row.DiscoveryTurns = stmt.ColumnInt(28)
	}

	// Column 29: the logical parent (nullable — set for subagent sessions).
	if stmt.ColumnType(29) != sqlite.TypeNull {
		v := stmt.ColumnText(29)
		row.ParentID = &v
	}

	// Column 30: p.canonical_remote (nullable — git remote URL from projects table)
	if stmt.ColumnType(30) != sqlite.TypeNull {
		v := stmt.ColumnText(30)
		row.CanonicalRemote = &v
	}

	// Column 31: s.git_worktree (COALESCE'd to an empty string)
	row.GitWorktree = stmt.ColumnText(31)
	row.RecordedWorktree = row.GitWorktree

	// Column 32: s.session_origin. NOT NULL with a CHECK over the three menu
	// tokens, so it always arrives as a value sessionorigin.Parse accepts.
	row.SessionOrigin = stmt.ColumnText(32)

	// Column 33: s.indexed_at (nullable). NULL until the session completes an
	// index pass; a populated value means its entries exist and it is viewable.
	if stmt.ColumnType(33) != sqlite.TypeNull {
		v := stmt.ColumnInt64(33)
		row.IndexedAt = &v
	}

	// Columns 34-35: s.thinking_level / s.thinking_level_raw (nullable). NULL
	// reads back as empty, which means unknown (never off).
	row.ThinkingLevel = schema.ThinkingLevel(stmt.ColumnText(34))
	row.ThinkingLevelRaw = schema.ThinkingLevelRaw(stmt.ColumnText(35))

	// Column 36: s.thinking_level_history (nullable JSON array). NULL reads back
	// as nil (no change observed), never as an empty history.
	if stmt.ColumnType(36) != sqlite.TypeNull {
		if err := json.Unmarshal([]byte(stmt.ColumnText(36)), &row.ThinkingLevelHistory); err != nil {
			// A stored value that cannot be decoded is corrupt evidence, not an
			// absent history. Keep the read total rather than fabricating a
			// history: the session still resolves, but surface the corruption
			// with an actionable diagnostic instead of silently conflating it
			// with "no change observed".
			slog.Warn("store: corrupt thinking_level_history JSON in DB; serving no history for this session",
				"session_id", row.SessionID,
				"error", err,
				"fix", "re-index the session from its source so the stored history is rewritten as valid JSON")
			row.ThinkingLevelHistory = nil
		}
	}

	// Column 38: s.active_generation_id IS NOT NULL
	row.HasActiveGeneration = stmt.ColumnInt(38) == 1

	// Column 39: s.owner_claim_id (nullable claim pointer).
	if stmt.ColumnCount() > 39 && stmt.ColumnType(39) != sqlite.TypeNull {
		v := stmt.ColumnText(39)
		row.OwnerClaimID = &v
	}
	// Column 40: s.adapter_version (nullable producer stamp).
	if stmt.ColumnCount() > 40 && stmt.ColumnType(40) != sqlite.TypeNull {
		v := stmt.ColumnInt(40)
		row.AdapterVersion = &v
	}

	return row
}
