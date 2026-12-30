package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/schema"
)

// progressiveTranscriptStore is the store surface needed by v=2 positioned
// timeline reads, zero-blob page-1 outlines, and paged child-session summaries.
type progressiveTranscriptStore interface {
	ReadSessionDetailHeader(context.Context, ingest.SessionID) (*schema.SessionDetailHeaderPayload, error)
	ReadFirstPageTurnOutlines(context.Context, ingest.SessionID, int) (schema.TranscriptPageOutline, error)
	ReadPartitionCutMetadata(context.Context, ingest.SessionID, *int) (store.PartitionCutMetadata, error)
	ReadSessionRepresentation(context.Context, ingest.SessionID) (string, string, error)
	ReadSessionPartitionEntries(context.Context, ingest.SessionID, int, int, int) ([]schema.SessionEntry, error)
	ReadSegmentSubagentStubs(context.Context, ingest.SessionID, []store.PartitionCutRow) (map[int][]schema.TurnOutlineSubagentStub, error)
	ListChildSessionsPage(context.Context, ingest.SessionID, int, int) (schema.ChildSessionPage, error)
}

var _ progressiveTranscriptStore = (*store.Store)(nil)

// progressiveStore is the store the v=2 reads come from. With the sessions
// section mocked, a stored-session reader that is a progressive store (the
// mock transcript store) serves them, so the v1 and v=2 reads of a mock
// session come from one store; the analytics store does not hold the mock
// sessions. In every other mode the analytics store serves them, whatever
// segment reader the server was given.
func (s *Server) progressiveStore() progressiveTranscriptStore {
	if s.segments != nil && s.sessionsMocked() {
		if ps, ok := s.segments.reader.(progressiveTranscriptStore); ok {
			return ps
		}
	}
	if s.cfg.Store != nil {
		return s.cfg.Store
	}
	return nil
}

// sessionsMocked reports whether the server's provider serves the sessions
// section from the mock store.
func (s *Server) sessionsMocked() bool {
	progressive, ok := s.cfg.Provider.(*ProgressiveProvider)
	return ok && progressive.Mocked(defaults.MockSections.Sessions)
}

// transcriptProtocolVersion parses the optional ?v= selector.
// Omitted or v=1 returns (1, true). v=2 returns (2, true). Any other value
// writes 400 Bad Request and returns (0, false).
func transcriptProtocolVersion(w http.ResponseWriter, r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("v")
	if raw == "" {
		return 1, true
	}
	parsed, err := strconv.Atoi(raw)
	if err == nil && (parsed == 1 || parsed == 2) {
		return parsed, true
	}
	writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the transcript protocol selector v=%q is not supported; no transcript read was served; omit v or send v=1 or v=2", raw))
	return 0, false
}

// parsePositionedPartition parses ?partition= and ?section= for v=2 reads.
func parsePositionedPartition(w http.ResponseWriter, r *http.Request) (schema.TranscriptSegmentPartition, bool) {
	q := r.URL.Query()
	rawPart := q.Get("partition")
	rawSection := q.Get("section")
	if rawPart == "" || rawPart == string(schema.TranscriptPartitionMain) {
		if rawSection != "" {
			writeJSONError(w, http.StatusBadRequest, "section is only allowed for partition=history; no positioned read was served; omit section for partition=main")
			return schema.TranscriptSegmentPartition{}, false
		}
		return schema.TranscriptSegmentPartition{Kind: schema.TranscriptPartitionMain}, true
	}
	if rawPart != string(schema.TranscriptPartitionHistory) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("partition %q is outside the closed partition set (main, history); no positioned read was served; use partition=main or partition=history", rawPart))
		return schema.TranscriptSegmentPartition{}, false
	}
	if rawSection == "" {
		writeJSONError(w, http.StatusBadRequest, "partition=history requires a nonnegative section index; no positioned read was served; send section=0 or a section index from directory.history")
		return schema.TranscriptSegmentPartition{}, false
	}
	sec, err := strconv.Atoi(rawSection)
	if err != nil || sec < 0 {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("section %q is not a nonnegative integer; no positioned read was served; send a valid section index from directory.history", rawSection))
		return schema.TranscriptSegmentPartition{}, false
	}
	return schema.TranscriptSegmentPartition{Kind: schema.TranscriptPartitionHistory, SectionIndex: &sec}, true
}

func checkSessionRepresentation(w http.ResponseWriter, r *http.Request, actual string) bool {
	requested := r.URL.Query().Get("representation")
	if requested == "" || requested == actual {
		return true
	}
	writeJSONError(w, http.StatusConflict, fmt.Sprintf("the transcript read requested representation %q but the session is now at %q; no stale rows were served; reload the session directory and retry", requested, actual))
	return false
}

func cutPositionedPartition(rows []store.PartitionCutRow, budget int) ([]schema.PositionedSegmentRef, int) {
	if len(rows) == 0 {
		return []schema.PositionedSegmentRef{}, 0
	}
	if budget <= 0 {
		budget = defaults.TranscriptSegmentBudgetBytes
	}
	refs := make([]schema.PositionedSegmentRef, 0, 16)
	var current *schema.PositionedSegmentRef
	convTurns := 0
	for i := range rows {
		row := rows[i]
		size := row.ByteLength
		if current != nil && current.ByteLength+size > budget {
			refs = append(refs, *current)
			current = nil
		}
		recIdx := row.RecordedIndex
		if current == nil {
			first := recIdx
			last := recIdx
			current = &schema.PositionedSegmentRef{
				Index:               len(refs),
				SourceFirstPosition: row.Position,
				SourceLastPosition:  row.Position,
				FirstTurn:           &first,
				LastTurn:            &last,
				ConversationTurns:   &schema.ConversationTurnSpan{Before: convTurns},
			}
		} else {
			last := recIdx
			current.SourceLastPosition = row.Position
			current.LastTurn = &last
		}
		current.ByteLength += size
		if schema.IsConversationTurn(row.Role, row.EntryType, row.Depth) {
			current.ConversationTurns.Count++
			convTurns++
		}
	}
	if current != nil {
		refs = append(refs, *current)
	}
	return refs, convTurns
}

func countConversationTurns(rows []store.PartitionCutRow) int {
	count := 0
	for i := range rows {
		if schema.IsConversationTurn(rows[i].Role, rows[i].EntryType, rows[i].Depth) {
			count++
		}
	}
	return count
}

func selectPartitionRows(meta store.PartitionCutMetadata, part schema.TranscriptSegmentPartition) ([]store.PartitionCutRow, bool) {
	if part.Kind == schema.TranscriptPartitionMain {
		return meta.MainRows, true
	}
	if part.SectionIndex == nil || *part.SectionIndex < 0 || *part.SectionIndex >= len(meta.History) {
		return nil, false
	}
	return meta.History[*part.SectionIndex].Rows, true
}

func buildPositionedContext(meta store.PartitionCutMetadata, totalTurns, totalSegments, totalConv int) schema.TranscriptReadContext {
	sid := meta.SessionID
	var harness *string
	if meta.Harness != "" {
		h := string(meta.Harness)
		harness = &h
	}
	conv := totalConv
	return schema.TranscriptReadContext{
		ProtocolVersion:        schema.SegmentedReadAPIVersion,
		Transport:              schema.TranscriptReadTransport{Kind: schema.TranscriptReadTransportLocalSession, SessionID: &sid},
		Revision:               meta.Revision,
		Representation:         meta.Representation,
		Harness:                harness,
		Model:                  meta.Model,
		Validation:             meta.Validation,
		NativePresence:         meta.NativePresence,
		TotalTurns:             totalTurns,
		TotalSegments:          totalSegments,
		TotalConversationTurns: &conv,
		ContentHash:            meta.ContentHash,
	}
}

func writeProgressiveStoreError(w http.ResponseWriter, operation string, err error) {
	if errors.Is(err, store.ErrSessionNotFound) {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("%s failed because the requested session was not found in the local store; verify the session identifier and retry", operation))
		return
	}
	if errors.Is(err, store.ErrInvalidPage) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s failed because the requested page is outside valid bounds; send a valid one-based page and retry", operation))
		return
	}
	writeTranscriptReadError(w, operation, err)
}

type loadedPositionedPartition struct {
	ps   progressiveTranscriptStore
	meta store.PartitionCutMetadata
	part schema.TranscriptSegmentPartition
	rows []store.PartitionCutRow
}

func (s *Server) requireProgressiveStore(w http.ResponseWriter, unavailableMsg string) (progressiveTranscriptStore, bool) {
	ps := s.progressiveStore()
	if ps == nil {
		w.Header().Set("Retry-After", "1")
		writeJSONError(w, http.StatusServiceUnavailable, unavailableMsg)
		return nil, false
	}
	return ps, true
}

func (s *Server) prepareProgressiveSessionRequest(w http.ResponseWriter, r *http.Request, unavailableMsg string) (progressiveTranscriptStore, ingest.SessionID, bool) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	ps, ok := s.requireProgressiveStore(w, unavailableMsg)
	if !ok {
		return nil, "", false
	}
	id, ok := transcriptSessionID(w, r)
	if !ok {
		return nil, "", false
	}
	return ps, id, true
}

func (s *Server) loadPositionedPartition(w http.ResponseWriter, r *http.Request, id ingest.SessionID, linkedEntry *int, unavailableMsg, loadOp string) (loadedPositionedPartition, bool) {
	ps, ok := s.requireProgressiveStore(w, unavailableMsg)
	if !ok {
		return loadedPositionedPartition{}, false
	}
	part, ok := parsePositionedPartition(w, r)
	if !ok {
		return loadedPositionedPartition{}, false
	}
	meta, err := ps.ReadPartitionCutMetadata(r.Context(), id, linkedEntry)
	if err != nil {
		writeProgressiveStoreError(w, loadOp, err)
		return loadedPositionedPartition{}, false
	}
	if !checkSessionRepresentation(w, r, meta.Representation) {
		return loadedPositionedPartition{}, false
	}
	rows, found := selectPartitionRows(meta, part)
	if !found {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("session %s has no history section %d; read directory.history on partition=main to list available sections", id, *part.SectionIndex))
		return loadedPositionedPartition{}, false
	}
	return loadedPositionedPartition{ps: ps, meta: meta, part: part, rows: rows}, true
}

func (s *Server) handlePositionedSegments(w http.ResponseWriter, r *http.Request, id ingest.SessionID) {
	page := 1
	if raw := r.URL.Query().Get("page"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the transcript directory page %q is not a one-based integer; send ?page=1 or omit the parameter", raw))
			return
		}
		page = parsed
	}
	loaded, ok := s.loadPositionedPartition(
		w, r, id, nil,
		"the positioned transcript read is unavailable because this server started without a SQLite store; start peasant web against a store and retry",
		"load positioned transcript directory",
	)
	if !ok {
		return
	}

	refs, totalConv := cutPositionedPartition(loaded.rows, defaults.TranscriptSegmentBudgetBytes)
	dir := schema.PositionedDirectory{
		Context:      buildPositionedContext(loaded.meta, len(loaded.rows), len(refs), totalConv),
		Partition:    loaded.part,
		UsagePresent: schema.TranscriptUsageUnknown,
		Segments:     refs,
	}
	if loaded.part.Kind == schema.TranscriptPartitionMain && len(loaded.meta.History) > 0 {
		history := make([]schema.TranscriptHistorySection, len(loaded.meta.History))
		for i, sec := range loaded.meta.History {
			c := countConversationTurns(sec.Rows)
			history[i] = schema.TranscriptHistorySection{
				Index:                  sec.SectionIndex,
				State:                  string(sec.State),
				TotalTurns:             len(sec.Rows),
				TotalConversationTurns: &c,
				UsagePresent:           schema.TranscriptUsageUnknown,
			}
		}
		dir.History = history
	}
	if len(refs) > schema.MaxTranscriptDirectoryRefs {
		perPage := schema.MaxTranscriptDirectoryRefs
		clamped := clampPage(page, len(refs), perPage)
		start := (clamped - 1) * perPage
		end := min(start+perPage, len(refs))
		dir.Segments = refs[start:end]
		dir.DirectoryPage = &clamped
		dir.DirectoryPerPage = &perPage
	}
	if err := dir.Validate(); err != nil {
		writeTranscriptReadError(w, "validate positioned transcript directory", err)
		return
	}
	writeTranscriptJSON(w, dir)
}

func (s *Server) handlePositionedSegment(w http.ResponseWriter, r *http.Request, id ingest.SessionID) {
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the transcript segment index %q is not a nonnegative ordinal; use an index from the directory", r.PathValue("index")))
		return
	}
	loaded, ok := s.loadPositionedPartition(
		w, r, id, nil,
		"the positioned transcript segment read is unavailable because this server started without a SQLite store; start peasant web against a store and retry",
		"load positioned transcript segment metadata",
	)
	if !ok {
		return
	}
	ps, meta, part, rows := loaded.ps, loaded.meta, loaded.part, loaded.rows
	refs, totalConv := cutPositionedPartition(rows, defaults.TranscriptSegmentBudgetBytes)
	if index >= len(refs) {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("session %s has no positioned segment %d (totalSegments=%d); reload the directory and request an existing ordinal", id, index, len(refs)))
		return
	}
	ref := refs[index]
	segMetaRows := rows[ref.SourceFirstPosition : ref.SourceLastPosition+1]

	// Hydrate ONLY the entries for this segment's partition slice(s), opening
	// zero blobs outside this segment.
	type partSlice struct {
		partitionID int
		firstEntry  int
		lastEntry   int
		// declared holds the recorded index of every turn the segment serves
		// from this partition.
		declared map[int]bool
		// results holds the tool results stored outside their own turn's span.
		results []int
	}
	var slices []partSlice
	for _, mr := range segMetaRows {
		if len(slices) == 0 || slices[len(slices)-1].partitionID != mr.PartitionID {
			slices = append(slices, partSlice{
				partitionID: mr.PartitionID,
				firstEntry:  mr.FirstEntryIndex,
				lastEntry:   mr.LastEntryIndex,
				declared:    make(map[int]bool),
			})
		} else {
			last := &slices[len(slices)-1]
			if mr.FirstEntryIndex < last.firstEntry {
				last.firstEntry = mr.FirstEntryIndex
			}
			if mr.LastEntryIndex > last.lastEntry {
				last.lastEntry = mr.LastEntryIndex
			}
		}
		last := &slices[len(slices)-1]
		last.declared[mr.RecordedIndex] = true
		last.results = append(last.results, mr.ResultIndexes...)
	}

	var hydratedTurns []ingest.Turn
	for _, sl := range slices {
		entries, readErr := ps.ReadSessionPartitionEntries(r.Context(), id, sl.partitionID, sl.firstEntry, sl.lastEntry)
		if readErr != nil {
			writeProgressiveStoreError(w, "hydrate positioned transcript segment", readErr)
			return
		}
		for _, result := range sl.results {
			if result >= sl.firstEntry && result <= sl.lastEntry {
				continue // the span read has it
			}
			late, lateErr := ps.ReadSessionPartitionEntries(r.Context(), id, sl.partitionID, result, result)
			if lateErr != nil {
				writeProgressiveStoreError(w, "hydrate positioned transcript segment tool result", lateErr)
				return
			}
			entries = append(entries, late...)
		}
		var folded []ingest.Turn
		if s.segments != nil {
			folded, readErr = s.segments.foldEntries(r.Context(), id, entries)
			if readErr != nil {
				writeTranscriptReadError(w, "fold positioned transcript segment", readErr)
				return
			}
		} else {
			folded = ingest.EntriesToTurns(entries)
		}
		// A turn's entry span can contain another turn: a reply's thinking is
		// served on its own but is stored before the tool calls that fold into
		// the reply. When the cut falls between them the span read folds a turn
		// of the next segment too, so only the declared turns are kept.
		for _, turn := range folded {
			if sl.declared[turn.Index] {
				hydratedTurns = append(hydratedTurns, turn)
			}
		}
	}

	stubsByPos, stubErr := ps.ReadSegmentSubagentStubs(r.Context(), id, segMetaRows)
	if stubErr != nil {
		writeProgressiveStoreError(w, "resolve positioned transcript segment subagent stubs", stubErr)
		return
	}

	// Re-check session-scoped representation after hydration so unrelated
	// writes to other sessions never trigger 409, while a re-index of THIS
	// session returns 409 Conflict.
	currentRep, _, repErr := ps.ReadSessionRepresentation(r.Context(), id)
	if repErr != nil {
		writeProgressiveStoreError(w, "recheck session representation", repErr)
		return
	}
	if currentRep != meta.Representation {
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("session %s moved from representation %q to %q while hydrating segment %d; reload the directory and retry", id, meta.Representation, currentRep, index))
		return
	}

	// Index hydrated turns by (recordedIndex) in order and build served rows.
	bounded := transcript.SegmentTurnRows(hydratedTurns, transcript.DefaultServedDocumentBudget())
	if len(bounded) != len(segMetaRows) {
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("segment %d declared %d row(s) [%d..%d] but hydration produced %d row(s); reload the directory and retry", index, len(segMetaRows), ref.SourceFirstPosition, ref.SourceLastPosition, len(bounded)))
		return
	}

	segRows := make([]schema.TranscriptSegmentRow, len(segMetaRows))
	totalByteLength := 0
	for i, mr := range segMetaRows {
		turnBytes, mErr := json.Marshal(bounded[i].TurnDetail)
		if mErr != nil {
			writeTranscriptReadError(w, "encode positioned turn detail", mErr)
			return
		}
		servedTurn, stErr := schema.NewTranscriptServedTurn(turnBytes)
		if stErr != nil {
			writeTranscriptReadError(w, "construct served turn", stErr)
			return
		}
		recIdx := mr.RecordedIndex
		segRows[i] = schema.TranscriptSegmentRow{
			Position:           mr.Position,
			RecordedIndexState: schema.TranscriptRecordedIndexPresent,
			RecordedIndex:      &recIdx,
			DisplayNumber:      mr.DisplayNumber,
			ResumeBoundary:     mr.ResumeBoundary,
			SubagentStubs:      stubsByPos[mr.Position],
			Turn:               servedTurn,
		}
		totalByteLength += bounded[i].ByteLength
	}

	seg := schema.PositionedSegment{
		Context:    buildPositionedContext(meta, len(rows), len(refs), totalConv),
		Partition:  part,
		Index:      index,
		Rows:       segRows,
		ByteLength: totalByteLength,
		HasOlder:   index > 0,
		HasNewer:   index < len(refs)-1,
	}
	if err := schema.ValidatePositionedSegmentBoundaries(seg, ref); err != nil {
		writeTranscriptReadError(w, "validate positioned segment boundaries", err)
		return
	}
	encoded, err := schema.MarshalPositionedSegment(seg)
	if err != nil {
		writeTranscriptReadError(w, "marshal positioned segment", err)
		return
	}
	_, _ = w.Write(encoded)
}

// linkedRow returns the row that shows the linked entry, or nil when no row does.
// The store marks at most one such row in each part. A resumed session has an
// earlier part whose entries count from zero too, so one number can name an entry
// in both. A user turn with that number is taken as it always was. Otherwise the
// main part wins, because search results name its entries.
func linkedRow(rows []store.PartitionCutRow, entry int) *store.PartitionCutRow {
	var found *store.PartitionCutRow
	for i := range rows {
		row := &rows[i]
		if row.RecordedIndex == entry && row.Role == schema.RoleUser {
			return row
		}
		if row.ShowsLinked && (found == nil || row.PartitionID == 0) {
			found = row
		}
	}
	return found
}

func (s *Server) handlePositionedWindow(w http.ResponseWriter, r *http.Request, id ingest.SessionID) {
	q := r.URL.Query()
	var requestedAnchor *int
	rawAnchor := q.Get("anchor")
	if rawAnchor == "" {
		rawAnchor = q.Get("turn")
	}
	if rawAnchor != "" {
		parsed, err := strconv.Atoi(rawAnchor)
		if err != nil || parsed < 0 {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the transcript window anchor %q is not a nonnegative integer; omit anchor for the default opening window or pass a nonnegative turn index", rawAnchor))
			return
		}
		requestedAnchor = &parsed
	}
	span := defaults.TranscriptWindowSpanDefault
	if rawSpan := q.Get("span"); rawSpan != "" {
		parsed, err := strconv.Atoi(rawSpan)
		if err != nil || parsed < defaults.TranscriptWindowSpanMinimum || parsed > defaults.TranscriptWindowSpanMaximum {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the transcript window span %q is outside %d..%d; omit span for default %d or send a value in range", rawSpan, defaults.TranscriptWindowSpanMinimum, defaults.TranscriptWindowSpanMaximum, defaults.TranscriptWindowSpanDefault))
			return
		}
		span = parsed
	}

	loaded, ok := s.loadPositionedPartition(
		w, r, id, requestedAnchor,
		"the positioned transcript window read is unavailable because this server started without a SQLite store; start peasant web against a store and retry",
		"load positioned transcript window metadata",
	)
	if !ok {
		return
	}
	meta, part, rows := loaded.meta, loaded.part, loaded.rows
	refs, totalConv := cutPositionedPartition(rows, defaults.TranscriptSegmentBudgetBytes)
	windowTurns := make([]schema.PositionedWindowTurn, len(rows))
	for i, row := range rows {
		recIdx := row.RecordedIndex
		windowTurns[i] = schema.PositionedWindowTurn{
			Position:      row.Position,
			Role:          row.Role,
			Depth:         row.Depth,
			RecordedIndex: &recIdx,
		}
	}
	windowAnchor := requestedAnchor
	if requestedAnchor != nil {
		if row := linkedRow(rows, *requestedAnchor); row != nil {
			windowAnchor = &row.RecordedIndex
			for i := range windowTurns {
				if i != row.Position && *windowTurns[i].RecordedIndex == row.RecordedIndex {
					windowTurns[i].RecordedIndex = nil // the same number in the other part
				}
			}
		}
	}
	window, err := schema.ResolvePositionedWindow(schema.PositionedWindowInput{
		Context:         buildPositionedContext(meta, len(rows), len(refs), totalConv),
		Partition:       part,
		RequestedAnchor: windowAnchor,
		Span:            span,
		Turns:           windowTurns,
		Refs:            refs,
	})
	if err != nil {
		if errors.Is(err, schema.ErrTranscriptWindowEmptyPartition) || errors.Is(err, schema.ErrTranscriptWindowNoUserTurn) || errors.Is(err, schema.ErrTranscriptWindowAnchorUnresolvable) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("cannot resolve positioned transcript window for session %s: %v", id, err))
			return
		}
		writeTranscriptReadError(w, "resolve positioned transcript window", err)
		return
	}
	// The window is resolved for the row; the reader is still told which entry it asked for.
	window.RequestedAnchor = requestedAnchor
	writeTranscriptJSON(w, window)
}

// handleTranscriptOutline serves GET /api/v1/sessions/{id}/transcript/outline
// returning bounded page-1 structural turn outlines with zero blob I/O.
func (s *Server) handleTranscriptOutline(w http.ResponseWriter, r *http.Request) {
	ps, id, ok := s.prepareProgressiveSessionRequest(
		w, r,
		"the transcript outline read is unavailable because this server started without a SQLite store; start peasant web against a store and retry",
	)
	if !ok {
		return
	}
	limit := schema.TranscriptOutlineLimitDefault
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < schema.TranscriptOutlineLimitMinimum || parsed > schema.TranscriptOutlineLimitMaximum {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("the transcript outline limit %q is outside %d..%d; omit limit for default %d or send a value in range", rawLimit, schema.TranscriptOutlineLimitMinimum, schema.TranscriptOutlineLimitMaximum, schema.TranscriptOutlineLimitDefault))
			return
		}
		limit = parsed
	}

	outline, err := ps.ReadFirstPageTurnOutlines(r.Context(), id, limit)
	if err != nil {
		writeProgressiveStoreError(w, "read transcript outline", err)
		return
	}
	if !checkSessionRepresentation(w, r, outline.Representation) {
		return
	}
	if err := outline.Validate(); err != nil {
		writeTranscriptReadError(w, "validate transcript outline", err)
		return
	}
	writeTranscriptJSON(w, outline)
}

// handleSessionChildren serves GET /api/v1/sessions/{id}/children?page=1&perPage=25
// returning paged child (subagent) session summaries for progressive subagent cards.
func (s *Server) handleSessionChildren(w http.ResponseWriter, r *http.Request) {
	ps, id, ok := s.prepareProgressiveSessionRequest(
		w, r,
		"the child-sessions read is unavailable because this server started without a SQLite store; start peasant web against a store and retry",
	)
	if !ok {
		return
	}
	page, perPage, pageErr := parseOffsetPage(r.URL.Query())
	if pageErr != nil {
		writeAPIError(w, http.StatusBadRequest,
			fmt.Sprintf("Child sessions could not be listed because the page query was refused in internal/api.handleSessionChildren: %v. No child sessions were read. %s", pageErr, offsetPageQueryRecovery),
			offsetPageQueryInvalidCode)
		return
	}

	result, err := ps.ListChildSessionsPage(r.Context(), id, page, int(perPage))
	if errors.Is(err, store.ErrInvalidPage) {
		// The contract's reader sets no upper bound, so a page past the largest
		// exact JSON integer reaches the store, which refuses it before any
		// read. It is the same kind of refusal as the reader's, so it answers
		// with the same code.
		writeAPIError(w, http.StatusBadRequest,
			fmt.Sprintf("Child sessions could not be listed because page %d is past the largest page this read can address (2^53 - 1) in internal/api.handleSessionChildren. No child sessions were read. %s", page, offsetPageQueryRecovery),
			offsetPageQueryInvalidCode)
		return
	}
	if err != nil {
		writeProgressiveStoreError(w, "list child sessions", err)
		return
	}
	if err := result.Validate(); err != nil {
		writeTranscriptReadError(w, "validate child sessions page", err)
		return
	}
	writeTranscriptJSON(w, result)
}
