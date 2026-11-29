package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// ErrSessionNotFound reports that no stored session exists for the requested ID.
var ErrSessionNotFound = errors.New("session not found")

// PartitionCutRow describes one folded turn's structural metadata and zero-blob
// byte length inside a served partition.
type PartitionCutRow struct {
	Position        int
	PartitionID     int
	FirstEntryIndex int
	LastEntryIndex  int
	EntryCount      int
	RecordedIndex   int
	Role            schema.Role
	EntryType       schema.EntryType
	Depth           int
	HasProse        bool
	ByteLength      int
	DisplayNumber   string
	ResumeBoundary  schema.EarlierHistoryState
}

// PartitionHistoryMeta holds the zero-blob structural cut rows for one
// on-demand history section (e.g. an OpenCode fork's uncertain_unresolved prefix).
type PartitionHistoryMeta struct {
	SectionIndex int
	PartitionID  int
	State        schema.EarlierHistoryState
	Rows         []PartitionCutRow
}

// PartitionCutMetadata is the complete zero-blob structural index for one
// stored session's positioned v=2 timeline reads.
type PartitionCutMetadata struct {
	SessionID      schema.SessionID
	Revision       string
	Representation string
	Harness        schema.Harness
	Model          string
	ContentHash    string
	Validation     schema.TranscriptReadValidation
	NativePresence schema.TranscriptNativePresence
	MainRows       []PartitionCutRow
	History        []PartitionHistoryMeta
}

// ReadSessionRepresentation returns the session-scoped representation token
// ("generation:<id>" for V2 managed generations, "v1:<contentHash>" for V1)
// and the current store revision using primary-key lookups only.
func (s *Store) ReadSessionRepresentation(ctx context.Context, id ingest.SessionID) (representation, revision string, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return "", "", fmt.Errorf("store: read session representation take connection: %w", err)
	}
	defer s.pool.Put(conn)
	return readSessionRepresentationOnConn(conn, schema.SessionID(id))
}

func readSessionRepresentationOnConn(conn *sqlite.Conn, id schema.SessionID) (representation, revision string, err error) {
	var found bool
	var activeGen string
	var contentHash string
	if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(active_generation_id, ''), COALESCE(session_entries_hash, COALESCE(artifact_hash, '')) FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			activeGen = stmt.ColumnText(0)
			contentHash = stmt.ColumnText(1)
			return nil
		},
	}); err != nil {
		return "", "", fmt.Errorf("store: read session representation for %s: %w", id, err)
	}
	if !found {
		return "", "", fmt.Errorf("store: session %s: %w", id, ErrSessionNotFound)
	}
	rev, err := readRevisionOnConn(conn)
	if err != nil {
		return "", "", err
	}
	if activeGen != "" {
		return "generation:" + activeGen, rev, nil
	}
	if contentHash == "" {
		contentHash = string(id)
	}
	return "v1:" + contentHash, rev, nil
}

func readRevisionOnConn(conn *sqlite.Conn) (string, error) {
	var rev int64
	if err := sqlitex.ExecuteTransient(conn, `SELECT revision FROM store_state WHERE id = 1`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			rev = stmt.ColumnInt64(0)
			return nil
		},
	}); err != nil {
		return "", fmt.Errorf("store: read store revision: %w", err)
	}
	return strconv.FormatInt(rev, 10), nil
}

// ReadSessionDetailHeader builds a metadata-only SessionDetailHeaderPayload
// using primary-key SQLite lookups only: zero session_entry_bodies scan, zero
// content blob reads, and zero retainedUnknown projection.
func (s *Store) ReadSessionDetailHeader(ctx context.Context, id ingest.SessionID) (*schema.SessionDetailHeaderPayload, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: read session detail header take connection: %w", err)
	}
	defer s.pool.Put(conn)

	detailRow, err := sessionDetailByIDOnConn(conn, string(id))
	if err != nil {
		return nil, fmt.Errorf("store: read session detail header for %s: %w", id, err)
	}
	if detailRow == nil {
		return nil, fmt.Errorf("store: session %s: %w", id, ErrSessionNotFound)
	}

	rev, err := readRevisionOnConn(conn)
	if err != nil {
		return nil, err
	}

	convTurns := int64(detailRow.ConversationTurnCount)
	header := schema.SessionDetailHeader{
		ID:                    detailRow.SessionID,
		Harness:               schema.Harness(detailRow.ModelHarness),
		StartTime:             time.UnixMilli(detailRow.StartMs).UTC(),
		EndTime:               time.UnixMilli(detailRow.EndMs).UTC(),
		DurationMins:          detailRow.DurationMinutes,
		TotalTokens:           detailRow.TokensTotal,
		TokensIn:              detailRow.InputTokens,
		TokensOut:             detailRow.OutputTokens,
		TurnCount:             detailRow.TurnCount,
		ConversationTurnCount: &convTurns,
		ToolCallCount:         detailRow.ToolCalls,
		Project:               detailRow.ProjectName,
		Model:                 detailRow.ModelID,
		WorkingDirectory:      detailRow.ProjectPath,
	}
	if detailRow.GitBranch != nil {
		header.GitBranch = *detailRow.GitBranch
	}
	if detailRow.GitRemote != nil {
		header.GitRemote = *detailRow.GitRemote
	} else if detailRow.CanonicalRemote != nil {
		header.GitRemote = *detailRow.CanonicalRemote
	}
	if detailRow.ParentID != nil && *detailRow.ParentID != "" {
		pid := schema.SessionID(*detailRow.ParentID)
		header.ParentSessionID = &pid
	}
	if detailRow.Outcome != nil && *detailRow.Outcome != "" {
		header.Outcome = schema.SessionOutcome(*detailRow.Outcome)
	}

	// Read active generation metadata (PK lookup only; never scans entry bodies or retainedUnknown).
	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return nil, err
	}
	if harmonized {
		var diagPartial bool
		if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(root_session_id, ''), COALESCE(purpose, ''), COALESCE(diagnostics_partial, 0) FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
			Args: []any{string(id), activeGen},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				if root := stmt.ColumnText(0); root != "" {
					rid := schema.SessionID(root)
					header.RootSessionID = &rid
				}
				if purpose := stmt.ColumnText(1); purpose != "" {
					header.Purpose = schema.SessionPurpose(purpose)
				}
				diagPartial = stmt.ColumnInt(2) == 1
				return nil
			},
		}); err != nil {
			return nil, fmt.Errorf("store: read generation header for %s: %w", id, err)
		}
		if diagPartial {
			header.Diagnostics = &schema.InterpretationDiagnostics{Partial: true}
		}
		relationships, relErr := harmonizedRelationshipsOnConn(conn, schema.SessionID(id), activeGen)
		if relErr != nil {
			return nil, fmt.Errorf("store: read relationships for %s: %w", id, relErr)
		}
		header.Relationships = relationships

		// Read earlier-history section states only (zero entries scanned).
		var earlierStates []schema.EarlierHistoryState
		if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(earlier_state, '') FROM session_projection_sections WHERE session_id = ? AND generation_id = ? AND partition_id > 0 ORDER BY partition_id`, &sqlitex.ExecOptions{
			Args: []any{string(id), activeGen},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				if raw := stmt.ColumnText(0); raw != "" {
					if st, stErr := schema.NewEarlierHistoryState(raw); stErr == nil {
						earlierStates = append(earlierStates, st)
					}
				}
				return nil
			},
		}); err != nil {
			return nil, fmt.Errorf("store: read earlier section states for %s: %w", id, err)
		}
		if len(earlierStates) > 0 {
			header.EarlierHistory = earlierStates
		}
	}

	// Indexed child session count (omits full ChildSessions array for progressive /children paging).
	var childCount int
	if err := sqlitex.ExecuteTransient(conn, `SELECT COUNT(*) FROM sessions s WHERE `+LogicalParentSQL("s")+` = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			childCount = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: count child sessions for %s: %w", id, err)
	}

	// Resolve stored-target relationship navigation directly on conn.
	nav, err := resolveHeaderRelationshipNavigationOnConn(conn, header.Relationships)
	if err != nil {
		return nil, err
	}

	payload := &schema.SessionDetailHeaderPayload{
		SessionDetailHeader:    header,
		ChildSessionCount:      &childCount,
		Revision:               rev,
		RelationshipNavigation: nav,
	}
	if detailRow.Title != nil {
		payload.Title = *detailRow.Title
	}

	// Teammate identity lookup (indexed, zero blob reads).
	teammates, err := s.ClaudeTeammates(ctx, []string{string(id)})
	if err == nil {
		if tm, ok := teammates[string(id)]; ok {
			payload.Teammate = &tm
		}
	}

	return payload, nil
}

func resolveHeaderRelationshipNavigationOnConn(conn *sqlite.Conn, relationships []schema.SessionRelationship) ([]schema.SessionRelationshipNavigation, error) {
	if len(relationships) == 0 {
		return nil, nil
	}
	nav := make([]schema.SessionRelationshipNavigation, 0, len(relationships))
	for _, rel := range relationships {
		entry := schema.SessionRelationshipNavigation{Kind: rel.Kind}
		switch rel.TargetState {
		case schema.RelationshipTargetKnown, schema.RelationshipTargetKnownRetained:
			found := false
			if rel.TargetLocalID != nil {
				if err := sqlitex.ExecuteTransient(conn, `SELECT 1 FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
					Args: []any{string(*rel.TargetLocalID)},
					ResultFunc: func(stmt *sqlite.Stmt) error {
						found = true
						return nil
					},
				}); err != nil {
					return nil, fmt.Errorf("store: resolve relationship target %s: %w", *rel.TargetLocalID, err)
				}
			}
			if found && rel.TargetLocalID != nil {
				target := *rel.TargetLocalID
				entry.Status = schema.RelationshipNavigationResolved
				entry.LocalID = &target
			} else {
				entry.Status = schema.RelationshipNavigationKnownUnavailable
			}
		case schema.RelationshipTargetConflictingCurrentNativeEvidence:
			entry.Status = schema.RelationshipNavigationConflicting
		case schema.RelationshipTargetUnknown:
			entry.Status = schema.RelationshipNavigationUnknown
		case schema.RelationshipTargetExplicitNone:
			continue
		default:
			continue
		}
		nav = append(nav, entry)
	}
	if len(nav) == 0 {
		return nil, nil
	}
	return nav, nil
}

// ListChildSessionsPage returns one bounded page of child (subagent) session
// summaries for a stored parent session, ordered by start time ascending then
// session ID ascending.
func (s *Store) ListChildSessionsPage(ctx context.Context, parentID ingest.SessionID, page, perPage int) (schema.ChildSessionPage, error) {
	if page < 1 {
		return schema.ChildSessionPage{}, fmt.Errorf("store: list child sessions for %s: page %d must be >= 1", parentID, page)
	}
	if perPage == 0 {
		perPage = int(schema.PageSize25)
	}
	ps := schema.PageSize(perPage)
	if !ps.IsValid() {
		return schema.ChildSessionPage{}, fmt.Errorf("store: list child sessions for %s: perPage %d is outside {25, 50, 100}", parentID, perPage)
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return schema.ChildSessionPage{}, fmt.Errorf("store: list child sessions take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var parentExists bool
	if err := sqlitex.ExecuteTransient(conn, `SELECT 1 FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(parentID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			parentExists = true
			return nil
		},
	}); err != nil {
		return schema.ChildSessionPage{}, fmt.Errorf("store: check parent session %s: %w", parentID, err)
	}
	if !parentExists {
		return schema.ChildSessionPage{}, fmt.Errorf("store: parent session %s: %w", parentID, ErrSessionNotFound)
	}

	var total int
	if err := sqlitex.ExecuteTransient(conn, `SELECT COUNT(*) FROM sessions s WHERE `+LogicalParentSQL("s")+` = ?`, &sqlitex.ExecOptions{
		Args: []any{string(parentID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			total = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		return schema.ChildSessionPage{}, fmt.Errorf("store: count child sessions for %s: %w", parentID, err)
	}

	offset := (page - 1) * perPage
	items := make([]schema.ChildSessionSummary, 0)
	query := `SELECT s.session_id, COALESCE(m.title, ''), s.model_harness, COALESCE(s.model_id, ''),
    COALESCE(m.outcome, ''), s.start_ms, s.end_ms, COALESCE(m.turn_count, st.turn_count, 0), COALESCE(p.canonical_cwd, p.project_hash, '')
FROM sessions s
LEFT JOIN session_metrics m ON m.session_id = s.session_id
LEFT JOIN session_captured_stats st ON st.session_id = s.session_id
LEFT JOIN projects p ON p.project_hash = s.project_hash
WHERE ` + LogicalParentSQL("s") + ` = ?
ORDER BY s.start_ms ASC, s.session_id ASC
LIMIT ? OFFSET ?`
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: []any{string(parentID), perPage, offset},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			items = append(items, schema.ChildSessionSummary{
				ID:        schema.SessionID(stmt.ColumnText(0)),
				Title:     stmt.ColumnText(1),
				Harness:   schema.Harness(stmt.ColumnText(2)),
				Model:     stmt.ColumnText(3),
				Status:    stmt.ColumnText(4),
				StartTime: time.UnixMilli(stmt.ColumnInt64(5)).UTC(),
				EndTime:   time.UnixMilli(stmt.ColumnInt64(6)).UTC(),
				TurnCount: stmt.ColumnInt(7),
				Project:   stmt.ColumnText(8),
			})
			return nil
		},
	}); err != nil {
		return schema.ChildSessionPage{}, fmt.Errorf("store: query child sessions page for %s: %w", parentID, err)
	}

	result := schema.ChildSessionPage{
		ParentSessionID: schema.SessionID(parentID),
		Items:           items,
		Total:           total,
		Page:            page,
		PerPage:         ps,
		HasMore:         offset+len(items) < total,
	}
	return result, nil
}

type rawStructuralEntry struct {
	partitionID    int
	entryIndex     int
	role           schema.Role
	entryType      schema.EntryType
	depth          int
	parentIndex    *int
	timestampMs    int64
	hasProse       bool
	hasToolUse     bool
	toolKind       schema.ToolCallKind
	toolNamesCSV   string
	hasThinking    bool
	isError        bool
	partType       string
	provOrigin     string
	entryID        string
	byteLength     int
	resumeBoundary bool
}

// ReadFirstPageTurnOutlines returns bounded page-1 structural turn outlines
// using SQLite LIMIT queries over structural metadata columns only (zero
// immutable content blob reads).
func (s *Store) ReadFirstPageTurnOutlines(ctx context.Context, id ingest.SessionID, limit int) (schema.TranscriptPageOutline, error) {
	if limit == 0 {
		limit = schema.TranscriptOutlineLimitDefault
	}
	if limit < schema.TranscriptOutlineLimitMinimum || limit > schema.TranscriptOutlineLimitMaximum {
		return schema.TranscriptPageOutline{}, fmt.Errorf("store: outline limit %d is outside %d..%d", limit, schema.TranscriptOutlineLimitMinimum, schema.TranscriptOutlineLimitMaximum)
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return schema.TranscriptPageOutline{}, fmt.Errorf("store: read first page outlines take connection: %w", err)
	}
	defer s.pool.Put(conn)

	rep, rev, err := readSessionRepresentationOnConn(conn, schema.SessionID(id))
	if err != nil {
		return schema.TranscriptPageOutline{}, err
	}

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return schema.TranscriptPageOutline{}, err
	}

	// Build subagent stub lookup by parent_uuid (small generation table).
	stubsByParent := map[string][]schema.TurnOutlineSubagentStub{}
	if harmonized {
		if err := sqlitex.ExecuteTransient(conn, `SELECT subagent_session_id, parent_uuid FROM session_generation_subagents WHERE session_id = ? AND generation_id = ? ORDER BY ordinal`, &sqlitex.ExecOptions{
			Args: []any{string(id), activeGen},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				subID := schema.SessionID(stmt.ColumnText(0))
				parentUUID := stmt.ColumnText(1)
				stubsByParent[parentUUID] = append(stubsByParent[parentUUID], schema.TurnOutlineSubagentStub{
					SubagentSessionID: subID,
					ParentUUID:        parentUUID,
				})
				return nil
			},
		}); err != nil {
			return schema.TranscriptPageOutline{}, fmt.Errorf("store: read subagent stubs for %s: %w", id, err)
		}
	}

	// Determine partition order for main timeline:
	// Codex uncertain_migrated earlier partitions precede partition 0 in ONE timeline;
	// OpenCode uncertain_unresolved fork partitions stay in partition=history.
	partitionOrder := []int{0}
	hasMigratedPrefix := false
	if harmonized {
		migrated, _, secErr := readProgressivePartitionsOnConn(conn, schema.SessionID(id), activeGen)
		if secErr != nil {
			return schema.TranscriptPageOutline{}, secErr
		}
		if len(migrated) > 0 {
			hasMigratedPrefix = true
			partitionOrder = append(migrated, 0)
		}
	}

	// Bounded SQLite prefix fetch: fetch at most (limit+1)*4 raw entries per partition
	// so folding depth-1 tool entries never scans a 100,000-row table.
	entryLimit := (limit + 1) * 4
	rows := make([]schema.TurnOutlineRow, 0, limit)
	hasMore := false
	taskNum, subNum := 0, 0
	resumeMarked := false

	for _, partID := range partitionOrder {
		if len(rows) >= limit && hasMore {
			break
		}
		rawEntries, moreInPart, qErr := readStructuralEntriesPrefixOnConn(conn, schema.SessionID(id), activeGen, harmonized, partID, entryLimit)
		if qErr != nil {
			return schema.TranscriptPageOutline{}, qErr
		}
		folded := foldStructuralOutlineRows(rawEntries, stubsByParent)
		for i := range folded {
			if hasMigratedPrefix && partID == 0 && !resumeMarked {
				folded[i].ResumeBoundary = true
				resumeMarked = true
			}
			if len(rows) == limit {
				hasMore = true
				break
			}
			pos := len(rows)
			folded[i].Position = pos
			startsTask := folded[i].Role == schema.RoleUser && folded[i].Depth == 0 && folded[i].HasProse
			if pos == 0 || startsTask {
				taskNum++
				subNum = 0
			} else {
				subNum++
			}
			folded[i].DisplayNumber = formatStructuralDisplayNumber(taskNum, subNum)
			rows = append(rows, folded[i])
		}
		if moreInPart && len(rows) == limit {
			hasMore = true
		}
	}

	return schema.TranscriptPageOutline{
		SessionID:      schema.SessionID(id),
		Revision:       rev,
		Representation: rep,
		Rows:           rows,
		HasMore:        hasMore,
	}, nil
}

// ReadPartitionCutMetadata reads the zero-blob structural metadata and SQLite
// byte lengths for every served partition of a session. Zero content blobs are
// opened on disk or in chunk tables.
func (s *Store) ReadPartitionCutMetadata(ctx context.Context, id ingest.SessionID) (PartitionCutMetadata, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return PartitionCutMetadata{}, fmt.Errorf("store: read partition cut metadata take connection: %w", err)
	}
	defer s.pool.Put(conn)

	rep, rev, err := readSessionRepresentationOnConn(conn, schema.SessionID(id))
	if err != nil {
		return PartitionCutMetadata{}, err
	}

	var harness, model, contentHash string
	if err := sqlitex.ExecuteTransient(conn, `SELECT model_harness, COALESCE(model_id, ''), COALESCE(session_entries_hash, COALESCE(artifact_hash, '')) FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			harness = stmt.ColumnText(0)
			model = stmt.ColumnText(1)
			contentHash = stmt.ColumnText(2)
			return nil
		},
	}); err != nil {
		return PartitionCutMetadata{}, fmt.Errorf("store: read session metadata for cut %s: %w", id, err)
	}

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return PartitionCutMetadata{}, err
	}

	meta := PartitionCutMetadata{
		SessionID:      schema.SessionID(id),
		Revision:       rev,
		Representation: rep,
		Harness:        schema.Harness(harness),
		Model:          model,
		ContentHash:    contentHash,
		Validation:     schema.TranscriptReadServedLegacy,
		NativePresence: schema.TranscriptNativeAbsent,
	}

	if harmonized {
		migratedIDs, unresolvedSections, secErr := readProgressivePartitionsOnConn(conn, schema.SessionID(id), activeGen)
		if secErr != nil {
			return PartitionCutMetadata{}, secErr
		}
		// Build ONE main timeline: uncertain_migrated prefix + partition 0.
		mainEntries := make([]rawStructuralEntry, 0)
		hasMigrated := len(migratedIDs) > 0
		for _, pid := range migratedIDs {
			partEntries, err := readAllStructuralCutEntriesOnConn(conn, schema.SessionID(id), activeGen, true, pid)
			if err != nil {
				return PartitionCutMetadata{}, err
			}
			mainEntries = append(mainEntries, partEntries...)
		}
		part0Entries, err := readAllStructuralCutEntriesOnConn(conn, schema.SessionID(id), activeGen, true, 0)
		if err != nil {
			return PartitionCutMetadata{}, err
		}
		if hasMigrated && len(part0Entries) > 0 {
			part0Entries[0].resumeBoundary = true
		}
		mainEntries = append(mainEntries, part0Entries...)
		meta.MainRows = foldStructuralCutRows(mainEntries)

		// Build on-demand history sections for uncertain_unresolved (OpenCode forks).
		for idx, sec := range unresolvedSections {
			histEntries, err := readAllStructuralCutEntriesOnConn(conn, schema.SessionID(id), activeGen, true, sec.partitionID)
			if err != nil {
				return PartitionCutMetadata{}, err
			}
			meta.History = append(meta.History, PartitionHistoryMeta{
				SectionIndex: idx,
				PartitionID:  sec.partitionID,
				State:        sec.state,
				Rows:         foldStructuralCutRows(histEntries),
			})
		}
		return meta, nil
	}

	// Legacy V1 session: partition 0 only from session_entries LEFT JOIN session_entry_full_content.
	v1Entries, err := readAllStructuralCutEntriesOnConn(conn, schema.SessionID(id), "", false, 0)
	if err != nil {
		return PartitionCutMetadata{}, err
	}
	meta.MainRows = foldStructuralCutRows(v1Entries)
	return meta, nil
}

// ReadSessionPartitionEntries hydrates only the stored entries in
// [fromEntryIndex, toEntryIndex] for the given partition, opening content blobs
// strictly for those entries.
func (s *Store) ReadSessionPartitionEntries(ctx context.Context, id ingest.SessionID, partitionID, fromEntryIndex, toEntryIndex int) ([]schema.SessionEntry, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: read partition entries take connection: %w", err)
	}
	defer s.pool.Put(conn)

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return nil, err
	}
	if harmonized {
		var entries []schema.SessionEntry
		query := `SELECT ` + sqlSelectBodyColumnsJoined + `
FROM session_entry_bodies b
JOIN session_generation_entries m
  ON m.session_id = b.session_id AND m.body_digest = b.body_digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?
  AND m.entry_index >= ? AND m.entry_index <= ?
ORDER BY m.entry_index`
		if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: []any{string(id), activeGen, partitionID, fromEntryIndex, toEntryIndex},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				row := scanEntryRecord(stmt)
				entry := entryFromRow(row)
				entries = append(entries, entry)
				return nil
			},
		}); err != nil {
			return nil, fmt.Errorf("store: read harmonized partition %d entries [%d..%d] for %s: %w", partitionID, fromEntryIndex, toEntryIndex, id, err)
		}
		// Hydrate full content from session_content_chunks when present for this slice only.
		for i := range entries {
			if entries[i].SourceEntryRef == "" {
				continue
			}
			hydrated, ok, hErr := s.readHarmonizedBlobForRefOnConn(conn, schema.SessionID(id), activeGen, entries[i].SourceEntryRef)
			if hErr != nil {
				return nil, hErr
			}
			if ok {
				entries[i].ContentPreview = &hydrated
			}
		}
		return entries, nil
	}

	if partitionID != 0 {
		return nil, nil
	}
	query := strings.Replace(sqlListEntries, "WHERE session_id = ?", "WHERE session_id = ? AND entry_index >= ? AND entry_index <= ?", 1)
	var entries []schema.SessionEntry
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: []any{string(id), fromEntryIndex, toEntryIndex},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			entries = append(entries, scanSessionEntry(stmt))
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: read v1 entries [%d..%d] for %s: %w", fromEntryIndex, toEntryIndex, id, err)
	}
	c, found, err := readCapture(conn, id)
	if err != nil {
		return nil, err
	}
	if found && PublishableWithOmissions(c) {
		for i := range entries {
			s.blobReads.Add(1)
			if err := hydrateContent(ctx, conn, &entries[i]); err != nil {
				return nil, err
			}
		}
	}
	return entries, nil
}

func (s *Store) readHarmonizedBlobForRefOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string, ref schema.SourceEntryRef) (string, bool, error) {
	var digest string
	if err := sqlitex.ExecuteTransient(conn, `SELECT digest FROM session_generation_content WHERE session_id = ? AND generation_id = ? AND source_entry_ref = ?`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID, string(ref)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			digest = stmt.ColumnText(0)
			return nil
		},
	}); err != nil {
		return "", false, fmt.Errorf("store: lookup content digest for %s ref %s: %w", sessionID, ref, err)
	}
	if digest == "" {
		return "", false, nil
	}
	var buf strings.Builder
	var readAny bool
	if err := sqlitex.ExecuteTransient(conn, `SELECT data FROM session_content_chunks WHERE session_id = ? AND digest = ? ORDER BY chunk_index`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), digest},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			readAny = true
			n := stmt.ColumnLen(0)
			chunk := make([]byte, n)
			stmt.ColumnBytes(0, chunk)
			buf.Write(chunk)
			return nil
		},
	}); err != nil {
		return "", false, fmt.Errorf("store: read content chunks for %s digest %s: %w", sessionID, digest, err)
	}
	if !readAny {
		return "", false, nil
	}
	s.blobReads.Add(1)
	return buf.String(), true, nil
}

type unresolvedSectionSpec struct {
	partitionID int
	state       schema.EarlierHistoryState
}

func readProgressivePartitionsOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string) (migratedIDs []int, unresolved []unresolvedSectionSpec, err error) {
	if err := sqlitex.ExecuteTransient(conn, `SELECT partition_id, COALESCE(earlier_state, '') FROM session_projection_sections WHERE session_id = ? AND generation_id = ? AND partition_id > 0 ORDER BY partition_id`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			pid := stmt.ColumnInt(0)
			rawState := stmt.ColumnText(1)
			st, stErr := schema.NewEarlierHistoryState(rawState)
			if stErr != nil {
				return fmt.Errorf("store: earlier partition %d has unknown state %q: %w", pid, rawState, stErr)
			}
			if st == schema.EarlierHistoryUncertainMigrated {
				migratedIDs = append(migratedIDs, pid)
			} else {
				unresolved = append(unresolved, unresolvedSectionSpec{partitionID: pid, state: st})
			}
			return nil
		},
	}); err != nil {
		return nil, nil, fmt.Errorf("store: read generation partitions for %s: %w", sessionID, err)
	}
	return migratedIDs, unresolved, nil
}

func readStructuralEntriesPrefixOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string, harmonized bool, partitionID int, entryLimit int) ([]rawStructuralEntry, bool, error) {
	var query string
	var args []any
	if harmonized {
		query = `SELECT m.entry_index, b.role, b.entry_type, b.depth, b.parent_index,
    COALESCE(b.timestamp_ms, 0),
    CASE WHEN b.content_preview IS NOT NULL AND b.content_preview != '' THEN 1 ELSE 0 END,
    b.has_tool_use, COALESCE(b.tool_kind, ''), COALESCE(b.tool_names_csv, ''),
    b.has_thinking, b.is_error, COALESCE(b.part_type, ''), COALESCE(b.prov_origin, ''),
    COALESCE(b.entry_id, ''), COALESCE(b.raw_byte_length, 0)
FROM session_generation_entries m
JOIN session_entry_bodies b
  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?
ORDER BY m.entry_index
LIMIT ?`
		args = []any{string(sessionID), generationID, partitionID, entryLimit + 1}
	} else {
		query = `SELECT entry_index, role, entry_type, depth, parent_index,
    COALESCE(timestamp_ms, 0),
    CASE WHEN content_preview IS NOT NULL AND content_preview != '' THEN 1 ELSE 0 END,
    has_tool_use, COALESCE(tool_kind, ''), COALESCE(tool_names_csv, ''),
    has_thinking, is_error, COALESCE(part_type, ''), '',
    COALESCE(entry_id, ''), COALESCE(raw_byte_length, 0)
FROM session_entries
WHERE session_id = ?
ORDER BY entry_index
LIMIT ?`
		args = []any{string(sessionID), entryLimit + 1}
	}

	entries := make([]rawStructuralEntry, 0, min(entryLimit, 256))
	more := false
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			if len(entries) >= entryLimit {
				more = true
				return nil
			}
			var parentIdx *int
			if stmt.ColumnType(4) != sqlite.TypeNull {
				p := stmt.ColumnInt(4)
				parentIdx = &p
			}
			entries = append(entries, rawStructuralEntry{
				partitionID:  partitionID,
				entryIndex:   stmt.ColumnInt(0),
				role:         schema.Role(stmt.ColumnText(1)),
				entryType:    schema.EntryType(stmt.ColumnText(2)),
				depth:        stmt.ColumnInt(3),
				parentIndex:  parentIdx,
				timestampMs:  stmt.ColumnInt64(5),
				hasProse:     stmt.ColumnInt(6) == 1,
				hasToolUse:   stmt.ColumnInt(7) == 1,
				toolKind:     schema.ToolCallKind(stmt.ColumnText(8)),
				toolNamesCSV: stmt.ColumnText(9),
				hasThinking:  stmt.ColumnInt(10) == 1,
				isError:      stmt.ColumnInt(11) == 1,
				partType:     stmt.ColumnText(12),
				provOrigin:   stmt.ColumnText(13),
				entryID:      stmt.ColumnText(14),
				byteLength:   stmt.ColumnInt(15),
			})
			return nil
		},
	}); err != nil {
		return nil, false, fmt.Errorf("store: read structural outline entries for %s: %w", sessionID, err)
	}
	return entries, more, nil
}

func readAllStructuralCutEntriesOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string, harmonized bool, partitionID int) ([]rawStructuralEntry, error) {
	var query string
	var args []any
	if harmonized {
		query = `SELECT m.entry_index, b.role, b.entry_type, b.depth, b.parent_index,
    CASE WHEN b.content_preview IS NOT NULL AND b.content_preview != '' THEN 1 ELSE 0 END,
    COALESCE(c.byte_length, b.raw_byte_length, length(COALESCE(b.content_preview, '')), 0)
FROM session_generation_entries m
JOIN session_entry_bodies b
  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
LEFT JOIN session_generation_content gc
  ON gc.session_id = m.session_id AND gc.generation_id = m.generation_id AND gc.source_entry_ref = m.source_entry_ref
LEFT JOIN session_content c
  ON c.session_id = gc.session_id AND c.digest = gc.digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?
ORDER BY m.entry_index`
		args = []any{string(sessionID), generationID, partitionID}
	} else {
		query = `SELECT e.entry_index, e.role, e.entry_type, e.depth, e.parent_index,
    CASE WHEN e.content_preview IS NOT NULL AND e.content_preview != '' THEN 1 ELSE 0 END,
    COALESCE(f.full_byte_length, e.raw_byte_length, length(COALESCE(e.content_preview, '')), 0)
FROM session_entries e
LEFT JOIN session_entry_full_content f
  ON f.session_id = e.session_id AND f.entry_index = e.entry_index
WHERE e.session_id = ?
ORDER BY e.entry_index`
		args = []any{string(sessionID)}
	}

	var entries []rawStructuralEntry
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			var parentIdx *int
			if stmt.ColumnType(4) != sqlite.TypeNull {
				p := stmt.ColumnInt(4)
				parentIdx = &p
			}
			byteLen := stmt.ColumnInt(6)
			if byteLen < 2 {
				byteLen = 2 // minimum JSON string quotes ""
			}
			entries = append(entries, rawStructuralEntry{
				partitionID: partitionID,
				entryIndex:  stmt.ColumnInt(0),
				role:        schema.Role(stmt.ColumnText(1)),
				entryType:   schema.EntryType(stmt.ColumnText(2)),
				depth:       stmt.ColumnInt(3),
				parentIndex: parentIdx,
				hasProse:    stmt.ColumnInt(5) == 1,
				byteLength:  byteLen,
			})
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: read structural cut metadata for %s: %w", sessionID, err)
	}
	return entries, nil
}

func isFoldedToolChild(e rawStructuralEntry) bool {
	if e.depth == 1 && e.parentIndex != nil && (e.entryType == schema.EntryTypeToolUse || e.entryType == schema.EntryTypeToolResult) {
		return true
	}
	if e.depth == 0 && e.entryType == schema.EntryTypeToolResult {
		return true
	}
	return false
}

func foldStructuralOutlineRows(entries []rawStructuralEntry, stubsByParent map[string][]schema.TurnOutlineSubagentStub) []schema.TurnOutlineRow {
	rows := make([]schema.TurnOutlineRow, 0, len(entries))
	byEntryIndex := make(map[int]int, len(entries))
	for _, e := range entries {
		if isFoldedToolChild(e) {
			parentPos := -1
			if e.parentIndex != nil {
				if idx, ok := byEntryIndex[*e.parentIndex]; ok {
					parentPos = idx
				}
			} else if len(rows) > 0 {
				parentPos = len(rows) - 1
			}
			if parentPos >= 0 {
				parent := &rows[parentPos]
				if e.hasToolUse || e.entryType == schema.EntryTypeToolUse {
					parent.HasToolUse = true
				}
				if parent.ToolKind == "" && e.toolKind.IsValid() {
					parent.ToolKind = e.toolKind
				}
				if e.toolNamesCSV != "" {
					parent.ToolNames = appendUniqueCSV(parent.ToolNames, e.toolNamesCSV)
				}
				if e.isError {
					parent.IsError = true
				}
				continue
			}
		}
		recIdx := e.entryIndex
		row := schema.TurnOutlineRow{
			RecordedIndexState: schema.TranscriptRecordedIndexPresent,
			RecordedIndex:      &recIdx,
			Role:               e.role,
			EntryType:          e.entryType,
			Depth:              e.depth,
			ParentIndex:        e.parentIndex,
			TimestampMs:        e.timestampMs,
			HasProse:           e.hasProse,
			HasToolUse:         e.hasToolUse || e.entryType == schema.EntryTypeToolUse,
			HasThinking:        e.hasThinking || e.entryType == schema.EntryTypeThinking,
			IsError:            e.isError || e.entryType == schema.EntryTypeError,
			Compaction:         e.provOrigin == string(schema.ContentOriginGeneratedSummary),
		}
		if e.toolKind.IsValid() {
			row.ToolKind = e.toolKind
		}
		if e.toolNamesCSV != "" {
			row.ToolNames = appendUniqueCSV(nil, e.toolNamesCSV)
		}
		if e.entryID != "" {
			if stubs := stubsByParent[e.entryID]; len(stubs) > 0 {
				row.SubagentStubs = stubs
			}
		}
		byEntryIndex[e.entryIndex] = len(rows)
		rows = append(rows, row)
	}
	return rows
}

func foldStructuralCutRows(entries []rawStructuralEntry) []PartitionCutRow {
	rows := make([]PartitionCutRow, 0, len(entries))
	byKey := make(map[[2]int]int, len(entries))
	taskNum, subNum := 0, 0
	for _, e := range entries {
		if isFoldedToolChild(e) {
			parentPos := -1
			if e.parentIndex != nil {
				if idx, ok := byKey[[2]int{e.partitionID, *e.parentIndex}]; ok {
					parentPos = idx
				}
			} else if len(rows) > 0 && rows[len(rows)-1].PartitionID == e.partitionID {
				parentPos = len(rows) - 1
			}
			if parentPos >= 0 {
				parent := &rows[parentPos]
				if e.entryIndex > parent.LastEntryIndex {
					parent.LastEntryIndex = e.entryIndex
				}
				parent.EntryCount++
				parent.ByteLength += e.byteLength
				continue
			}
		}
		pos := len(rows)
		startsTask := e.role == schema.RoleUser && e.depth == 0 && e.hasProse
		if pos == 0 || startsTask {
			taskNum++
			subNum = 0
		} else {
			subNum++
		}
		row := PartitionCutRow{
			Position:        pos,
			PartitionID:     e.partitionID,
			FirstEntryIndex: e.entryIndex,
			LastEntryIndex:  e.entryIndex,
			EntryCount:      1,
			RecordedIndex:   e.entryIndex,
			Role:            e.role,
			EntryType:       e.entryType,
			Depth:           e.depth,
			HasProse:        e.hasProse,
			ByteLength:      e.byteLength,
			DisplayNumber:   formatStructuralDisplayNumber(taskNum, subNum),
		}
		if e.resumeBoundary {
			row.ResumeBoundary = schema.EarlierHistoryUncertainMigrated
		}
		byKey[[2]int{e.partitionID, e.entryIndex}] = pos
		rows = append(rows, row)
	}
	return rows
}

func appendUniqueCSV(dst []string, csv string) []string {
	for _, part := range strings.Split(csv, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		exists := false
		for _, existing := range dst {
			if existing == name {
				exists = true
				break
			}
		}
		if !exists {
			dst = append(dst, name)
		}
	}
	return dst
}

func formatStructuralDisplayNumber(task, sub int) string {
	label := strconv.Itoa(task)
	if sub <= 0 {
		return label
	}
	var buf [32]byte
	i := len(buf)
	n := sub
	for n > 0 {
		n--
		i--
		buf[i] = byte('a' + n%26)
		n /= 26
	}
	return label + string(buf[i:])
}
