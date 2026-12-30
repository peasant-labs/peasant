package store

import (
	"context"
	"errors"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// ErrSessionNotFound reports that no stored session exists for the requested ID.
var ErrSessionNotFound = errors.New("session not found")

// ErrInvalidPage reports that a requested pagination page is out of valid bounds.
var ErrInvalidPage = errors.New("invalid page")

const maxSafeJSONInt = 9007199254740991

// PartitionCutRow describes one folded turn's structural metadata and zero-blob
// byte length inside a served partition.
type PartitionCutRow struct {
	Position        int
	PartitionID     int
	ShowsLinked     bool // the row shows the entry the read was asked for
	FirstEntryIndex int
	LastEntryIndex  int
	EntryCount      int
	RecordedIndex   int
	EntryID         string
	Role            schema.Role
	EntryType       schema.EntryType
	Depth           int
	HasProse        bool
	ByteLength      int
	DisplayNumber   string
	ResumeBoundary  schema.EarlierHistoryState
	// ResultIndexes are the tool results of this row's calls that are
	// stored after a later row began, so outside the row's own entry span.
	ResultIndexes []int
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

// ResolveRelationshipNavigation maps durable session relationships to additive
// read-only local navigation entries. It performs one batched lookup for all
// linkable targets, fails closed on any target state outside the closed set,
// and validates every emitted entry. Both Store.ReadSessionDetailHeader and
// api.resolveRelationshipNavigation share this single implementation.
func ResolveRelationshipNavigation(
	relationships []schema.SessionRelationship,
	lookup func(ids []string) (map[string]bool, error),
) ([]schema.SessionRelationshipNavigation, error) {
	linkable := make([]schema.SessionRelationship, 0, len(relationships))
	for _, relationship := range relationships {
		if knownRelationshipTarget(relationship.TargetState) && relationship.TargetLocalID != nil {
			linkable = append(linkable, relationship)
		}
	}
	found := make(map[string]bool, len(linkable))
	if len(linkable) > 0 {
		ids := make([]string, 0, len(linkable))
		for _, relationship := range linkable {
			ids = append(ids, string(*relationship.TargetLocalID))
		}
		resolved, err := lookup(ids)
		if err != nil {
			return nil, fmt.Errorf("resolve stored navigation targets for %d relationship(s): %w; relationship links are unavailable and no navigation was emitted",
				len(linkable), err)
		}
		for id, present := range resolved {
			if present {
				found[id] = true
			}
		}
	}

	nav := make([]schema.SessionRelationshipNavigation, 0, len(relationships))
	for _, relationship := range relationships {
		entry := schema.SessionRelationshipNavigation{Kind: relationship.Kind}
		switch {
		case knownRelationshipTarget(relationship.TargetState):
			if relationship.TargetLocalID != nil && found[string(*relationship.TargetLocalID)] {
				localID := *relationship.TargetLocalID
				entry.Status = schema.RelationshipNavigationResolved
				entry.LocalID = &localID
			} else {
				entry.Status = schema.RelationshipNavigationKnownUnavailable
			}
		case relationship.TargetState == schema.RelationshipTargetConflictingCurrentNativeEvidence:
			entry.Status = schema.RelationshipNavigationConflicting
		case relationship.TargetState == schema.RelationshipTargetUnknown:
			entry.Status = schema.RelationshipNavigationUnknown
		case relationship.TargetState == schema.RelationshipTargetExplicitNone:
			// explicit_none names no linkable target; nothing to navigate to.
			continue
		default:
			return nil, fmt.Errorf("relationship %s carries target state %q outside the closed set; no navigation was emitted; repair the stored generation before reading its links",
				relationship.Kind, relationship.TargetState)
		}
		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("emit navigation for %s relationship: %w; the link was withheld rather than routed to the wrong session",
				relationship.Kind, err)
		}
		nav = append(nav, entry)
	}
	if len(nav) == 0 {
		return nil, nil
	}
	return nav, nil
}

func knownRelationshipTarget(state schema.RelationshipTargetState) bool {
	return state == schema.RelationshipTargetKnown || state == schema.RelationshipTargetKnownRetained
}

func lookupExistingSessionIDsOnConn(conn *sqlite.Conn, ids []string) (map[string]bool, error) {
	found := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	placeholders := make([]string, len(unique))
	args := make([]any, len(unique))
	for i, id := range unique {
		placeholders[i] = "?"
		args[i] = id
	}
	query := `SELECT session_id FROM sessions WHERE session_id IN (` + strings.Join(placeholders, ", ") + `)`
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found[stmt.ColumnText(0)] = true
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: lookup stored relationship targets: %w", err)
	}
	return found, nil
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
		if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(root_session_id, ''), COALESCE(purpose, ''), COALESCE(diagnostics_partial, 0), ts_start, ts_end, COALESCE(model, '') FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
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
				if tsStart := stmt.ColumnInt64(3); tsStart > 0 {
					header.StartTime = time.UnixMilli(tsStart).UTC()
				}
				if tsEnd := stmt.ColumnInt64(4); tsEnd > 0 {
					header.EndTime = time.UnixMilli(tsEnd).UTC()
				}
				if model := stmt.ColumnText(5); model != "" {
					header.Model = model
				}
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
		// Fail closed on any missing or unknown state, matching the other readers.
		var earlierStates []schema.EarlierHistoryState
		if err := sqlitex.ExecuteTransient(conn, `SELECT partition_id, COALESCE(earlier_state, '') FROM session_projection_sections WHERE session_id = ? AND generation_id = ? AND partition_id > 0 ORDER BY partition_id`, &sqlitex.ExecOptions{
			Args: []any{string(id), activeGen},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				pid := stmt.ColumnInt(0)
				raw := stmt.ColumnText(1)
				st, stErr := schema.NewEarlierHistoryState(raw)
				if stErr != nil {
					return fmt.Errorf("earlier partition %d of generation %s carries invalid earlier_state %q: %w; no header was served; re-index or repair the stored generation before reading", pid, activeGen, raw, stErr)
				}
				earlierStates = append(earlierStates, st)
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

	// Resolve stored-target relationship navigation via the single shared resolver (batched, fail-closed).
	nav, err := ResolveRelationshipNavigation(header.Relationships, func(ids []string) (map[string]bool, error) {
		return lookupExistingSessionIDsOnConn(conn, ids)
	})
	if err != nil {
		return nil, fmt.Errorf("store: resolve header relationship navigation for %s: %w", id, err)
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

	// Teammate identity lookup on the same connection (never takes a second pooled conn).
	teammates, err := claudeTeammatesOnConn(conn, []string{string(id)})
	if err != nil {
		return nil, fmt.Errorf("store: read header teammate identity for %s: %w", id, err)
	}
	if tm, ok := teammates[string(id)]; ok {
		payload.Teammate = &tm
	}

	return payload, nil
}

// HasActiveHarmonizedGeneration reports whether the session currently has an
// active harmonized v2 generation (PK lookup only, zero blob reads).
func (s *Store) HasActiveHarmonizedGeneration(ctx context.Context, id ingest.SessionID) (bool, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return false, fmt.Errorf("store: check harmonized generation take connection: %w", err)
	}
	defer s.pool.Put(conn)
	_, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	return harmonized, err
}

// ReadSessionLevelNativeMetadata returns the ordered, attachment-free native
// metadata records for the active harmonized main partition of a session.
// It queries session_section_native_metadata by primary-key prefix with zero
// content blob reads, returning nil when the session has no harmonized
// generation or no session-level records.
func (s *Store) ReadSessionLevelNativeMetadata(ctx context.Context, id ingest.SessionID) ([]schema.NativeMetadataRecord, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: read session-level native metadata take connection: %w", err)
	}
	defer s.pool.Put(conn)

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return nil, err
	}
	if !harmonized {
		return nil, nil
	}

	var records []schema.NativeMetadataRecord
	err = sqlitex.ExecuteTransient(conn, `SELECT native_id, kind, source_entry_ref, source_type, source_message_role, custom_type, data
FROM session_section_native_metadata
WHERE session_id = ? AND generation_id = ? AND partition_id = 0
  AND attachment_turn_index IS NULL AND attachment_tool_call_id IS NULL
ORDER BY ordinal`, &sqlitex.ExecOptions{
		Args: []any{string(id), activeGen},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			record := schema.NativeMetadataRecord{
				ID:   stmt.ColumnText(0),
				Kind: schema.NativeMetadataKind(stmt.ColumnText(1)),
				Source: schema.NativeSourceRef{
					EntryRef:   schema.SourceEntryRef(stmt.ColumnText(2)),
					SourceType: schema.NativeMetadataSourceType(stmt.ColumnText(3)),
				},
				CustomType: stmt.ColumnText(5),
			}
			if stmt.ColumnType(4) != sqlite.TypeNull {
				record.Source.MessageRole = schema.NativePiMessageRole(stmt.ColumnText(4))
			}
			if stmt.ColumnType(6) != sqlite.TypeNull {
				record.Data = append([]byte(nil), stmt.ColumnText(6)...)
			}
			records = append(records, record)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: read session-level native metadata for %s: %w", id, err)
	}
	if len(records) == 0 {
		return nil, nil
	}
	return records, nil
}

// ListChildSessionsPage returns one bounded page of child (subagent) session
// summaries for a stored parent session, ordered by start time ascending then
// session ID ascending.
func (s *Store) ListChildSessionsPage(ctx context.Context, parentID ingest.SessionID, page, perPage int) (schema.ChildSessionPage, error) {
	if perPage == 0 {
		perPage = int(schema.PageSize25)
	}
	ps := schema.PageSize(perPage)
	if !ps.IsValid() {
		return schema.ChildSessionPage{}, fmt.Errorf("store: list child sessions for %s: perPage %d is outside {25, 50, 100}", parentID, perPage)
	}
	if page < 1 || page > maxSafeJSONInt || page-1 > math.MaxInt/perPage {
		return schema.ChildSessionPage{}, fmt.Errorf("store: list child sessions for %s: page %d is outside valid bounds: %w", parentID, page, ErrInvalidPage)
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
    COALESCE(m.outcome, ''), s.start_ms, s.end_ms, COALESCE(st.turn_count, 0), COALESCE(p.canonical_cwd, p.project_hash, '')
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

type structuralEntryRow struct {
	partitionID int
	entry       schema.SessionEntry
	byteLength  int
}

type foldedStructuralTurn struct {
	partitionID     int
	position        int
	firstEntryIndex int
	lastEntryIndex  int
	resultEntries   []int
	entryCount      int
	byteLength      int
	displayNumber   string
	resumeBoundary  schema.EarlierHistoryState
	turn            ingest.Turn
	entry           schema.SessionEntry
}

// loadImageFactsForFold reads attachment metadata before taking a pooled
// connection so structural folds match segmentProducer.foldEntries without
// holding two connections concurrently.
func (s *Store) loadImageFactsForFold(ctx context.Context, id ingest.SessionID) (map[string]ingest.ImageFacts, error) {
	if s.attachments == nil {
		return nil, nil
	}
	return s.ImageFacts(ctx, id)
}

// ReadFirstPageTurnOutlines returns bounded page-1 structural turn outlines
// using keyset pagination over structural metadata columns only (zero immutable
// content blob reads), folded through the same ingest.EntriesToTurnsWithImages
// rule used by full transcript projection.
func (s *Store) ReadFirstPageTurnOutlines(ctx context.Context, id ingest.SessionID, limit int) (schema.TranscriptPageOutline, error) {
	if limit == 0 {
		limit = schema.TranscriptOutlineLimitDefault
	}
	if limit < schema.TranscriptOutlineLimitMinimum || limit > schema.TranscriptOutlineLimitMaximum {
		return schema.TranscriptPageOutline{}, fmt.Errorf("store: outline limit %d is outside %d..%d", limit, schema.TranscriptOutlineLimitMinimum, schema.TranscriptOutlineLimitMaximum)
	}

	facts, err := s.loadImageFactsForFold(ctx, id)
	if err != nil {
		return schema.TranscriptPageOutline{}, err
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

	var harness schema.Harness
	if err := sqlitex.ExecuteTransient(conn, `SELECT model_harness FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			harness = schema.Harness(stmt.ColumnText(0))
			return nil
		},
	}); err != nil {
		return schema.TranscriptPageOutline{}, fmt.Errorf("store: read session harness for outline %s: %w", id, err)
	}

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return schema.TranscriptPageOutline{}, err
	}

	stubsByParent, knownChildren, err := loadSubagentStubIndexOnConn(conn, schema.SessionID(id), activeGen, harmonized)
	if err != nil {
		return schema.TranscriptPageOutline{}, err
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

	batchSize := max((limit+1)*4, 128)
	rows := make([]schema.TurnOutlineRow, 0, limit)
	hasMore := false
	var numberState ingest.PartitionNumberState

	for _, partID := range partitionOrder {
		if len(rows) >= limit && hasMore {
			break
		}
		// Keyset pagination per partition until we have enough finalized folded
		// turns (limit+2 across partitions so the trailing depth-0 entry's
		// children are guaranteed present) or the partition ends.
		var raw []structuralEntryRow
		afterEntryIndex := -1
		var folded []foldedStructuralTurn
		moreInPart := true
		for moreInPart {
			batch, more, qErr := readStructuralEntriesOnConn(conn, schema.SessionID(id), activeGen, harmonized, partID, afterEntryIndex, batchSize)
			if qErr != nil {
				return schema.TranscriptPageOutline{}, qErr
			}
			moreInPart = more
			if len(batch) == 0 {
				break
			}
			raw = append(raw, batch...)
			afterEntryIndex = batch[len(batch)-1].entry.EntryIndex

			// Snapshot numbering state while probing whether we have enough folded rows.
			probeState := numberState
			folded = foldStructuralPartition(raw, facts, harness, hasMigratedPrefix && partID == 0, &probeState, len(rows))
			if len(rows)+len(folded) >= limit+2 {
				break
			}
		}
		folded = foldStructuralPartition(raw, facts, harness, hasMigratedPrefix && partID == 0, &numberState, len(rows))
		take := min(len(folded), limit-len(rows))
		var stubsByTurnPos map[int][]schema.TurnOutlineSubagentStub
		if take > 0 && (len(stubsByParent) > 0 || len(knownChildren) > 0) {
			spans := foldedTurnsToStubSpans(folded[:take])
			var stubErr error
			stubsByTurnPos, stubErr = resolvePageSubagentStubsOnConn(conn, schema.SessionID(id), activeGen, harmonized, partID, raw, spans, stubsByParent, knownChildren)
			if stubErr != nil {
				return schema.TranscriptPageOutline{}, stubErr
			}
		}
		for i := range folded {
			if len(rows) == limit {
				hasMore = true
				break
			}
			rows = append(rows, foldedTurnToOutlineRow(folded[i], stubsByTurnPos[folded[i].position]))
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
func (s *Store) ReadPartitionCutMetadata(ctx context.Context, id ingest.SessionID, linkedEntry *int) (PartitionCutMetadata, error) {
	facts, err := s.loadImageFactsForFold(ctx, id)
	if err != nil {
		return PartitionCutMetadata{}, err
	}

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
		hasMigrated := len(migratedIDs) > 0
		partitionOrder := append(append([]int(nil), migratedIDs...), 0)
		var numberState ingest.PartitionNumberState
		mainRows := make([]PartitionCutRow, 0)
		for _, pid := range partitionOrder {
			partEntries, _, err := readStructuralEntriesOnConn(conn, schema.SessionID(id), activeGen, true, pid, -1, 0)
			if err != nil {
				return PartitionCutMetadata{}, err
			}
			folded := foldStructuralPartition(partEntries, facts, meta.Harness, hasMigrated && pid == 0, &numberState, len(mainRows))
			first := len(mainRows)
			for _, f := range folded {
				mainRows = append(mainRows, foldedTurnToCutRow(f))
			}
			markLinkedEntry(mainRows[first:], partEntries, folded, linkedEntry)
		}
		meta.MainRows = mainRows

		// Build on-demand history sections for uncertain_unresolved (OpenCode forks).
		for idx, sec := range unresolvedSections {
			histEntries, _, err := readStructuralEntriesOnConn(conn, schema.SessionID(id), activeGen, true, sec.partitionID, -1, 0)
			if err != nil {
				return PartitionCutMetadata{}, err
			}
			var histNumbers ingest.PartitionNumberState
			folded := foldStructuralPartition(histEntries, facts, meta.Harness, false, &histNumbers, 0)
			histRows := make([]PartitionCutRow, len(folded))
			for i, f := range folded {
				histRows[i] = foldedTurnToCutRow(f)
			}
			markLinkedEntry(histRows, histEntries, folded, linkedEntry)
			meta.History = append(meta.History, PartitionHistoryMeta{
				SectionIndex: idx,
				PartitionID:  sec.partitionID,
				State:        sec.state,
				Rows:         histRows,
			})
		}
		return meta, nil
	}

	// Legacy V1 session: partition 0 only from session_entries LEFT JOIN session_entry_full_content.
	v1Entries, _, err := readStructuralEntriesOnConn(conn, schema.SessionID(id), "", false, 0, -1, 0)
	if err != nil {
		return PartitionCutMetadata{}, err
	}
	var numberState ingest.PartitionNumberState
	folded := foldStructuralPartition(v1Entries, facts, meta.Harness, false, &numberState, 0)
	mainRows := make([]PartitionCutRow, len(folded))
	for i, f := range folded {
		mainRows[i] = foldedTurnToCutRow(f)
	}
	markLinkedEntry(mainRows, v1Entries, folded, linkedEntry)
	meta.MainRows = mainRows
	return meta, nil
}

// ReadSegmentSubagentStubs resolves verified subagent stubs for one segment's
// positioned rows (main or history partition) using zero content blob reads
// and SQL queries bounded to the requested rows.
func (s *Store) ReadSegmentSubagentStubs(ctx context.Context, id ingest.SessionID, rows []PartitionCutRow) (map[int][]schema.TurnOutlineSubagentStub, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: read segment subagent stubs take connection: %w", err)
	}
	defer s.pool.Put(conn)

	if _, _, err := readSessionRepresentationOnConn(conn, schema.SessionID(id)); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return nil, err
	}

	stubsByParent, knownChildren, err := loadSubagentStubIndexOnConn(conn, schema.SessionID(id), activeGen, harmonized)
	if err != nil {
		return nil, err
	}
	if len(stubsByParent) == 0 && len(knownChildren) == 0 {
		return nil, nil
	}

	type partitionGroup struct {
		partitionID int
		spans       []subagentStubRowSpan
	}
	groups := make([]partitionGroup, 0, 2)
	for _, r := range rows {
		if !harmonized && r.PartitionID != 0 {
			continue
		}
		span := subagentStubRowSpan{
			position:        r.Position,
			firstEntryIndex: r.FirstEntryIndex,
			lastEntryIndex:  r.LastEntryIndex,
			entryID:         r.EntryID,
		}
		if len(groups) == 0 || groups[len(groups)-1].partitionID != r.PartitionID {
			groups = append(groups, partitionGroup{
				partitionID: r.PartitionID,
				spans:       []subagentStubRowSpan{span},
			})
		} else {
			groups[len(groups)-1].spans = append(groups[len(groups)-1].spans, span)
		}
	}

	var combined map[int][]schema.TurnOutlineSubagentStub
	for _, grp := range groups {
		partStubs, partErr := resolvePageSubagentStubsOnConn(
			conn,
			schema.SessionID(id),
			activeGen,
			harmonized,
			grp.partitionID,
			nil,
			grp.spans,
			stubsByParent,
			knownChildren,
		)
		if partErr != nil {
			return nil, partErr
		}
		if len(partStubs) == 0 {
			continue
		}
		if combined == nil {
			combined = make(map[int][]schema.TurnOutlineSubagentStub, len(partStubs))
		}
		for pos, stubs := range partStubs {
			combined[pos] = append(combined[pos], stubs...)
		}
	}
	return combined, nil
}

// ReadSessionPartitionEntries hydrates only the stored entries in
// [fromEntryIndex, toEntryIndex] for the given partition, verifying harmonized
// bodies through verifyHarmonizedContentRow / verifySnapshotBody and opening
// content blobs strictly for those entries.
func (s *Store) ReadSessionPartitionEntries(ctx context.Context, id ingest.SessionID, partitionID, fromEntryIndex, toEntryIndex int) ([]schema.SessionEntry, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: read partition entries take connection: %w", err)
	}
	defer s.pool.Put(conn)

	// Fail closed with ErrSessionNotFound when the session does not exist.
	if _, _, err := readSessionRepresentationOnConn(conn, schema.SessionID(id)); err != nil {
		return nil, err
	}

	activeGen, harmonized, err := harmonizedActiveOnConn(conn, schema.SessionID(id))
	if err != nil {
		return nil, err
	}
	if harmonized {
		rowsID, err := rowsGenerationIDOnConn(conn, schema.SessionID(id), activeGen)
		if err != nil {
			return nil, fmt.Errorf("store: resolve generation rows id for %s: %w", id, err)
		}
		type mappedBody struct {
			row               EntryRecord
			contentByteLength int64
			hasContentRecord  bool
		}
		var bodies []mappedBody
		query := `SELECT
    b.body_id, b.session_id, b.body_digest, b.entry_index, b.harness, b.entry_type, b.role,
    b.timestamp_ms, b.content_preview, b.tokens_in, b.tokens_out,
    b.has_tool_use, b.tool_kind, b.tool_names_csv,
    b.has_thinking, b.is_error, b.stop_reason, b.raw_byte_length,
    b.tool_call_id, b.entry_id, b.parent_entry_id, b.depth, b.parent_index,
    b.tool_input, b.tool_output,
    b.model_id, b.tokens_reasoning, b.cache_read, b.cache_write,
    b.extra, b.extra_verbatim, b.part_type, b.source_entry_ref,
    b.prov_origin, b.prov_actor, b.prov_delivery, b.prov_ownership,
    b.prov_evidence, b.prov_input_modality, b.prov_submission_ref,
    c.byte_length
FROM session_generation_entries m
JOIN session_entry_bodies b
  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
LEFT JOIN session_generation_content gc
  ON gc.session_id = m.session_id AND gc.generation_id = m.generation_id AND gc.source_entry_ref = m.source_entry_ref
LEFT JOIN session_content c
  ON c.session_id = gc.session_id AND c.digest = gc.digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?
  AND m.entry_index >= ? AND m.entry_index <= ?
ORDER BY m.entry_index`
		if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: []any{string(id), rowsID, partitionID, fromEntryIndex, toEntryIndex},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				row, scanErr := scanBodyRow(stmt, 0)
				if scanErr != nil {
					return scanErr
				}
				mb := mappedBody{row: row}
				if stmt.ColumnType(40) != sqlite.TypeNull {
					mb.hasContentRecord = true
					mb.contentByteLength = stmt.ColumnInt64(40)
				}
				bodies = append(bodies, mb)
				return nil
			},
		}); err != nil {
			return nil, fmt.Errorf("store: read harmonized partition %d entries [%d..%d] for %s: %w", partitionID, fromEntryIndex, toEntryIndex, id, err)
		}

		entries := make([]schema.SessionEntry, 0, len(bodies))
		for _, mb := range bodies {
			entry := entryFromRow(mb.row)
			if entry.SourceEntryRef != "" {
				if mb.row.BodyDigest == "" {
					return nil, fmt.Errorf("store: harmonized content record for ref %q carries no integrity digest; no bytes were served; re-index the session to repair its refs", entry.SourceEntryRef)
				}
				expectedLen := int64(len(harmonizedContentField(entry)))
				if mb.hasContentRecord {
					expectedLen = mb.contentByteLength
				}
				if _, err := verifyHarmonizedContentRow(schema.SessionID(id), mb.row, expectedLen); err != nil {
					return nil, err
				}
				s.blobReads.Add(1)
			} else {
				if err := verifySnapshotBody(mb.row); err != nil {
					return nil, err
				}
			}
			entries = append(entries, entry)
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

const sqlStructuralHarmonizedCols = `
    m.entry_index, b.harness, b.entry_type, b.role, b.timestamp_ms, b.content_preview,
    b.has_tool_use, b.tool_kind, b.tool_names_csv, b.has_thinking, b.is_error,
    b.raw_byte_length, b.tool_call_id, b.entry_id, b.depth, b.parent_index,
    b.extra, b.part_type, b.source_entry_ref,
    b.prov_origin, b.prov_actor, b.prov_delivery, b.prov_ownership,
    b.prov_evidence, b.prov_input_modality, b.prov_submission_ref,
    COALESCE(c.byte_length, b.raw_byte_length, length(COALESCE(b.content_preview, '')), 0)`

const sqlStructuralV1Cols = `
    e.entry_index, e.provider, e.entry_type, e.role, e.timestamp_ms, e.content_preview,
    e.has_tool_use, e.tool_kind, e.tool_names_csv, e.has_thinking, e.is_error,
    e.raw_byte_length, e.tool_call_id, e.entry_id, e.depth, e.parent_index,
    e.extra, e.part_type, '',
    NULL, NULL, NULL, NULL, NULL, NULL, NULL,
    COALESCE(f.full_byte_length, e.raw_byte_length, length(COALESCE(e.content_preview, '')), 0)`

func scanStructuralEntryRow(stmt *sqlite.Stmt, sessionID schema.SessionID, partitionID int) structuralEntryRow {
	e := schema.SessionEntry{
		SessionID:      sessionID,
		EntryIndex:     stmt.ColumnInt(0),
		Harness:        schema.Harness(stmt.ColumnText(1)),
		EntryType:      schema.EntryType(stmt.ColumnText(2)),
		Role:           schema.Role(stmt.ColumnText(3)),
		TimestampMs:    nullableInt64Col(stmt, 4),
		ContentPreview: nullableText(stmt, 5),
		HasToolUse:     stmt.ColumnInt(6) == 1,
		ToolNamesCSV:   nullableText(stmt, 8),
		HasThinking:    stmt.ColumnInt(9) == 1,
		IsError:        stmt.ColumnInt(10) == 1,
		RawByteLength:  nullableIntCol(stmt, 11),
		ToolCallID:     nullableText(stmt, 12),
		EntryID:        nullableText(stmt, 13),
		Depth:          stmt.ColumnInt(14),
		ParentIndex:    nullableIntCol(stmt, 15),
		Extra:          nullableText(stmt, 16),
		PartType:       nullableText(stmt, 17),
		SourceEntryRef: schema.SourceEntryRef(stmt.ColumnText(18)),
		Provenance:     scanProvenance(stmt, 19),
	}
	if stmt.ColumnType(7) != sqlite.TypeNull {
		kind := schema.ToolCallKind(stmt.ColumnText(7))
		e.ToolKind = &kind
	}
	byteLen := stmt.ColumnInt(26)
	if byteLen < 2 {
		byteLen = 2 // minimum JSON string quotes ""
	}
	return structuralEntryRow{
		partitionID: partitionID,
		entry:       e,
		byteLength:  byteLen,
	}
}

// readStructuralEntriesOnConn reads structural metadata rows for one partition
// without touching content blobs. When batchSize > 0, it performs keyset
// pagination after afterEntryIndex and reports whether more rows remain; when
// batchSize <= 0, it reads every row in the partition.
func readStructuralEntriesOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string, harmonized bool, partitionID int, afterEntryIndex int, batchSize int) ([]structuralEntryRow, bool, error) {
	var query string
	var args []any
	if harmonized {
		rowsID, err := rowsGenerationIDOnConn(conn, sessionID, generationID)
		if err != nil {
			return nil, false, err
		}
		query = `SELECT` + sqlStructuralHarmonizedCols + `
FROM session_generation_entries m
JOIN session_entry_bodies b
  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
LEFT JOIN session_generation_content gc
  ON gc.session_id = m.session_id AND gc.generation_id = m.generation_id AND gc.source_entry_ref = m.source_entry_ref
LEFT JOIN session_content c
  ON c.session_id = gc.session_id AND c.digest = gc.digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?`
		args = []any{string(sessionID), rowsID, partitionID}
		if batchSize > 0 {
			query += ` AND m.entry_index > ?`
			args = append(args, afterEntryIndex)
		}
		query += ` ORDER BY m.entry_index`
	} else {
		query = `SELECT` + sqlStructuralV1Cols + `
FROM session_entries e
LEFT JOIN session_entry_full_content f
  ON f.session_id = e.session_id AND f.entry_index = e.entry_index
WHERE e.session_id = ?`
		args = []any{string(sessionID)}
		if batchSize > 0 {
			query += ` AND e.entry_index > ?`
			args = append(args, afterEntryIndex)
		}
		query += ` ORDER BY e.entry_index`
	}
	if batchSize > 0 {
		query += ` LIMIT ?`
		args = append(args, batchSize+1)
	}

	var entries []structuralEntryRow
	if batchSize > 0 {
		entries = make([]structuralEntryRow, 0, min(batchSize, 256))
	}
	more := false
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			if batchSize > 0 && len(entries) >= batchSize {
				more = true
				return nil
			}
			entries = append(entries, scanStructuralEntryRow(stmt, sessionID, partitionID))
			return nil
		},
	}); err != nil {
		return nil, false, fmt.Errorf("store: read structural entries for %s: %w", sessionID, err)
	}
	return entries, more, nil
}

// foldStructuralPartition folds one partition's structural entries through
// ingest.EntriesToTurnsWithImages — the exact same fold rule as full
// transcript projection — and assigns continuous positions, display numbers
// from the shared schema.CookTranscriptRows rule (ingest.PartitionNumberState),
// entry spans, and zero-blob byte lengths.
func foldStructuralPartition(
	raw []structuralEntryRow,
	facts map[string]ingest.ImageFacts,
	harness schema.Harness,
	markResumeBoundary bool,
	numberState *ingest.PartitionNumberState,
	basePos int,
) []foldedStructuralTurn {
	if len(raw) == 0 {
		return nil
	}
	entries := make([]schema.SessionEntry, len(raw))
	rawByEntryIndex := make(map[int]structuralEntryRow, len(raw))
	for i, r := range raw {
		entries[i] = r.entry
		rawByEntryIndex[r.entry.EntryIndex] = r
	}

	turns := ingest.EntriesToTurnsWithImages(entries, facts)
	if len(turns) == 0 {
		return nil
	}

	displayNumbers, hasNumbers := numberState.NextSegment(turns, harness)

	keptPosByEntryIndex := make(map[int]int, len(turns))
	folded := make([]foldedStructuralTurn, len(turns))
	for i, turn := range turns {
		r := rawByEntryIndex[turn.Index]
		pos := basePos + i
		displayNum := ""
		if hasNumbers && i < len(displayNumbers) {
			displayNum = displayNumbers[i]
		}
		ft := foldedStructuralTurn{
			partitionID:     r.partitionID,
			position:        pos,
			firstEntryIndex: turn.Index,
			lastEntryIndex:  turn.Index,
			entryCount:      1,
			byteLength:      r.byteLength,
			displayNumber:   displayNum,
			turn:            turn,
			entry:           r.entry,
		}
		if markResumeBoundary && i == 0 {
			ft.resumeBoundary = schema.EarlierHistoryUncertainMigrated
		}
		keptPosByEntryIndex[turn.Index] = i
		folded[i] = ft
	}

	// Fold every suppressed entry's entry-index span and byte length into its
	// owning surviving turn (parent by ParentIndex when present, otherwise the
	// preceding surviving turn in the partition) so segment hydration slices
	// [FirstEntryIndex, LastEntryIndex] always carry all folded children and
	// tool_result wrappers.
	//
	// A tool result belongs to the turn that made the call. When a later turn
	// has begun by the time the result is stored, the owner lists the result
	// on its own: widening the owner's span would also cover the later turn's
	// tool calls, and subagent stubs are resolved from those spans.
	callOwners := make(map[string][]int)
	for i, turn := range turns {
		for _, call := range turn.ToolCalls {
			if owners := callOwners[call.ID]; call.ID != "" && !slices.Contains(owners, i) {
				callOwners[call.ID] = append(owners, i)
			}
		}
	}
	lastKeptIdx := -1
	for _, r := range raw {
		if idx, kept := keptPosByEntryIndex[r.entry.EntryIndex]; kept {
			lastKeptIdx = idx
			continue
		}
		owner := -1
		if r.entry.ParentIndex != nil {
			if idx, ok := keptPosByEntryIndex[*r.entry.ParentIndex]; ok {
				owner = idx
			}
		}
		if owner < 0 {
			owner = lastKeptIdx
		}
		if r.entry.EntryType == schema.EntryTypeToolResult && r.entry.ToolCallID != nil {
			if callers := callOwners[*r.entry.ToolCallID]; len(callers) > 0 && !slices.Contains(callers, owner) {
				for _, caller := range callers {
					target := &folded[caller]
					target.resultEntries = append(target.resultEntries, r.entry.EntryIndex)
					target.entryCount++
					target.byteLength += r.byteLength
				}
				continue
			}
		}
		if owner >= 0 {
			target := &folded[owner]
			if r.entry.EntryIndex < target.firstEntryIndex {
				target.firstEntryIndex = r.entry.EntryIndex
			}
			if r.entry.EntryIndex > target.lastEntryIndex {
				target.lastEntryIndex = r.entry.EntryIndex
			}
			target.entryCount++
			target.byteLength += r.byteLength
		}
	}
	return folded
}

// markLinkedEntry marks the row of one partition that shows the linked entry, if
// a row does. rows and folded are the same turns in the same order.
func markLinkedEntry(rows []PartitionCutRow, raw []structuralEntryRow, folded []foldedStructuralTurn, linkedEntry *int) {
	if linkedEntry == nil {
		return
	}
	if i := turnShowingEntry(raw, folded, *linkedEntry); i >= 0 {
		rows[i].ShowsLinked = true
	}
}

// turnShowingEntry returns the index of the folded turn that shows an entry, or -1
// when none does. A result is shown with the call it answers, and so is the record
// that carries it, even when another turn stands between them: the entry spans
// overlap there and cannot tell.
func turnShowingEntry(raw []structuralEntryRow, folded []foldedStructuralTurn, entryIndex int) int {
	turnOf := func(index int) int {
		return slices.IndexFunc(folded, func(f foldedStructuralTurn) bool { return f.turn.Index == index })
	}
	if i := turnOf(entryIndex); i >= 0 {
		return i
	}
	at := slices.IndexFunc(raw, func(r structuralEntryRow) bool { return r.entry.EntryIndex == entryIndex })
	if at < 0 {
		return -1
	}
	entry := raw[at].entry
	isResult := func(e schema.SessionEntry) bool {
		return e.EntryType == schema.EntryTypeToolResult && e.ToolCallID != nil
	}
	result := entry
	if !isResult(entry) {
		if child := slices.IndexFunc(raw, func(r structuralEntryRow) bool {
			return isResult(r.entry) && r.entry.ParentIndex != nil && *r.entry.ParentIndex == entryIndex
		}); child >= 0 {
			result = raw[child].entry
		}
	}
	if isResult(result) {
		if i := slices.IndexFunc(folded, func(f foldedStructuralTurn) bool {
			return slices.ContainsFunc(f.turn.ToolCalls, func(call ingest.ToolCall) bool { return call.ID == *result.ToolCallID })
		}); i >= 0 {
			return i
		}
	}
	if entry.ParentIndex != nil {
		if i := turnOf(*entry.ParentIndex); i >= 0 {
			return i
		}
	}
	// Anything else belongs to the turn before it, as in foldStructuralPartition.
	before := -1
	for i, f := range folded {
		if f.turn.Index < entryIndex {
			before = i
		}
	}
	return before
}

func foldedTurnToCutRow(f foldedStructuralTurn) PartitionCutRow {
	var entryID string
	if f.entry.EntryID != nil {
		entryID = *f.entry.EntryID
	}
	return PartitionCutRow{
		Position:        f.position,
		PartitionID:     f.partitionID,
		FirstEntryIndex: f.firstEntryIndex,
		LastEntryIndex:  f.lastEntryIndex,
		EntryCount:      f.entryCount,
		RecordedIndex:   f.turn.Index,
		EntryID:         entryID,
		Role:            f.turn.Role,
		EntryType:       f.turn.EntryType,
		Depth:           f.turn.Depth,
		HasProse:        strings.TrimSpace(f.turn.Content) != "",
		ByteLength:      f.byteLength,
		DisplayNumber:   f.displayNumber,
		ResumeBoundary:  f.resumeBoundary,
		ResultIndexes:   f.resultEntries,
	}
}

func foldedTurnToOutlineRow(
	f foldedStructuralTurn,
	resolvedStubs []schema.TurnOutlineSubagentStub,
) schema.TurnOutlineRow {
	recIdx := f.turn.Index
	var tsMs int64
	if f.entry.TimestampMs != nil {
		tsMs = *f.entry.TimestampMs
	}
	row := schema.TurnOutlineRow{
		Position:           f.position,
		RecordedIndexState: schema.TranscriptRecordedIndexPresent,
		RecordedIndex:      &recIdx,
		DisplayNumber:      f.displayNumber,
		Role:               f.turn.Role,
		EntryType:          f.turn.EntryType,
		Depth:              f.turn.Depth,
		ParentIndex:        f.turn.ParentIndex,
		TimestampMs:        tsMs,
		HasProse:           strings.TrimSpace(f.turn.Content) != "",
		HasToolUse:         len(f.turn.ToolCalls) > 0 || f.entry.HasToolUse || f.turn.EntryType == schema.EntryTypeToolUse,
		HasThinking:        f.turn.HasThinking || f.turn.EntryType == schema.EntryTypeThinking,
		IsError:            f.entry.IsError || f.turn.EntryType == schema.EntryTypeError,
		Compaction:         f.turn.Provenance != nil && f.turn.Provenance.Origin == schema.ContentOriginGeneratedSummary,
		ResumeBoundary:     f.resumeBoundary != "",
	}
	if f.entry.ToolKind != nil && f.entry.ToolKind.IsValid() {
		row.ToolKind = *f.entry.ToolKind
	}
	if f.entry.ToolNamesCSV != nil && *f.entry.ToolNamesCSV != "" {
		row.ToolNames = appendUniqueCSV(row.ToolNames, *f.entry.ToolNamesCSV)
	}
	for _, tc := range f.turn.ToolCalls {
		if row.ToolKind == "" && tc.ToolKind.IsValid() {
			row.ToolKind = tc.ToolKind
		}
		if tc.Name != "" {
			row.ToolNames = appendUniqueCSV(row.ToolNames, tc.Name)
		}
		if tc.IsError {
			row.IsError = true
		}
	}
	if len(resolvedStubs) > 0 {
		row.SubagentStubs = resolvedStubs
	}
	return row
}

var (
	reClaudeAgentID  = regexp.MustCompile(`agentId:\s*([A-Za-z0-9_-]+)`)
	reCodexAgentID   = regexp.MustCompile(`"agent_id"\s*:\s*"([A-Za-z0-9_-]+)"`)
	reOpenCodeTaskID = regexp.MustCompile(`task_id:\s*([A-Za-z0-9_-]+)`)
)

var subagentToolNames = map[string]bool{
	"agent":       true,
	"task":        true,
	"spawn_agent": true,
}

func isSubagentSpawningTool(toolNamesCSV *string) bool {
	if toolNamesCSV == nil || *toolNamesCSV == "" {
		return false
	}
	for _, part := range strings.Split(*toolNamesCSV, ",") {
		if subagentToolNames[strings.ToLower(strings.TrimSpace(part))] {
			return true
		}
	}
	return false
}

func extractSubagentIDsFromToolOutput(output string, knownChildren map[string]schema.SessionID) []schema.SessionID {
	if output == "" || len(knownChildren) == 0 {
		return nil
	}
	var found []schema.SessionID
	seen := map[schema.SessionID]bool{}
	tryCandidate := func(candidate string) {
		if candidate == "" {
			return
		}
		childSID, ok := knownChildren[candidate]
		if !ok {
			childSID, ok = knownChildren["agent-"+candidate]
		}
		if ok && !seen[childSID] {
			seen[childSID] = true
			found = append(found, childSID)
		}
	}
	for _, re := range []*regexp.Regexp{reClaudeAgentID, reCodexAgentID, reOpenCodeTaskID} {
		for _, m := range re.FindAllStringSubmatch(output, -1) {
			if len(m) >= 2 {
				tryCandidate(m[1])
			}
		}
	}
	return found
}

type subagentStubRowSpan struct {
	position        int
	firstEntryIndex int
	lastEntryIndex  int
	entryID         string
}

type spawningToolUseRow struct {
	entryIndex   int
	toolCallID   string
	toolNamesCSV string
}

func foldedTurnsToStubSpans(turns []foldedStructuralTurn) []subagentStubRowSpan {
	spans := make([]subagentStubRowSpan, len(turns))
	for i, ft := range turns {
		var entryID string
		if ft.entry.EntryID != nil {
			entryID = *ft.entry.EntryID
		}
		spans[i] = subagentStubRowSpan{
			position:        ft.position,
			firstEntryIndex: ft.firstEntryIndex,
			lastEntryIndex:  ft.lastEntryIndex,
			entryID:         entryID,
		}
	}
	return spans
}

// loadSubagentStubIndexOnConn builds the explicit parent_uuid stub lookup
// (from session_generation_subagents) and the verified known-children lookup
// (from session_generation_subagents and stored child sessions) for a session.
func loadSubagentStubIndexOnConn(
	conn *sqlite.Conn,
	sessionID schema.SessionID,
	activeGen string,
	harmonized bool,
) (stubsByParent map[string][]schema.TurnOutlineSubagentStub, knownChildren map[string]schema.SessionID, err error) {
	stubsByParent = map[string][]schema.TurnOutlineSubagentStub{}
	knownChildren = map[string]schema.SessionID{}
	registerKnownChild := func(childSID schema.SessionID) {
		rawID := string(childSID)
		if rawID == "" {
			return
		}
		knownChildren[rawID] = childSID
		if bare, ok := strings.CutPrefix(rawID, "agent-"); ok && bare != "" {
			knownChildren[bare] = childSID
		}
	}
	if harmonized {
		if err := sqlitex.ExecuteTransient(conn, `SELECT subagent_session_id, parent_uuid FROM session_generation_subagents WHERE session_id = ? AND generation_id = ? ORDER BY ordinal`, &sqlitex.ExecOptions{
			Args: []any{string(sessionID), activeGen},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				subID := schema.SessionID(stmt.ColumnText(0))
				parentUUID := stmt.ColumnText(1)
				registerKnownChild(subID)
				stubsByParent[parentUUID] = append(stubsByParent[parentUUID], schema.TurnOutlineSubagentStub{
					SubagentSessionID: subID,
				})
				return nil
			},
		}); err != nil {
			return nil, nil, fmt.Errorf("store: read subagent stubs for %s: %w", sessionID, err)
		}
	}
	if err := sqlitex.ExecuteTransient(conn, `SELECT s.session_id FROM sessions s WHERE `+LogicalParentSQL("s")+` = ?`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			registerKnownChild(schema.SessionID(stmt.ColumnText(0)))
			return nil
		},
	}); err != nil {
		return nil, nil, fmt.Errorf("store: read child sessions for %s: %w", sessionID, err)
	}
	return stubsByParent, knownChildren, nil
}

func readSpawningToolUsesInRangeOnConn(
	conn *sqlite.Conn,
	sessionID schema.SessionID,
	generationID string,
	harmonized bool,
	partitionID int,
	minEntryIndex int,
	maxEntryIndex int,
) ([]spawningToolUseRow, error) {
	var query string
	var args []any
	if harmonized {
		rowsID, err := rowsGenerationIDOnConn(conn, sessionID, generationID)
		if err != nil {
			return nil, err
		}
		query = `SELECT m.entry_index, b.tool_call_id, COALESCE(b.tool_names_csv, '')
FROM session_generation_entries m
JOIN session_entry_bodies b
  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?
  AND m.entry_index >= ? AND m.entry_index <= ?
  AND b.entry_type = 'tool_use'
  AND b.tool_call_id IS NOT NULL AND b.tool_call_id != ''
ORDER BY m.entry_index`
		args = []any{string(sessionID), rowsID, partitionID, minEntryIndex, maxEntryIndex}
	} else {
		query = `SELECT entry_index, tool_call_id, COALESCE(tool_names_csv, '')
FROM session_entries
WHERE session_id = ?
  AND entry_index >= ? AND entry_index <= ?
  AND entry_type = 'tool_use'
  AND tool_call_id IS NOT NULL AND tool_call_id != ''
ORDER BY entry_index`
		args = []any{string(sessionID), minEntryIndex, maxEntryIndex}
	}
	var out []spawningToolUseRow
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			csv := stmt.ColumnText(2)
			if !isSubagentSpawningTool(&csv) {
				return nil
			}
			out = append(out, spawningToolUseRow{
				entryIndex:   stmt.ColumnInt(0),
				toolCallID:   stmt.ColumnText(1),
				toolNamesCSV: csv,
			})
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: read spawning tool_use entries for %s: %w", sessionID, err)
	}
	return out, nil
}

// resolvePageSubagentStubsOnConn maps any set of positioned rows in one
// partition to their verified stored child session stubs. It merges explicit
// session_generation_subagents.parent_uuid links with spawning tool_use
// (Agent/Task/spawn_agent) -> tool_result inline tool_output matches against
// knownChildren, with zero content blob reads and work bounded to rows.
func resolvePageSubagentStubsOnConn(
	conn *sqlite.Conn,
	sessionID schema.SessionID,
	generationID string,
	harmonized bool,
	partitionID int,
	raw []structuralEntryRow,
	rows []subagentStubRowSpan,
	stubsByParent map[string][]schema.TurnOutlineSubagentStub,
	knownChildren map[string]schema.SessionID,
) (map[int][]schema.TurnOutlineSubagentStub, error) {
	if len(rows) == 0 || (len(stubsByParent) == 0 && len(knownChildren) == 0) {
		return nil, nil
	}

	result := map[int][]schema.TurnOutlineSubagentStub{}
	seenByPos := map[int]map[schema.SessionID]bool{}
	appendStub := func(pos int, stub schema.TurnOutlineSubagentStub) {
		if stub.SubagentSessionID == "" {
			return
		}
		seen := seenByPos[pos]
		if seen == nil {
			seen = map[schema.SessionID]bool{}
			seenByPos[pos] = seen
		}
		if seen[stub.SubagentSessionID] {
			return
		}
		seen[stub.SubagentSessionID] = true
		result[pos] = append(result[pos], stub)
	}

	for _, row := range rows {
		if row.entryID == "" {
			continue
		}
		for _, stub := range stubsByParent[row.entryID] {
			appendStub(row.position, stub)
		}
	}

	if len(knownChildren) > 0 {
		// Collect spawning tool_call_ids owned by each requested row.
		turnPosByCallID := map[string]int{}
		callIDs := make([]string, 0)
		if raw != nil {
			for _, row := range rows {
				for _, r := range raw {
					if r.entry.EntryIndex < row.firstEntryIndex || r.entry.EntryIndex > row.lastEntryIndex {
						continue
					}
					if r.entry.EntryType != schema.EntryTypeToolUse || r.entry.ToolCallID == nil || *r.entry.ToolCallID == "" {
						continue
					}
					if !isSubagentSpawningTool(r.entry.ToolNamesCSV) {
						continue
					}
					cid := *r.entry.ToolCallID
					if _, exists := turnPosByCallID[cid]; !exists {
						turnPosByCallID[cid] = row.position
						callIDs = append(callIDs, cid)
					}
				}
			}
		} else {
			minEntry := rows[0].firstEntryIndex
			maxEntry := rows[0].lastEntryIndex
			for _, row := range rows[1:] {
				if row.firstEntryIndex < minEntry {
					minEntry = row.firstEntryIndex
				}
				if row.lastEntryIndex > maxEntry {
					maxEntry = row.lastEntryIndex
				}
			}
			toolUses, err := readSpawningToolUsesInRangeOnConn(conn, sessionID, generationID, harmonized, partitionID, minEntry, maxEntry)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				for _, tu := range toolUses {
					if tu.entryIndex < row.firstEntryIndex || tu.entryIndex > row.lastEntryIndex {
						continue
					}
					if _, exists := turnPosByCallID[tu.toolCallID]; !exists {
						turnPosByCallID[tu.toolCallID] = row.position
						callIDs = append(callIDs, tu.toolCallID)
					}
				}
			}
		}

		if len(callIDs) > 0 {
			var rowsID string
			if harmonized {
				var err error
				rowsID, err = rowsGenerationIDOnConn(conn, sessionID, generationID)
				if err != nil {
					return nil, err
				}
			}
			const maxSQLiteInChunk = 500
			for start := 0; start < len(callIDs); start += maxSQLiteInChunk {
				chunk := callIDs[start:min(start+maxSQLiteInChunk, len(callIDs))]
				placeholders := strings.Repeat("?,", len(chunk))
				placeholders = placeholders[:len(placeholders)-1]

				var query string
				var args []any
				if harmonized {
					query = `SELECT b.tool_call_id, COALESCE(b.tool_output, '')
FROM session_generation_entries m
JOIN session_entry_bodies b
  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = ?
  AND b.entry_type = 'tool_result'
  AND b.tool_call_id IN (` + placeholders + `)
ORDER BY m.entry_index`
					args = make([]any, 0, 3+len(chunk))
					args = append(args, string(sessionID), rowsID, partitionID)
				} else {
					query = `SELECT tool_call_id, COALESCE(tool_output, '')
FROM session_entries
WHERE session_id = ? AND entry_type = 'tool_result' AND tool_call_id IN (` + placeholders + `)
ORDER BY entry_index`
					args = make([]any, 0, 1+len(chunk))
					args = append(args, string(sessionID))
				}
				for _, cid := range chunk {
					args = append(args, cid)
				}

				if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
					Args: args,
					ResultFunc: func(stmt *sqlite.Stmt) error {
						cid := stmt.ColumnText(0)
						output := stmt.ColumnText(1)
						turnPos, ok := turnPosByCallID[cid]
						if !ok {
							return nil
						}
						for _, childSID := range extractSubagentIDsFromToolOutput(output, knownChildren) {
							appendStub(turnPos, schema.TurnOutlineSubagentStub{
								SubagentSessionID: childSID,
							})
						}
						return nil
					},
				}); err != nil {
					return nil, fmt.Errorf("store: resolve subagent stubs for %s: %w", sessionID, err)
				}
			}
		}
	}

	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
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
