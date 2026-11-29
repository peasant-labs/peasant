package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// Compile-time guards: the production Store is the concrete SnapshotReader and
// ContentResolver consumed by the transcript hydration and export layers, and
// the SelectedSnapshotReader consumed by the explicit-selection detail and
// export builders.
var (
	_ indexformat.SnapshotReader        = (*Store)(nil)
	_ indexformat.ContentResolver       = (*Store)(nil)
	_ indexformat.PreviewSnapshotReader = (*Store)(nil)
	_ ingest.SelectedSnapshotReader     = (*Store)(nil)
)

// GenerationSnapshotsSupported reports whether this store was opened with the
// managed-generation file store and session lock namespace. Detail, export
// and publication prefer the snapshot boundary when true and use the preserved
// legacy content path otherwise. It is a support probe, never a content gate.
func (s *Store) GenerationSnapshotsSupported() bool {
	return s != nil && s.generationArtifacts != nil && s.sessionLocker != nil
}

// WithSessionSnapshot loads ONE immutable read snapshot for a session.
//
// A harmonized session reads from one SQLite read transaction with no
// session lock: every body is loaded and verified inside that transaction,
// including ref-less evidence, so later activation and sweep cannot disturb
// hydration. A file-backed or legacy session keeps the shared
// per-session OS lock from before the SQLite read transaction through the
// callback, because its blobs live on disk and cleanup could retire them.
//
// Either way the metadata, active generation, main and earlier partitions,
// contexts and content map load in one snapshot, the pool connection returns
// before the callback, and a concurrent activation or cleanup of a
// file-backed session waits on the exclusive lock until the callback
// returns. A callback that needs another store lookup proceeds without
// deadlocking at pool size one.
//
// A session with no active generation yields a legacy V1 snapshot whose
// LegacySource names the stored transcript; the caller uses the unchanged
// legacy callback and never falls back to mutable native data for a V2 read.
func (s *Store) WithSessionSnapshot(ctx context.Context, sessionID schema.SessionID, fn func(indexformat.ReadSnapshot) error) (retErr error) {
	return s.withSessionSnapshot(ctx, sessionID, true, ingest.SessionReadSelection{}, fn)
}

// WithSessionSnapshotSelected is the explicit-selection form of
// WithSessionSnapshot. A zero selection is authority mode and behaves exactly
// like WithSessionSnapshot, including the uniform latest-attempt refusal. A
// LastGood selection asks for the last-good full authority explicitly: the
// store resolves the active generation (or the preserved legacy/certificate
// read when the session has none) and refuses when the active authority is
// itself only a preview.
func (s *Store) WithSessionSnapshotSelected(ctx context.Context, sessionID schema.SessionID, selection ingest.SessionReadSelection, fn func(indexformat.ReadSnapshot) error) (retErr error) {
	return s.withSessionSnapshot(ctx, sessionID, true, selection, fn)
}

// WithSessionPreviewSnapshot reads display fields without digest verification.
// Only preview consumers opt in; authoritative reads use WithSessionSnapshot.
// A session with a latest attempt serves the latest attempt's
// generation here, so the bounded preview and the WS/HTTP detail payload carry
// the latest attempt's own content and counts.
func (s *Store) WithSessionPreviewSnapshot(ctx context.Context, sessionID schema.SessionID, fn func(indexformat.ReadSnapshot) error) error {
	return s.withSessionSnapshot(ctx, sessionID, false, ingest.SessionReadSelection{}, fn)
}

func (s *Store) withSessionSnapshot(ctx context.Context, sessionID schema.SessionID, authoritative bool, selection ingest.SessionReadSelection, fn func(indexformat.ReadSnapshot) error) (retErr error) {
	if s.sessionLocker == nil {
		return fmt.Errorf("store: managed generation support is not configured; a coherent session snapshot cannot be taken; open the store with WithGenerationArtifacts")
	}
	if !isHarmonizedSession(ctx, s, sessionID) {
		release, err := s.sessionLocker.LockShared(ctx, sessionID)
		if err != nil {
			return err
		}
		defer func() {
			if releaseErr := release(); releaseErr != nil && retErr == nil {
				retErr = releaseErr
			}
		}()
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection for session snapshot %s: %w", sessionID, err)
	}

	endSnapshot := sqlitex.Save(conn)
	// The latest-attempt decision runs BEFORE the read resolves to any
	// representation, so the refusal is uniform for a managed V2 authority and
	// for a V1-certificate or file-backed one. It reads the pointer only: the
	// latest attempt's own rows are touched on the preview path alone.
	pointer, readErr := readLatestAttemptPointerOnConn(conn, sessionID)
	var snapshot indexformat.ReadSnapshot
	if readErr == nil && selection.LastGood {
		// The last-good authority check is hoisted above the latest-attempt-pointer
		// branch so it protects every representation: a pointer-absent session
		// whose active authority is only a preview (an explicit rebuild) refuses
		// exactly like a latest attempt. It no-ops for a session with no active
		// generation, so the preserved legacy/certificate read still serves.
		readErr = validateLastGoodAuthorityOnConn(conn, sessionID)
	}
	if readErr == nil {
		if pointer.found() {
			snapshot, readErr = readLatestAttemptSnapshotModeOnConn(conn, sessionID, pointer, authoritative, selection)
		} else {
			snapshot, readErr = buildReadSnapshotModeOnConn(conn, sessionID, authoritative)
		}
	}
	endSnapshot(&readErr)
	// The snapshot is fully materialized in memory; return the pool connection
	// before invoking the callback while retaining the shared OS lock.
	s.pool.Put(conn)
	if readErr != nil {
		return readErr
	}
	if err := snapshot.Validate(); err != nil {
		return fmt.Errorf("store: the captured snapshot for session %s is not a coherent read: %w; no hydration was authorized", sessionID, err)
	}
	return fn(snapshot)
}

// readLatestAttemptSnapshotModeOnConn resolves the snapshot for a session that
// has a latest attempt. The decision is layer-correct and never blends
// generations:
//
//   - a preview read serves the latest attempt's own generation, so the
//     bounded preview and the detail payload carry the latest attempt's content
//     and its producer's counts;
//   - an authoritative read with LastGood serves the last-good full authority
//     — the active generation when one exists and the certificate certifies it
//     publishable, and the preserved legacy/certificate read when the session
//     has no active generation. The caller has already refused an active
//     authority that is only a preview, so a preview is never served as
//     last-good;
//   - every other authoritative read refuses with the latest-attempt
//     sentinel, before any representation is resolved.
func readLatestAttemptSnapshotModeOnConn(conn *sqlite.Conn, sessionID schema.SessionID, pointer latestAttemptPointer, authoritative bool, selection ingest.SessionReadSelection) (indexformat.ReadSnapshot, error) {
	if !authoritative {
		return harmonizedReadSnapshotModeOnConn(conn, sessionID, pointer.generationID, false)
	}
	if !selection.LastGood {
		return indexformat.ReadSnapshot{}, latestAttemptIncompleteError(sessionID)
	}
	return buildReadSnapshotModeOnConn(conn, sessionID, true)
}

// validateLastGoodAuthorityOnConn refuses an explicit last-good read whose
// active authority is itself only a preview. A session with no active
// generation keeps the preserved legacy/certificate read as its last-good
// authority, which is exactly the state a V1-certificate or file-backed
// authority keeps while a managed preview is kept beside it.
func validateLastGoodAuthorityOnConn(conn *sqlite.Conn, sessionID schema.SessionID) error {
	active, err := readActiveGenerationOnConn(conn, sessionID)
	if err != nil {
		return err
	}
	if active == nil {
		return nil
	}
	capture, found, err := readCapture(conn, ingest.SessionID(sessionID))
	if err != nil {
		return err
	}
	if !found || !PublishableWithOmissions(capture) {
		return latestAttemptLastGoodUnavailableError(sessionID)
	}
	return nil
}

// latestAttemptIncompleteError is the actionable refusal an ordinary full
// read gets on a session with a latest attempt. It names what happened,
// why the full read cannot answer, and how to proceed.
func latestAttemptIncompleteError(sessionID schema.SessionID) error {
	return fmt.Errorf("store: session %s holds an incomplete latest attempt beside its last-good generation; the full snapshot was not served because the newer capture is an incomplete preview; read the bounded preview or select the last-good explicitly with --last-good: %w", sessionID, indexformat.ErrLatestAttemptIncomplete)
}

// latestAttemptLastGoodUnavailableError is the refusal of an explicit last-good read
// whose active authority is itself only a preview. Nothing full remains to
// serve, so the request cannot be answered by falling back to any other read.
func latestAttemptLastGoodUnavailableError(sessionID schema.SessionID) error {
	return fmt.Errorf("store: session %s requested the last-good full read but its active authority is only a preview; no last-good full generation remains to serve; re-index the complete source or rebuild from a complete capture before requesting the last-good: %w", sessionID, indexformat.ErrLatestAttemptIncomplete)
}

// ReadFullContent resolves one immutable content address for the captured
// snapshot identity. It takes the shared session lock so cleanup cannot
// retire the generation while the bytes are read, and it NEVER reparses a
// mutable native source. A harmonized generation resolves from its entry
// rows (digest-verified); a file-backed one reads its immutable blobs.
func (s *Store) ReadFullContent(ctx context.Context, sessionID schema.SessionID, generationID string, record indexformat.ContentRecord) ([]byte, error) {
	if s.generationArtifacts == nil || s.sessionLocker == nil {
		return nil, fmt.Errorf("store: managed generation support is not configured; captured content cannot be resolved; open the store with WithGenerationArtifacts")
	}
	release, err := s.sessionLocker.LockShared(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = release()
	}()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection for managed content %s: %w", sessionID, err)
	}
	defer s.pool.Put(conn)
	_, harmonized, err := harmonizedActiveOnConn(conn, sessionID)
	if err != nil {
		return nil, err
	}
	if harmonized {
		s.blobReads.Add(1)
		return readHarmonizedContentOnConn(conn, sessionID, generationID, record)
	}
	s.blobReads.Add(1)
	return s.generationArtifacts.ReadBlob(ctx, sessionID, generationID, record)
}

// isHarmonizedSession peeks at the active generation row's location without
// holding the session lock. It answers the lock question only: the snapshot
// builder re-dispatches inside its own read transaction, so a conversion
// between the peek and the read cannot straddle representations (conversion
// moves file-backed to harmonized, never back). A peek failure takes the
// locked path, today's behavior, and surfaces there if it is real.
func isHarmonizedSession(ctx context.Context, s *Store, sessionID schema.SessionID) bool {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return false
	}
	defer s.pool.Put(conn)
	_, harmonized, err := harmonizedActiveOnConn(conn, sessionID)
	if err != nil {
		return false
	}
	return harmonized
}

func buildReadSnapshotOnConn(conn *sqlite.Conn, sessionID schema.SessionID) (indexformat.ReadSnapshot, error) {
	return buildReadSnapshotModeOnConn(conn, sessionID, true)
}

func buildReadSnapshotModeOnConn(conn *sqlite.Conn, sessionID schema.SessionID, authoritative bool) (indexformat.ReadSnapshot, error) {
	row, err := readSnapshotSessionRowOnConn(conn, sessionID)
	if err != nil {
		return indexformat.ReadSnapshot{}, err
	}
	active, err := readActiveGenerationOnConn(conn, sessionID)
	if err != nil {
		return indexformat.ReadSnapshot{}, err
	}
	if active == nil {
		return legacyReadSnapshot(row), nil
	}
	// The dispatch key is the active generation row's location: a row in the
	// harmonized catalog reads its bodies, a row elsewhere reads the
	// file-backed tables and blobs. The check runs inside the same read
	// transaction as every row below, so the snapshot cannot straddle a
	// conversion.
	harmonized := false
	if err := sqlitex.Execute(conn, `SELECT 1 FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), *active},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			harmonized = true
			return nil
		},
	}); err != nil {
		return indexformat.ReadSnapshot{}, fmt.Errorf("store: locate active generation %s for session %s: %w; no snapshot was built", *active, sessionID, err)
	}
	if harmonized {
		return harmonizedReadSnapshotModeOnConn(conn, sessionID, *active, authoritative)
	}
	return generationReadSnapshotOnConn(conn, sessionID, *active, row)
}

// sqlSnapshotSessionRow reads the legacy snapshot row's turn counts and tool
// count through the shared count expressions, so a snapshot never reports a
// count a list or transcript would disagree with.
var sqlSnapshotSessionRow = `SELECT s.model_harness, ` + LogicalParentSQL("s") + `, s.root_session_id, s.session_purpose, s.source_path, s.start_ms, s.end_ms,
 COALESCE(` + sqlSessionTurnCount + `, 0),
 COALESCE(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tool_call_count ELSE m.tool_calls END, 0),
 ` + sqlSessionConversationTurnCount + `
  FROM sessions s LEFT JOIN session_metrics m ON m.session_id = s.session_id
  LEFT JOIN session_captured_stats c ON c.session_id = s.session_id
  WHERE s.session_id = ?`

type snapshotSessionRow struct {
	sessionID     schema.SessionID
	harness       schema.Harness
	parentID      *schema.SessionID
	rootID        *schema.SessionID
	purpose       schema.SessionPurpose
	sourcePath    string
	startMs       int64
	endMs         int64
	turnCount     int
	toolCallCount int
	// conversationTurnCount is the stored conversation turn count.
	conversationTurnCount int64
}

func readSnapshotSessionRowOnConn(conn *sqlite.Conn, sessionID schema.SessionID) (snapshotSessionRow, error) {
	row := snapshotSessionRow{sessionID: sessionID}
	found := false
	if err := sqlitex.Execute(conn, sqlSnapshotSessionRow, &sqlitex.ExecOptions{
		Args: []any{string(sessionID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			if err := row.harness.UnmarshalText([]byte(stmt.ColumnText(0))); err != nil || !row.harness.IsKnown() {
				return fmt.Errorf("stored harness %q is not recognized; the snapshot cannot be attributed; restore valid session metadata", stmt.ColumnText(0))
			}
			if stmt.ColumnType(1) != sqlite.TypeNull {
				parent, err := schema.NewSessionID(stmt.ColumnText(1))
				if err != nil {
					return fmt.Errorf("stored parent identity is malformed; the snapshot cannot be built: %w", err)
				}
				row.parentID = &parent
			}
			if stmt.ColumnType(2) != sqlite.TypeNull {
				root, err := schema.NewSessionID(stmt.ColumnText(2))
				if err != nil {
					return fmt.Errorf("stored root identity is malformed; the snapshot cannot be built: %w", err)
				}
				row.rootID = &root
			}
			if stmt.ColumnType(3) != sqlite.TypeNull {
				purpose, err := schema.NewSessionPurpose(stmt.ColumnText(3))
				if err != nil {
					return fmt.Errorf("stored session purpose is not recognized; the snapshot cannot be built: %w", err)
				}
				row.purpose = purpose
			}
			row.sourcePath = stmt.ColumnText(4)
			row.startMs = stmt.ColumnInt64(5)
			row.endMs = stmt.ColumnInt64(6)
			row.turnCount = stmt.ColumnInt(7)
			row.toolCallCount = stmt.ColumnInt(8)
			row.conversationTurnCount = stmt.ColumnInt64(9)
			return nil
		},
	}); err != nil {
		return snapshotSessionRow{}, fmt.Errorf("store: read session %s for its snapshot: %w; no read was authorized", sessionID, err)
	}
	if !found {
		return snapshotSessionRow{}, fmt.Errorf("%w: session %s has no metadata row; import the session before reading its snapshot", indexformat.ErrSnapshotNotFound, sessionID)
	}
	return row, nil
}

// legacyReadSnapshot builds the unchanged V1 read: no managed generation, the
// stored transcript named by LegacySource, and empty generation partitions so
// the caller uses the legacy overlay callback.
func legacyReadSnapshot(row snapshotSessionRow) indexformat.ReadSnapshot {
	conversationTurnCount := row.conversationTurnCount
	session := schema.SessionDetailPayload{
		ID:                    string(row.sessionID),
		Harness:               row.harness,
		StartTime:             time.UnixMilli(row.startMs),
		EndTime:               time.UnixMilli(row.endMs),
		TurnCount:             row.turnCount,
		ConversationTurnCount: &conversationTurnCount,
		ToolCallCount:         row.toolCallCount,
		ParentSessionID:       row.parentID,
		RootSessionID:         row.rootID,
		Purpose:               row.purpose,
		WorkingDirectory:      "",
	}
	metadata := schema.UnifiedMetadata{
		SchemaVersion: 1,
		SessionID:     row.sessionID,
		ModelHarness:  row.harness,
		Stats:         schema.SessionStats{TurnCount: row.turnCount, ConversationTurnCount: &conversationTurnCount},
		RootSessionID: row.rootID,
		Purpose:       row.purpose,
	}
	return indexformat.ReadSnapshot{
		Session:      session,
		Metadata:     metadata,
		IndexVersion: 1,
		LegacySource: indexformat.LegacySource{Harness: row.harness, Path: row.sourcePath},
	}
}

func generationReadSnapshotOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string, row snapshotSessionRow) (indexformat.ReadSnapshot, error) {
	var metadata schema.UnifiedMetadata
	var completeness string
	var titleRefsJSON string
	found := false
	if err := sqlitex.Execute(conn, `SELECT metadata_json, title_refs_json, completeness FROM session_projection_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			if err := json.Unmarshal([]byte(stmt.ColumnText(0)), &metadata); err != nil {
				return fmt.Errorf("decode generation metadata: %w", err)
			}
			titleRefsJSON = stmt.ColumnText(1)
			completeness = stmt.ColumnText(2)
			return nil
		},
	}); err != nil {
		return indexformat.ReadSnapshot{}, fmt.Errorf("store: read generation %s for session %s: %w; the snapshot cannot be built", generationID, sessionID, err)
	}
	if !found {
		return indexformat.ReadSnapshot{}, fmt.Errorf("store: session %s points at generation %s but no generation row exists; restore the committed generation before reading", sessionID, generationID)
	}
	completenessValue, err := indexformat.NewGenerationCompleteness(completeness)
	if err != nil {
		return indexformat.ReadSnapshot{}, err
	}
	// Native sessions read their wire stats from the captured stats row, not
	// the capture-time document: resume and derived updates land there. A
	// session without a stats row keeps its document stats; that row should
	// always exist past the backfill.
	if captured, statsErr := readCapturedStatsOnConn(conn, sessionID); statsErr == nil {
		metadata.Stats = capturedStatsToWire(captured)
	} else if !errors.Is(statsErr, ErrNoCapturedStats) {
		return indexformat.ReadSnapshot{}, statsErr
	}
	var titleRefs []schema.SourceEntryRef
	if err := json.Unmarshal([]byte(titleRefsJSON), &titleRefs); err != nil {
		return indexformat.ReadSnapshot{}, fmt.Errorf("store: decode title refs for generation %s of session %s: %w", generationID, sessionID, err)
	}
	partitions, err := readGenerationPartitionsOnConn(conn, sessionID, generationID)
	if err != nil {
		return indexformat.ReadSnapshot{}, err
	}
	content, err := readGenerationContentOnConn(conn, sessionID, generationID)
	if err != nil {
		return indexformat.ReadSnapshot{}, err
	}
	// The snapshot content map is the DISPLAY map: every record must belong to
	// an emitted main or earlier entry, so the snapshot stays self-contained. A
	// generation can also retain immutable content for captured context segments
	// it never emits; those rows stay in session_projection_content and their
	// blobs stay on disk, so inherited evidence survives reopen without entering
	// the display map.
	content = emittedContentRecords(partitions.main, partitions.earlier, content)
	// The snapshot is candidate-derived: timestamps and tool counts come from
	// the committed generation metadata, and the logical parent comes from
	// durable relationship evidence, never from the availability cache. This
	// keeps the snapshot and ordinary store reads in agreement without a prior
	// metadata upsert.
	session := schema.SessionDetailPayload{
		ID:                    string(sessionID),
		Harness:               metadata.ModelHarness,
		StartTime:             time.UnixMilli(metadata.Timestamp.Start),
		EndTime:               time.UnixMilli(metadata.Timestamp.End),
		TurnCount:             metadata.Stats.TurnCount,
		ConversationTurnCount: metadata.Stats.ConversationTurnCount,
		InputSubmissionCount:  metadata.Stats.InputSubmissionCount,
		ToolCallCount:         metadata.Stats.ToolCallCount,
		ParentSessionID:       snapshotLogicalParent(metadata),
		RootSessionID:         metadata.RootSessionID,
		Purpose:               metadata.Purpose,
		Relationships:         metadata.Relationships,
	}
	snapshot := indexformat.ReadSnapshot{
		Session:      session,
		Metadata:     metadata,
		TitleRefs:    titleRefs,
		GenerationID: generationID,
		Completeness: completenessValue,
		IndexVersion: 2,
		Main:         partitions.main,
		Earlier:      partitions.earlier,
		Content:      content,
	}
	return snapshot, nil
}

type generationPartitions struct {
	main    indexformat.Partition
	earlier []indexformat.EarlierPartition
}

func readGenerationPartitionsOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string) (generationPartitions, error) {
	sections := []struct {
		partitionID int
		state       string
	}{}
	if err := sqlitex.Execute(conn, `SELECT partition_id, COALESCE(earlier_state, '') FROM session_projection_sections WHERE session_id = ? AND generation_id = ? ORDER BY partition_id`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			sections = append(sections, struct {
				partitionID int
				state       string
			}{stmt.ColumnInt(0), stmt.ColumnText(1)})
			return nil
		},
	}); err != nil {
		return generationPartitions{}, fmt.Errorf("store: read generation partitions for session %s generation %s: %w", sessionID, generationID, err)
	}
	entries, err := readGenerationEntriesOnConn(conn, sessionID, generationID)
	if err != nil {
		return generationPartitions{}, err
	}
	partitions := generationPartitions{}
	for _, section := range sections {
		// Native metadata lives in the structured child rows for both
		// representations: the reshape backfilled every file-backed
		// generation, and new rows are written structured.
		native, err := harmonizedNativeMetadataOnConn(conn, sessionID, generationID, section.partitionID)
		if err != nil {
			return generationPartitions{}, fmt.Errorf("store: read native metadata for partition %d: %w", section.partitionID, err)
		}
		partition := indexformat.Partition{Entries: entries[section.partitionID], NativeMetadata: native}
		if section.partitionID == 0 {
			partitions.main = partition
			continue
		}
		state, err := schema.NewEarlierHistoryState(section.state)
		if err != nil {
			return generationPartitions{}, fmt.Errorf("store: earlier partition %d of generation %s carries an unknown state: %w", section.partitionID, generationID, err)
		}
		partitions.earlier = append(partitions.earlier, indexformat.EarlierPartition{State: state, Content: partition})
	}
	return partitions, nil
}

func readGenerationEntriesOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string) (map[int][]schema.SessionEntry, error) {
	entries := map[int][]schema.SessionEntry{}
	if err := sqlitex.Execute(conn, `SELECT partition_id, entry_json FROM session_projection_entries WHERE session_id = ? AND generation_id = ? ORDER BY partition_id, entry_index`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			partitionID := stmt.ColumnInt(0)
			var entry schema.SessionEntry
			if err := json.Unmarshal([]byte(stmt.ColumnText(1)), &entry); err != nil {
				return fmt.Errorf("decode entry of partition %d: %w", partitionID, err)
			}
			entries[partitionID] = append(entries[partitionID], entry)
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: read generation entries for session %s generation %s: %w", sessionID, generationID, err)
	}
	return entries, nil
}

func readGenerationContentOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generationID string) ([]indexformat.ContentRecord, error) {
	var records []indexformat.ContentRecord
	if err := sqlitex.Execute(conn, `SELECT source_entry_ref, relative_blob, byte_length, integrity_digest FROM session_projection_content WHERE session_id = ? AND generation_id = ? ORDER BY source_entry_ref`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			ref, err := schema.NewSourceEntryRef(stmt.ColumnText(0))
			if err != nil {
				return fmt.Errorf("decode content ref: %w", err)
			}
			records = append(records, indexformat.ContentRecord{
				Ref:          ref,
				RelativeBlob: stmt.ColumnText(1),
				ByteLength:   stmt.ColumnInt64(2),
				Digest:       stmt.ColumnText(3),
			})
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: read generation content for session %s generation %s: %w", sessionID, generationID, err)
	}
	return records, nil
}

// emittedContentRecords keeps only the content records whose refs an emitted
// main or earlier entry owns. It reconciles a stored generation, which retains
// content for captured context segments, with the read snapshot, whose content
// map must stay self-contained. The latest-attempt generation rows and immutable
// blobs are untouched.
func emittedContentRecords(main indexformat.Partition, earlier []indexformat.EarlierPartition, content []indexformat.ContentRecord) []indexformat.ContentRecord {
	emitted := make(map[schema.SourceEntryRef]struct{}, len(main.Entries))
	for i := range main.Entries {
		if ref := main.Entries[i].SourceEntryRef; ref != "" {
			emitted[ref] = struct{}{}
		}
	}
	for i := range earlier {
		entries := earlier[i].Content.Entries
		for j := range entries {
			if ref := entries[j].SourceEntryRef; ref != "" {
				emitted[ref] = struct{}{}
			}
		}
	}
	display := make([]indexformat.ContentRecord, 0, len(content))
	for _, record := range content {
		if _, ok := emitted[record.Ref]; ok {
			display = append(display, record)
		}
	}
	return display
}

// snapshotLogicalParent derives the snapshot's logical parent from durable
// relationship evidence, never from the availability cache. It is the
// in-memory spelling of the parent-answer rule (startedByTarget) with the
// legacy ParentUUID fallback: a known or retained started_by target is the
// logical parent, otherwise the generation's own ParentUUID carries it.
func snapshotLogicalParent(metadata schema.UnifiedMetadata) *schema.SessionID {
	if target := startedByTarget(metadata.Relationships); target != nil {
		return target
	}
	return metadata.ParentUUID
}
