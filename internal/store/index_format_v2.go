package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

type generationIndexFormat struct{}

var _ IndexFormat = generationIndexFormat{}

// V2IndexFormat returns the concrete managed-generation index-format handler. A
// store that installs or reads managed generations must register it with
// WithIndexFormats; without it, activation and generation snapshots fail closed
// instead of pretending an unknown representation is an empty transcript.
func V2IndexFormat() IndexFormat { return generationIndexFormat{} }

// Version reports the concrete managed-generation format version.
func (generationIndexFormat) Version() int { return 2 }

// Validate refuses any result that is not a fully validated indexformat.V2, so a
// half-built generation can never reach the database.
func (generationIndexFormat) Validate(result indexformat.Result) error {
	value, ok := result.(indexformat.V2)
	if !ok {
		return fmt.Errorf("index format 2 requires an indexformat.V2 result, got %T; no generation was activated; use the matching concrete indexer result", result)
	}
	if err := value.Validate(); err != nil {
		return fmt.Errorf("index format 2 rejected the managed generation before activation: %w", err)
	}
	return nil
}

// Write installs one harmonized generation in the caller's transaction
// (design §4.1 C1–C6, minus the lock, the batching, and the C4 stamps the
// common writer owns). The generation's objects are already staged — the
// foreign keys prove it, so an unstaged candidate refuses here instead of
// writing partial rows. It enforces the completeness transition
// transactionally over both catalog tables: an incomplete_new candidate is
// refused when a complete generation already exists for the session, so a
// last-good complete generation is never replaced by an incomplete capture.
// Then it inserts the catalog row with its flattened metadata, the
// stats-excluded capture anchor, the activation binding, and the prior
// evidence, plus every child, mapping, descriptor, alias, section, segment,
// and evidence row; points the session at the new generation; merges the
// captured stats with the mirror in the same transaction; and remaps the
// carried annotations against the new main entries. A generation identifier
// that already names a harmonized row commits only when the stored binding
// matches (AlreadyCommitted); any other reuse refuses, as does an
// identifier present in the file-backed table, which only the migration
// moves.
func (generationIndexFormat) Write(ctx context.Context, conn *sqlite.Conn, sessionID schema.SessionID, result indexformat.Result) (entries []schema.SessionEntry, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	value, ok := asV2Value(result)
	if !ok {
		return nil, generationIndexFormat{}.Validate(result)
	}
	generation := value.Generation
	if generation.Metadata.SessionID != sessionID {
		return nil, fmt.Errorf("store: managed generation for session %s names session %s; no generation was activated; build the generation for its own captured metadata", sessionID, generation.Metadata.SessionID)
	}
	if generation.Completeness == indexformat.GenerationCompletenessIncompleteNew {
		if err := refuseIncompleteWhenCompleteExists(conn, sessionID, generation.ID); err != nil {
			return nil, err
		}
	}
	prepared, err := prepareHarmonizedCandidate(sessionID, generation, nil)
	if err != nil {
		return nil, err
	}
	if err := refuseReusedGenerationIdentity(conn, sessionID, generation.ID, prepared.binding); err != nil {
		return nil, err
	}
	previous, err := readActiveGenerationOnConn(conn, sessionID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	if err := insertHarmonizedGenerationOnConn(conn, prepared, value.PriorEvidence, now, &now); err != nil {
		return nil, err
	}
	var previousHarmonized *string
	if previous != nil {
		if generationIsHarmonized(conn, sessionID, *previous) {
			previousHarmonized = previous
		}
	}
	if err := pointSessionAtGenerationOnConn(conn, sessionID, generation); err != nil {
		return nil, err
	}
	if err := remapHarmonizedAnnotations(conn, sessionID, generation.Main.Entries, previousHarmonized, nil); err != nil {
		return nil, err
	}
	return generation.Main.Entries, nil
}

// Delete removes every generation-scoped row for a session when the
// session's representation is replaced by a different format. It sets the
// sweep flag before removing anything, so a crash leaves the leftovers
// flagged for the per-session sweep; it removes no objects itself — the
// unreferenced entry rows and blobs go through the verified sweep (§4.5).
// The table list is the shared reclaim inventory (reclaimTableNames): the
// same closed set the reclaim and the sweep delete per generation, so the
// two hand-maintained lists stay in step by construction.
func (generationIndexFormat) Delete(ctx context.Context, conn *sqlite.Conn, sessionID schema.SessionID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET content_sweep_pending = 1 WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{string(sessionID)}}); err != nil {
		return fmt.Errorf("store: flag session %s for sweep before representation replacement: %w; the prior representation is preserved", sessionID, err)
	}
	for _, table := range reclaimTableNames {
		if err := sqlitex.ExecuteTransient(conn, `DELETE FROM `+table+` WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{string(sessionID)}}); err != nil {
			return fmt.Errorf("store: clear managed generations for session %s before representation replacement: %w; the transaction was refused and the prior representation is preserved", sessionID, err)
		}
	}
	if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET active_generation_id = NULL, `+clearLatestAttemptPointer+` WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{string(sessionID)}}); err != nil {
		return fmt.Errorf("store: clear the active generation for session %s before representation replacement: %w; the transaction was refused and the prior representation is preserved", sessionID, err)
	}
	return nil
}

// generationIsHarmonized reports whether the named generation of the
// session lives in the harmonized catalog (as opposed to the file-backed
// one Release N still reads).
func generationIsHarmonized(conn *sqlite.Conn, sessionID schema.SessionID, generationID string) bool {
	harmonized := false
	_ = sqlitex.ExecuteTransient(conn, `SELECT 1 FROM session_generations WHERE session_id = ? AND generation_id = ? LIMIT 1`, &sqlitex.ExecOptions{
		Args:       []any{string(sessionID), generationID},
		ResultFunc: func(*sqlite.Stmt) error { harmonized = true; return nil },
	})
	return harmonized
}

// refuseReusedGenerationIdentity enforces the immutable identity (design
// §4.1): a generation identifier that already has a harmonized row commits
// only if the stored candidate digest equals the candidate's (the retry is
// idempotent); any other reuse refuses, because immutable identifiers
// cannot name two candidates. An identifier present in the file-backed
// table is always refused, because only the migration moves it.
// candidate_digest is NOT NULL, so a binding is never unknown.
func refuseReusedGenerationIdentity(conn *sqlite.Conn, sessionID schema.SessionID, generationID, binding string) error {
	stored := ""
	found := false
	if err := sqlitex.ExecuteTransient(conn, `SELECT candidate_digest FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			stored = stmt.ColumnText(0)
			return nil
		},
	}); err != nil {
		return fmt.Errorf("store: check generation identity for session %s: %w; no generation was activated", sessionID, err)
	}
	if found {
		if stored != binding {
			return fmt.Errorf("store: refuse to activate generation %s for session %s: the identifier is already installed with a different candidate binding; immutable identifiers cannot be reused; the installed generation is unchanged", generationID, sessionID)
		}
		return nil
	}
	fileBacked := false
	if err := sqlitex.ExecuteTransient(conn, `SELECT 1 FROM session_projection_generations WHERE session_id = ? AND generation_id = ? LIMIT 1`, &sqlitex.ExecOptions{
		Args:       []any{string(sessionID), generationID},
		ResultFunc: func(*sqlite.Stmt) error { fileBacked = true; return nil },
	}); err != nil {
		return fmt.Errorf("store: check the file-backed catalog for session %s: %w; no generation was activated", sessionID, err)
	}
	if fileBacked {
		return fmt.Errorf("store: refuse to activate generation %s for session %s: the identifier is installed in the file-backed catalog, which only the migration moves; the installed generation is unchanged", generationID, sessionID)
	}
	return nil
}

// bindNullableInt64Value binds a nullable *int64 parameter. A nil bound value
// stays NULL, matching the value sqlitex.ExecuteTransient wrote before the
// statements were reused.
func bindNullableInt64Value(stmt *sqlite.Stmt, param int, value *int64) {
	if value == nil {
		stmt.BindNull(param)
		return
	}
	stmt.BindInt64(param, *value)
}

func pointSessionAtGenerationOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generation indexformat.Generation) error {
	return pointSessionOnConn(conn, sessionID, generation, true)
}

// pointSessionAtReferenceOnConn points the session at a generation that reads
// another generation's parsed rows. The display title derives from the parsed
// rows, which did not change, so the stored title stays; generation carries
// only its identity and metadata.
func pointSessionAtReferenceOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generation indexformat.Generation) error {
	return pointSessionOnConn(conn, sessionID, generation, false)
}

// pointSessionOnConn moves the active pointer and writes the session's mirror
// columns. deriveTitle writes the title derived from the generation's title
// refs and main entries; otherwise the stored title stays.
func pointSessionOnConn(conn *sqlite.Conn, sessionID schema.SessionID, generation indexformat.Generation, deriveTitle bool) error {
	var root any
	if generation.Metadata.RootSessionID != nil {
		root = string(*generation.Metadata.RootSessionID)
	}
	var purpose any
	if generation.Metadata.Purpose != "" {
		purpose = string(generation.Metadata.Purpose)
	}
	var inputCount any
	if generation.Metadata.Stats.InputSubmissionCount != nil {
		inputCount = *generation.Metadata.Stats.InputSubmissionCount
	}
	var adapter any
	if generation.Metadata.AdapterVersion != nil {
		if *generation.Metadata.AdapterVersion <= 0 {
			return fmt.Errorf("store: managed generation %s for session %s carries non-positive adapter revision; no generation was activated; omit unknown provenance instead", generation.ID, sessionID)
		}
		adapter = *generation.Metadata.AdapterVersion
	}
	// The logical parent is durable relationship evidence, not the
	// availability cache. sessions.parent_id is the FK-safe cache: the durable
	// started_by target when it names a stored session, else NULL so an
	// admitted child survives an absent, unselected or cyclic parent. The
	// value computation is the shared one (startedByTarget + DesiredParentCacheID)
	// and the FK-existence check is its availability input, so activation and
	// the standalone cache writer cannot disagree about the same edge.
	//
	// The write is three-way (hasRelationshipAuthority, shared with the V1
	// writer's parentAuthoritative in writer.go so the two writers cannot
	// drift):
	//
	//   - The generation carries ANY relationship: the write is authoritative.
	//     parent_id becomes the durable started_by target when it names a
	//     stored session, else NULL, so an admitted child survives an absent,
	//     unselected or cyclic parent, and explicit_none, unknown, conflicting
	//     and context_from-only evidence clear the cache exactly as the V1
	//     writer clears it. The same UPDATE resets origin_version to 0: a
	//     parent link may be repaired after insert (this authoritative
	//     activation write, the reconcile heal, the bounded invalidation), and
	//     every repair re-queues the row so the next resolve pass re-judges it
	//     against its current parent. A named target also sets
	//     parentLinkedOrigin, whether or not that parent is stored, because the
	//     resolve pass reads the same evidence.
	//   - The generation carries no relationships at all: the write has no
	//     parent evidence, so parent_id and origin_version are both omitted and
	//     keep their stored values. A generation that predates relationship
	//     emission must not clear a healed cache or the verdict judged on it.
	logicalParent := startedByTarget(generation.Metadata.Relationships)
	authoritative := hasRelationshipAuthority(generation.Metadata.Relationships)
	var parent any
	if authoritative && logicalParent != nil {
		exists := false
		if err := sqlitex.ExecuteTransient(conn, `SELECT 1 FROM sessions WHERE session_id = ? LIMIT 1`, &sqlitex.ExecOptions{
			Args:       []any{string(*logicalParent)},
			ResultFunc: func(*sqlite.Stmt) error { exists = true; return nil },
		}); err != nil {
			return fmt.Errorf("store: resolve logical parent for session %s generation %s: %w; no generation was activated", sessionID, generation.ID, err)
		}
		if cache := DesiredParentCacheID(sessionID, logicalParent, exists); cache != nil {
			parent = string(*cache)
		}
	}
	// The pointing UPDATE names session facts the row-version trigger watches
	// (parent_id, model_harness, start_ms, end_ms), so the trigger clears the
	// recorded publication provenance. Read it first and re-state it right
	// after the UPDATE: pointing a session at a generation is not a new
	// capture, so it must not itself invalidate the session's recorded capture
	// agreement. The capture revision is deliberately NOT re-stated here; the
	// index writer's success stamp remains its only evidence.
	var provenance string
	if err := sqlitex.ExecuteTransient(conn, `SELECT cwd_provenance_kind FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(sessionID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			provenance = stmt.ColumnText(0)
			return nil
		},
	}); err != nil {
		return fmt.Errorf("store: read recorded publication provenance before pointing session %s at generation %s: %w; no generation was activated; restore database access and retry activation", sessionID, generation.ID, err)
	}
	incompleteClear := ""
	if generation.Completeness == indexformat.GenerationCompletenessComplete {
		incompleteClear = ", incomplete_artifact_hash = NULL, incomplete_indexer_version = NULL"
	}
	pointSQL := `UPDATE sessions SET active_generation_id = ?, root_session_id = ?, session_purpose = ?, input_submission_count = ?, adapter_version = ?, start_ms = ?, end_ms = ?, model_harness = ?, ` + clearLatestAttemptPointer + incompleteClear + ` WHERE session_id = ?`
	pointArgs := []any{generation.ID, root, purpose, inputCount, adapter, generation.Metadata.Timestamp.Start, generation.Metadata.Timestamp.End, string(generation.Metadata.ModelHarness), string(sessionID)}
	if authoritative {
		pointSQL = `UPDATE sessions SET active_generation_id = ?, root_session_id = ?, session_purpose = ?, input_submission_count = ?, adapter_version = ?, start_ms = ?, end_ms = ?, model_harness = ?, parent_id = ?, session_origin = COALESCE(?, session_origin), origin_version = 0, ` + clearLatestAttemptPointer + incompleteClear + ` WHERE session_id = ?`
		var origin any
		if logicalParent != nil {
			origin = parentLinkedOrigin.String()
		}
		pointArgs = []any{generation.ID, root, purpose, inputCount, adapter, generation.Metadata.Timestamp.Start, generation.Metadata.Timestamp.End, string(generation.Metadata.ModelHarness), parent, origin, string(sessionID)}
	}
	if err := sqlitex.ExecuteTransient(conn, pointSQL, &sqlitex.ExecOptions{Args: pointArgs}); err != nil {
		return fmt.Errorf("store: point session %s at generation %s: %w; no generation was activated", sessionID, generation.ID, err)
	}
	if provenance != "" {
		if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET cwd_provenance_kind = ? WHERE session_id = ?`, &sqlitex.ExecOptions{
			Args: []any{provenance, string(sessionID)},
		}); err != nil {
			return fmt.Errorf("store: retain recorded publication provenance after pointing session %s at generation %s: %w; the activation transaction rolled back and the prior generation is visible; repair database access and retry activation", sessionID, generation.ID, err)
		}
	}
	// session_metrics.turn_count and tool_calls are derived mirrors of
	// Metadata.Stats, never a second authority. The title is derived from the
	// generation's TitleRefs so ordinary list reads agree with the snapshot
	// without a separate metadata upsert. INSERT ... ON CONFLICT keeps a
	// session without a metrics row valid.
	metricsSQL := `INSERT INTO session_metrics (session_id, turn_count, tool_calls, title) VALUES (?, ?, ?, ?) ON CONFLICT(session_id) DO UPDATE SET turn_count = excluded.turn_count, tool_calls = excluded.tool_calls, title = excluded.title`
	var titleValue any
	if deriveTitle {
		if title := deriveGenerationTitle(generation); title != "" {
			titleValue = title
		}
	} else {
		metricsSQL = `INSERT INTO session_metrics (session_id, turn_count, tool_calls) VALUES (?, ?, ?) ON CONFLICT(session_id) DO UPDATE SET turn_count = excluded.turn_count, tool_calls = excluded.tool_calls`
	}
	args := []any{string(sessionID), generation.Metadata.Stats.TurnCount, generation.Metadata.Stats.ToolCallCount}
	if deriveTitle {
		args = append(args, titleValue)
	}
	if err := sqlitex.ExecuteTransient(conn, metricsSQL, &sqlitex.ExecOptions{Args: args}); err != nil {
		return fmt.Errorf("store: derive turn_count mirror for session %s generation %s: %w; no generation was activated", sessionID, generation.ID, err)
	}
	return nil
}

// refuseIncompleteWhenCompleteExists implements the completeness transition:
// incomplete_new is the one first-discovery exception and is allowed only when
// no complete generation exists for the session, in either catalog. Retrying
// the same incomplete identifier is idempotent and allowed; replacing any
// other generation while a complete last-good exists is refused
// transactionally.
func refuseIncompleteWhenCompleteExists(conn *sqlite.Conn, sessionID schema.SessionID, candidateID string) error {
	completeID := ""
	collect := func(statement string) error {
		return sqlitex.ExecuteTransient(conn, statement, &sqlitex.ExecOptions{
			Args: []any{string(sessionID)},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				completeID = stmt.ColumnText(0)
				return nil
			},
		})
	}
	if err := collect(`SELECT generation_id FROM session_generations WHERE session_id = ? AND completeness = 'complete' LIMIT 1`); err != nil {
		return fmt.Errorf("store: check completeness transition for session %s: %w; no generation was activated", sessionID, err)
	}
	if completeID == "" {
		if err := collect(`SELECT generation_id FROM session_projection_generations WHERE session_id = ? AND completeness = 'complete' LIMIT 1`); err != nil {
			return fmt.Errorf("store: check completeness transition for session %s: %w; no generation was activated", sessionID, err)
		}
	}
	if completeID != "" && completeID != candidateID {
		return fmt.Errorf("store: refuse incomplete generation %s for session %s: a complete generation %s is the last-good read authority; incomplete_new is the first-discovery exception only and never replaces it", candidateID, sessionID, completeID)
	}
	return nil
}

// hasRelationshipAuthority reports whether a write's relationship evidence is
// authoritative for the stored parent cache: any relationship at all, including
// explicit_none, unknown, conflicting and context_from-only evidence, speaks
// about the session's parent, so the write sets or clears the cache instead of
// preserving it. It is the single predicate both parent-cache writers share:
// the V1 session writer (parentAuthoritative in writer.go, which adds its
// write-time-only scheduling and legacy ParentUUID disjuncts) and the V2
// activation write (pointSessionAtGenerationOnConn, which is deliberately
// relationships-only). Changing it changes both writers together.
func hasRelationshipAuthority(relationships []schema.SessionRelationship) bool {
	return len(relationships) > 0
}

// deriveGenerationTitle derives the display title from the generation's
// TitleRefs: the first ref whose main entry carries usable prose, reduced to
// its first non-empty line. It never invents a title when no ref yields one.
func deriveGenerationTitle(generation indexformat.Generation) string {
	if len(generation.TitleRefs) == 0 {
		return ""
	}
	byRef := make(map[schema.SourceEntryRef]schema.SessionEntry, len(generation.Main.Entries))
	for _, entry := range generation.Main.Entries {
		if entry.SourceEntryRef != "" {
			byRef[entry.SourceEntryRef] = entry
		}
	}
	for _, ref := range generation.TitleRefs {
		entry, ok := byRef[ref]
		if !ok {
			continue
		}
		var text string
		if entry.ContentPreview != nil && *entry.ContentPreview != "" {
			text = *entry.ContentPreview
		} else if entry.ToolInput != nil && *entry.ToolInput != "" {
			text = *entry.ToolInput
		} else if entry.ToolOutput != nil && *entry.ToolOutput != "" {
			text = *entry.ToolOutput
		}
		if title := firstTitleLine(ingest.StripLeadingSystemReminders(text)); title != "" {
			return title
		}
	}
	return ""
}

// firstTitleLine is the first non-empty line of a turn, at most 80 code
// points. A line over the cap is cut at a word where one is near the cap. A
// cut line, or a line the turn goes on past without finishing a sentence, ends
// in an ellipsis, so a list never shows a cut prompt as the whole request.
func firstTitleLine(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if runes := []rune(trimmed); len(runes) > 80 {
			cut := string(runes[:79])
			if space := strings.LastIndexByte(cut, ' '); space >= len(cut)-20 && space > 0 {
				cut = cut[:space]
			}
			return strings.TrimRight(cut, " :;,.") + "…"
		}
		if continues(lines[index+1:]) && !strings.ContainsAny(trimmed[len(trimmed)-1:], ".?!") {
			return strings.TrimRight(trimmed, ":;,") + "…"
		}
		return trimmed
	}
	return ""
}

// continues reports whether any of the remaining lines carries text.
func continues(rest []string) bool {
	for _, line := range rest {
		if strings.TrimSpace(line) != "" {
			return true
		}
	}
	return false
}
