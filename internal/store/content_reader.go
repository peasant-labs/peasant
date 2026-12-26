package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

var _ ingest.SessionEntryFullReader = (*Store)(nil)
var _ ingest.FullSessionEntryReader = (*Store)(nil)
var _ ingest.ContentBackfillTargetStore = (*Store)(nil)

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ErrContentCaptureIncomplete is the category of every refusal that is caused
// only by a missing or unfinished full capture, and never by damaged data.
// Export and publication wrap it so their callers keep that category through
// errors.Is; previews must not consult it at all, because available stored
// content is shown without a completeness gate.
var ErrContentCaptureIncomplete = errors.New("session capture is incomplete; bounded previews are not authoritative")

// ErrContentIntegrity is the category of every refusal caused by stored content
// that contradicts its own capture proof, as opposed to a capture that was never
// completed. Only a forced index replaces such content; an ordinary one reads the
// capture as settled and leaves it alone.
var ErrContentIntegrity = errors.New("capture manifest, chunks or semantic entries are inconsistent; complete transcript cannot be trusted")

func contentIntegrityError() error {
	return fmt.Errorf("store full content read: %w; run peasant harvest index --force to repair it from stored artifacts", ErrContentIntegrity)
}

// Why a capture with no stored failure code was refused.
const (
	refusalNoCapture       = "no_capture"
	refusalCaptureUnproven = "capture_unproven"
)

// refusalDetailLimit bounds the stored explanation a refusal repeats.
const refusalDetailLimit = 200

// ContentCaptureRefusal says why a full read refused one session and what lifts
// the refusal. Everything in it is derived from the stored capture and index
// state at the moment of the refusal; nothing is recorded. It unwraps to
// ErrContentCaptureIncomplete, so its category is unchanged.
type ContentCaptureRefusal struct {
	SessionID ingest.SessionID
	// Reason names the refusal: the stored failure code, or the code for a
	// capture that records none.
	Reason string
	// Detail is the stored explanation, without any remedy it was written with.
	Detail string
	// Repairable reports that an index run of this build can replace the
	// capture. When false, this build reads the same input and refuses it again.
	Repairable bool
}

func (e *ContentCaptureRefusal) Error() string {
	reason := e.Reason
	if e.Detail != "" {
		reason += " (" + e.Detail + ")"
	}
	if !e.Repairable {
		return fmt.Sprintf("%v: stored reason %s; this build refuses the same input again, so no harvest lifts this; upgrade Peasant", ErrContentCaptureIncomplete, reason)
	}
	return fmt.Sprintf("%v: stored reason %s; run peasant harvest index --session %s to repair it; that run reports why if it cannot", ErrContentCaptureIncomplete, reason, e.SessionID)
}

func (e *ContentCaptureRefusal) Unwrap() error { return ErrContentCaptureIncomplete }

// contentCaptureRefusal builds the refusal for a capture a full read may not
// serve. A failure reading the index state is returned as itself: the refusal
// must not claim a repair it could not establish.
func contentCaptureRefusal(conn *sqlite.Conn, id ingest.SessionID, c ingest.SessionContentCapture, found bool) error {
	state, err := readIndexStateOnConn(conn, id)
	if err != nil {
		return err
	}
	refusal := &ContentCaptureRefusal{SessionID: id, Reason: refusalCaptureUnproven, Repairable: true}
	switch {
	case !found:
		refusal.Reason = refusalNoCapture
	case c.FailureCode != ingest.ContentCaptureNoFailure:
		refusal.Reason = string(c.FailureCode)
	}
	refusal.Detail = storedRefusalDetail(c.FailureMessage)
	if state != nil {
		refusal.Repairable = !ingest.StoredRefusalIsFinal(state)
	}
	return refusal
}

// storedRefusalDetail keeps the first clause of a stored failure message: the
// cause. What follows it is the remedy the message was written with, which may
// name a command that does not repair this session.
func storedRefusalDetail(message string) string {
	detail, _, _ := strings.Cut(message, ";")
	detail = strings.TrimSpace(strings.ToValidUTF8(detail, ""))
	if len(detail) > refusalDetailLimit {
		detail = strings.ToValidUTF8(detail[:refusalDetailLimit], "")
	}
	return detail
}

// readCapture returns the stored capture, or NOTHING.
//
// Every typed column is parsed as it is read, and a value this build cannot
// name refuses the whole row: callers act on these values, so half a capture
// with its unreadable field silently zeroed is worse than no capture at all.
// A refused read therefore reports no capture as well as the error, so a
// caller that checks presence first cannot use one.
func readCapture(conn *sqlite.Conn, id ingest.SessionID) (c ingest.SessionContentCapture, found bool, err error) {
	defer func() {
		if err != nil {
			c, found = ingest.SessionContentCapture{}, false
		}
	}()
	c.SessionID = id
	err = sqlitex.Execute(conn, `SELECT status,source_authority,transcript_origin,capture_format,entry_count,content_row_count,full_capture_sha256,captured_at_ms,failure_code,failure_message,publication_capture_revision FROM session_content_captures WHERE session_id=?`, &sqlitex.ExecOptions{Args: []any{string(id)}, ResultFunc: func(st *sqlite.Stmt) error {
		found = true
		var e error
		c.Status, e = ingest.NewContentCaptureStatus(st.ColumnText(0))
		if e != nil {
			return e
		}
		c.SourceAuthority, e = ingest.NewContentSourceAuthority(st.ColumnText(1))
		if e != nil {
			return e
		}
		c.TranscriptOrigin, e = ingest.NewTranscriptOrigin(st.ColumnInt(2))
		if e != nil {
			return e
		}
		c.CaptureFormat, e = ingest.NewContentCaptureFormat(st.ColumnText(3))
		if e != nil {
			return e
		}
		c.EntryCount = st.ColumnInt(4)
		c.ContentRowCount = st.ColumnInt(5)
		c.FullCaptureSHA256 = st.ColumnText(6)
		c.CapturedAtMs = st.ColumnInt64(7)
		// An unknown stored failure code fails closed: the selector acts on this
		// value, so a code it cannot name must never read as "no failure".
		failureCode, codeErr := ingest.NewContentCaptureFailureCode(st.ColumnText(8))
		if codeErr != nil {
			return fmt.Errorf("read stored content capture for session %s: %w; the capture was not returned; restore valid capture state or use a Peasant build that knows this code", id, codeErr)
		}
		c.FailureCode = failureCode
		c.FailureMessage = st.ColumnText(9)
		c.PublicationCaptureRevision = st.ColumnInt64(10)
		return nil
	}})
	return
}

// GetSessionContentCapture is the display-effective capture read: a session
// that has a latest attempt reports the latest attempt's synthesized
// capture (incomplete, preview-only, with the recorded failure code and time),
// so the mounted kickstart notice and the share preview report the partial
// state. The store's own decisions keep using readCapture, which serves the
// active authority's certificate.
func (s *Store) GetSessionContentCapture(ctx context.Context, id ingest.SessionID) (ingest.SessionContentCapture, bool, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return ingest.SessionContentCapture{}, false, err
	}
	defer s.pool.Put(conn)
	return effectiveCaptureOnConn(conn, id)
}

func effectiveCaptureOnConn(conn *sqlite.Conn, id ingest.SessionID) (ingest.SessionContentCapture, bool, error) {
	pointer, err := readLatestAttemptPointerOnConn(conn, schema.SessionID(id))
	if err != nil {
		return ingest.SessionContentCapture{}, false, err
	}
	if pointer.found() {
		capture, err := latestAttemptCapture(id, pointer)
		if err != nil {
			return ingest.SessionContentCapture{}, false, err
		}
		return capture, true, nil
	}
	return readCapture(conn, id)
}

// contentRecoveryIndexFormat is the one index format stored-content recovery
// writes.
const contentRecoveryIndexFormat = 1

// buildListContentCaptureIncompleteSessionsQuery renders one content-recovery
// page for the given cursor, limit and scope. Production and its query-plan
// guard call the same builder.
func buildListContentCaptureIncompleteSessionsQuery(after ingest.SessionID, limit int, scope ingest.StoreScope) (string, []any) {
	// Ineligible rows are excluded by the QUERY, not after it: a row this build
	// cannot harness-parse must not consume a LIMIT slot, or a page made only of
	// such rows would come back empty and read as the end of the table, ending
	// the recovery walk before the sessions behind it are ever visited. The
	// eligible harnesses are the ones this build can harvest: content is
	// recovered by parsing the session again with this build's code for its
	// harness, so a stored row of a harness this build cannot harvest can
	// never be recovered here. Recovery writes index format 1 only, and the
	// store refuses that for a session already stored at a newer format, such
	// as a managed generation of a session that is still running; those rows
	// are excluded the same way. A session that no index run finished and that
	// holds no entries has no content to complete: the index stage stores it
	// whole, and the metrics stage reports it when that stage cannot.
	harvestable := ingest.HarvestableHarnesses()
	placeholders := make([]string, 0, len(harvestable))
	args := make([]any, 0, len(harvestable)+3)
	args = append(args, string(after))
	for _, harness := range harvestable {
		placeholders = append(placeholders, "?")
		args = append(args, string(harness))
	}
	predicate, narrowedArgs := narrowedSessionPredicate("s", scope)
	args = append(args, narrowedArgs...)
	args = append(args, contentRecoveryIndexFormat, limit)
	return `SELECT s.session_id,s.model_harness,s.start_ms FROM sessions s LEFT JOIN session_content_captures c ON c.session_id=s.session_id WHERE s.session_id>? AND s.model_harness IN (` + strings.Join(placeholders, ",") + `)` + predicate + ` AND (c.status IS NULL OR c.status!='complete') AND COALESCE(s.index_format_version,0)<=? AND (s.indexed_at IS NOT NULL OR EXISTS (SELECT 1 FROM session_entries e WHERE e.session_id=s.session_id)) ORDER BY s.session_id LIMIT ?`, args
}

// After is an exclusive keyset cursor. Failed targets cannot starve later ones.
func (s *Store) ListContentCaptureIncompleteSessionsAfter(ctx context.Context, after ingest.SessionID, limit int, scope ingest.StoreScope) ([]ingest.ContentCaptureIncompleteSession, error) {
	if err := scope.Validate("ListContentCaptureIncompleteSessionsAfter"); err != nil {
		return nil, err
	}
	if narrowedSessionsEmpty(scope) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)
	query, args := buildListContentCaptureIncompleteSessionsQuery(after, limit, scope)
	var targets []ingest.ContentCaptureIncompleteSession
	err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{Args: args, ResultFunc: func(st *sqlite.Stmt) error {
		id, e := ingest.NewSessionID(st.ColumnText(0))
		if e != nil {
			return e
		}
		var harness schema.Harness
		if e := harness.UnmarshalText([]byte(st.ColumnText(1))); e != nil || !harness.IsKnown() {
			// The WHERE clause binds ingest.HarvestableHarnesses(), so every
			// selected row is parseable. That list is a SUBSET of what this
			// parser accepts, not the same set, and it must not be widened
			// here: a harness this build recognises but does not bind is one it
			// does not recover content for. Reaching this branch means a BOUND
			// harness cannot be parsed at all, which no stored data can express
			// and which silently skipping would hide.
			return fmt.Errorf("store content recovery targets: session %s passed the bound known-harness filter but its harness %q cannot be parsed; the bound harness list and the harness parser disagree inside this build, so no target list can be trusted; upgrade Peasant to a build whose harness list and parser agree", id, st.ColumnText(1))
		}
		targets = append(targets, ingest.ContentCaptureIncompleteSession{SessionID: id, Harness: harness, StartMs: st.ColumnInt64(2)})
		return nil
	}})
	return targets, err
}

type contentManifest struct {
	length        int
	hash          string
	previewLength int
	previewHash   string
	previewFull   bool
	chunks        int
}

func readManifest(conn *sqlite.Conn, e schema.SessionEntry) (m contentManifest, err error) {
	found := false
	err = sqlitex.Execute(conn, `SELECT full_byte_length,full_sha256,preview_byte_length,preview_sha256,preview_is_full,chunk_count FROM session_entry_full_content WHERE session_id=? AND entry_index=?`, &sqlitex.ExecOptions{Args: []any{string(e.SessionID), e.EntryIndex}, ResultFunc: func(st *sqlite.Stmt) error {
		found = true
		m = contentManifest{st.ColumnInt(0), st.ColumnText(1), st.ColumnInt(2), st.ColumnText(3), st.ColumnInt(4) == 1, st.ColumnInt(5)}
		return nil
	}})
	if err != nil {
		return m, err
	}
	if (e.ContentPreview != nil) != found {
		return m, contentIntegrityError()
	}
	if found {
		previewMismatch := m.previewLength != len(*e.ContentPreview) || m.previewHash != contentSHA(*e.ContentPreview)
		chunkMismatch := m.chunks != (m.length+fullContentChunkBytes-1)/fullContentChunkBytes
		fullMismatch := m.previewFull != (m.length == m.previewLength)
		if previewMismatch || chunkMismatch || fullMismatch {
			return m, contentIntegrityError()
		}
	}
	return m, nil
}
func hydrateContent(ctx context.Context, conn *sqlite.Conn, e *schema.SessionEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m, err := readManifest(conn, *e)
	if err != nil {
		return err
	}
	if e.ContentPreview == nil {
		return nil
	}
	var b strings.Builder
	count := 0
	err = sqlitex.Execute(conn, `SELECT chunk_index,byte_offset,byte_length,chunk_sha256,data FROM session_entry_full_content_chunks WHERE session_id=? AND entry_index=? ORDER BY chunk_index`, &sqlitex.ExecOptions{Args: []any{string(e.SessionID), e.EntryIndex}, ResultFunc: func(st *sqlite.Stmt) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := st.ColumnLen(4)
		invalidLength := n > fullContentChunkBytes || n != min(fullContentChunkBytes, m.length-b.Len()) || st.ColumnInt(2) != n
		invalidPosition := st.ColumnInt(0) != count || st.ColumnInt(1) != b.Len()
		if invalidLength || invalidPosition {
			return contentIntegrityError()
		}
		data := make([]byte, n)
		st.ColumnBytes(4, data)
		if contentSHA(string(data)) != st.ColumnText(3) {
			return contentIntegrityError()
		}
		b.Write(data)
		count++
		return nil
	}})
	if err != nil {
		return err
	}
	text := b.String()
	invalidShape := count != m.chunks || len(text) != m.length
	invalidText := contentSHA(text) != m.hash || !utf8.ValidString(text) || contentPreview(text) != *e.ContentPreview
	if invalidShape || invalidText {
		return contentIntegrityError()
	}
	e.ContentPreview = &text
	return nil
}

// Verify the full semantic projection without materializing full prose. Chunk
// verification is performed separately, either for each page or for a skip.
func verifyCaptureProjection(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, c ingest.SessionContentCapture, verifyChunks bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err := enc.Encode("peasant.full_content.v1"); err != nil {
		return err
	}
	entries, rows := 0, 0
	var evidenceEntries []schema.SessionEntry
	shimmed, shimErr := shimmedOnConn(conn, string(id))
	if shimErr != nil {
		return shimErr
	}
	if shimmed {
		_, err := verifyShimCaptureProjection(ctx, conn, id, c, false)
		return err
	}
	err := sqlitex.Execute(conn, sqlListEntries, &sqlitex.ExecOptions{Args: []any{string(id)}, ResultFunc: func(st *sqlite.Stmt) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := scanSessionEntry(st)
		if e.Extra != nil {
			evidenceEntries = append(evidenceEntries, e)
		}
		m, err := readManifest(conn, e)
		if err != nil {
			return err
		}
		if verifyChunks {
			if err := hydrateContent(ctx, conn, &e); err != nil {
				return err
			}
		}
		p := sessionEntriesHashEntryFromEntry(&e)
		p.ContentPreview = nil
		if e.ContentPreview != nil {
			rows++
			p.ContentPreview = &m.hash
		}
		p.ToolInput = hashString(e.ToolInput)
		p.ToolOutput = hashString(e.ToolOutput)
		entries++
		return enc.Encode(p)
	}})
	if err != nil {
		return err
	}
	if entries != c.EntryCount || rows != c.ContentRowCount || hex.EncodeToString(h.Sum(nil)) != c.FullCaptureSHA256 {
		return contentIntegrityError()
	}
	active, err := readActiveGenerationOnConn(conn, id)
	if err != nil {
		return err
	}
	if active != nil {
		// For managed sessions cross-check stored generation completeness:
		// a historical false complete/full row cannot bypass it. An
		// incomplete_new generation can never back a publishable full
		// capture, even with zero carriers; full reads refuse it as forged.
		var completeness string
		if err := sqlitex.Execute(conn, `SELECT completeness FROM session_projection_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
			Args: []any{string(id), *active},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				completeness = stmt.ColumnText(0)
				return nil
			},
		}); err != nil {
			return err
		}
		if completeness == string(indexformat.GenerationCompletenessIncompleteNew) && PublishableWithOmissions(c) {
			return fmt.Errorf("store full content read: session %s generation %s is incomplete_new but the stored capture claims full authority; no complete transcript was returned; re-index the complete native source for a certified capture", id, *active)
		}
		snapshot, err := buildReadSnapshotOnConn(conn, id)
		if err != nil {
			return err
		}
		for _, section := range snapshot.Earlier {
			evidenceEntries = append(evidenceEntries, section.Content.Entries...)
		}
	}
	return validateUnknownCapture(evidenceEntries, c.Status, c.FailureCode)
}
func verifyStoredContent(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, c ingest.SessionContentCapture) error {
	return verifyCaptureProjection(ctx, conn, id, c, true)
}

// verifyShimCaptureProjection verifies a harmonized session's full capture
// without touching the retired mirror or chunks: every mapped body proves
// its stored digest, and the full-capture hash recomputes over the decoded
// active main entries — the write-time domain — against the capture row. It
// returns the verified full entries for callers that keep reading. The entries
// are the ref-less mirror projection unless generationRefs is set, in which case
// each keeps its stored source ref and provenance.
func verifyShimCaptureProjection(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, c ingest.SessionContentCapture, generationRefs bool) ([]schema.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	records, err := shimBodyRecordsOnConn(conn, string(id), nil, nil)
	if err != nil {
		return nil, err
	}
	if err := verifyShimRecords(records); err != nil {
		return nil, err
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err := enc.Encode("peasant.full_content.v1"); err != nil {
		return nil, err
	}
	entries, rows := 0, 0
	var evidenceEntries []schema.SessionEntry
	shaped := make([]schema.SessionEntry, 0, len(records))
	for i := range records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e := legacyShape(records[i], false)
		if e.Extra != nil {
			evidenceEntries = append(evidenceEntries, e)
		}
		p := sessionEntriesHashEntryFromEntry(&e)
		p.ContentPreview = hashString(e.ContentPreview)
		p.ToolInput = hashString(e.ToolInput)
		p.ToolOutput = hashString(e.ToolOutput)
		entries++
		if e.ContentPreview != nil {
			rows++
		}
		if err := enc.Encode(p); err != nil {
			return nil, err
		}
		shaped = append(shaped, e)
	}
	if entries != c.EntryCount || rows != c.ContentRowCount || hex.EncodeToString(h.Sum(nil)) != c.FullCaptureSHA256 {
		return nil, contentIntegrityError()
	}
	active, err := readActiveGenerationOnConn(conn, id)
	if err != nil {
		return nil, err
	}
	if active != nil {
		var completeness string
		if err := sqlitex.Execute(conn, `SELECT completeness FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
			Args: []any{string(id), *active},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				completeness = stmt.ColumnText(0)
				return nil
			},
		}); err != nil {
			return nil, err
		}
		if completeness == string(indexformat.GenerationCompletenessIncompleteNew) && PublishableWithOmissions(c) {
			return nil, fmt.Errorf("store full content read: session %s generation %s is incomplete_new but the stored capture claims full authority; no complete transcript was returned; re-index the complete native source for a certified capture", id, *active)
		}
		snapshot, err := buildReadSnapshotOnConn(conn, id)
		if err != nil {
			return nil, err
		}
		for _, section := range snapshot.Earlier {
			evidenceEntries = append(evidenceEntries, section.Content.Entries...)
		}
	}
	if err := validateUnknownCapture(evidenceEntries, c.Status, c.FailureCode); err != nil {
		return nil, err
	}
	for i := range shaped {
		if generationRefs {
			shaped[i] = legacyShape(records[i], false)
			continue
		}
		shaped[i] = mirrorShape(records[i], false)
	}
	return shaped, nil
}

func (s *Store) ReadSessionEntries(ctx context.Context, id ingest.SessionID, opts ingest.SessionEntryReadOptions) (page ingest.SessionEntryReadPage, err error) {
	mode, err := ingest.NewSessionEntryReadMode(string(opts.Mode))
	if err != nil {
		return page, err
	}
	if opts.FromIndex < 0 || opts.Limit < 0 || opts.SoftMaxBytes < 0 {
		return page, fmt.Errorf("store content page: negative cursor or budget; no entries read; use nonnegative options")
	}
	if opts.Limit == 0 {
		opts.Limit = 100
	}
	if opts.SoftMaxBytes == 0 {
		opts.SoftMaxBytes = contentPageBudget(opts.FromIndex, 0)
	}
	page.FromIndex = opts.FromIndex
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return page, err
	}
	defer s.pool.Put(conn)
	end := sqlitex.Transaction(conn)
	defer end(&err)
	if err := s.ValidateIndexFormatsOnConn(conn, []schema.SessionID{id}); err != nil {
		return page, err
	}
	c, found, err := readCapture(conn, id)
	if err != nil {
		return page, err
	}
	page.Capture = c
	// The available mode resolves here, on the same snapshot that read the
	// capture: complete content is served whole, anything else is served as the
	// bounded projection that is actually stored. It never refuses for
	// incompleteness alone.
	if mode == ingest.SessionEntryReadAvailable {
		if found && PublishableWithOmissions(c) {
			mode = ingest.SessionEntryReadFullContent
		} else {
			mode = ingest.SessionEntryReadPreview
		}
		opts.Mode = mode
	}
	if mode == ingest.SessionEntryReadFullContent {
		// A capture incomplete ONLY because oversized source records were
		// omitted still holds every entry, with a placeholder in each omitted
		// record's place, so it is read whole here. Every other incompleteness
		// is refused exactly as before.
		if !found || !PublishableWithOmissions(c) {
			return page, fmt.Errorf("store full content read: %w", contentCaptureRefusal(conn, id, c, found))
		}
		shimmed, shimErr := shimmedOnConn(conn, string(id))
		if shimErr != nil {
			return page, shimErr
		}
		if shimmed {
			verified, verifyErr := verifyShimCaptureProjection(ctx, conn, id, c, opts.GenerationRefs)
			if verifyErr != nil {
				return page, verifyErr
			}
			entries, next, bytesRead := shimContentPage(verified, opts.FromIndex, opts.Limit, opts.SoftMaxBytes)
			page.Entries = entries
			page.BytesRead = bytesRead
			if next >= 0 {
				page.NextIndex = &next
			}
			return page, nil
		}
		// Validate even a standalone nonzero cursor: callers need not have read
		// an earlier page, and persisted semantic columns may have been damaged.
		if err := verifyCaptureProjection(ctx, conn, id, c, false); err != nil {
			return page, err
		}
	}
	// Preview pages for harmonized sessions serve the same partition-0
	// body rows through the routing shim the bounded readers use: the
	// mirror holds no rows once the writer goes harmonized, so paging the
	// mirror would serve nothing. The cursor contract matches the mirror
	// pager (index cursor, entry limit, byte budget).
	if mode == ingest.SessionEntryReadPreview {
		shimmed, shimErr := shimmedOnConn(conn, string(id))
		if shimErr != nil {
			return page, shimErr
		}
		if shimmed {
			return shimPreviewPage(conn, id, opts, page)
		}
	}
	result, err := readContentPageOnConn(ctx, conn, id, opts)
	result.Capture = c
	return result, err
}

// readContentPageOnConn requires prior projection verification for full reads on
// the same transaction. Public callers cannot bypass standalone verification.
func readContentPageOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, opts ingest.SessionEntryReadOptions) (page ingest.SessionEntryReadPage, err error) {
	page.FromIndex = opts.FromIndex
	mode := opts.Mode
	query := strings.Replace(sqlListEntries, "WHERE session_id = ?", "WHERE session_id = ? AND entry_index >= ?", 1) + " LIMIT ?"
	st, _, err := conn.PrepareTransient(query)
	if err != nil {
		return page, err
	}
	defer st.Finalize()
	st.BindText(1, string(id))
	st.BindInt64(2, int64(opts.FromIndex))
	st.BindInt64(3, int64(opts.Limit)+1)
	for {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		ok, err := st.Step()
		if err != nil {
			return page, err
		}
		if !ok {
			break
		}
		e := scanSessionEntry(st)
		if len(page.Entries) >= opts.Limit {
			next := e.EntryIndex
			page.NextIndex = &next
			break
		}
		n := entryStringBytes(e)
		if mode == ingest.SessionEntryReadFullContent {
			m, err := readManifest(conn, e)
			if err != nil {
				return page, err
			}
			if e.ContentPreview != nil {
				n += int64(m.length - len(*e.ContentPreview))
			}
		}
		if len(page.Entries) > 0 && page.BytesRead+n > opts.SoftMaxBytes {
			next := e.EntryIndex
			page.NextIndex = &next
			break
		}
		if mode == ingest.SessionEntryReadFullContent {
			if err := hydrateContent(ctx, conn, &e); err != nil {
				return page, err
			}
		}
		page.Entries = append(page.Entries, e)
		page.BytesRead += n
	}
	return page, nil
}
func contentPageBudget(from int, override int64) int64 {
	if override > 0 {
		return override
	}
	if from == 0 {
		return defaults.TranscriptInitialReadBytes
	}
	return defaults.TranscriptContinuationReadBytes
}

// LoadAvailableSessionEntries returns the entries an Available-mode read
// serves, whole, from one snapshot. That mode is the one the transcript segment
// read serves: verified full text when the capture is complete, and the bounded
// stored projection otherwise. The segment directory must measure exactly this
// content, because a directory built from the preview projection would declare a
// byte length the segment read can never match.
//
// The entries keep their managed generation's source refs and provenance, as a
// ReadSessionEntries page with GenerationRefs does. The directory's turn totals
// must equal the session's stored turn counts, and those are folded from the
// generation's entries; without the refs the fold drops a turn that has no text
// of its own.
func (s *Store) LoadAvailableSessionEntries(ctx context.Context, id ingest.SessionID) (_ []schema.SessionEntry, retErr error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store available content read: take a connection: %w; no transcript directory was measured; restore database access and retry", err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Transaction(conn)
	defer func() {
		end(&retErr)
		if retErr != nil {
			retErr = fmt.Errorf("store available content read for session %s: %w; no transcript directory was measured; re-index the session and retry", id, retErr)
		}
	}()
	if err := s.ValidateIndexFormatsOnConn(conn, []schema.SessionID{id}); err != nil {
		return nil, err
	}
	entries, _, err := loadAvailableSessionEntriesShapedOnConn(ctx, conn, id, true)
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// LoadFullSessionEntries releases its snapshot and pooled connection before
// returning entries to rendering, redaction or network consumers.
func (s *Store) LoadFullSessionEntries(ctx context.Context, id ingest.SessionID, softMaxBytes int64) (entries []schema.SessionEntry, capture ingest.SessionContentCapture, err error) {
	if softMaxBytes < 0 {
		return nil, capture, fmt.Errorf("store complete content read: negative page budget; no transcript read; use zero defaults or a positive override")
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, capture, err
	}
	defer s.pool.Put(conn)
	end := sqlitex.Transaction(conn)
	defer func() {
		end(&err)
		if err != nil {
			entries = nil
		}
	}()
	if err := s.ValidateIndexFormatsOnConn(conn, []schema.SessionID{id}); err != nil {
		return nil, capture, err
	}
	return loadFullSessionEntriesOnConn(ctx, conn, id, softMaxBytes)
}

// loadFullSessionEntriesOnConn borrows an already-open read transaction. This
// also lets publication load its metadata and content from the same snapshot.
func loadFullSessionEntriesOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, softMaxBytes int64) (entries []schema.SessionEntry, capture ingest.SessionContentCapture, err error) {
	return loadFullSessionEntriesShapedOnConn(ctx, conn, id, softMaxBytes, false)
}

// loadFullSessionEntriesShapedOnConn is loadFullSessionEntriesOnConn with the
// choice of entry shape: generationRefs keeps each entry's source ref and
// provenance when the session reads from a managed generation.
func loadFullSessionEntriesShapedOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, softMaxBytes int64, generationRefs bool) (entries []schema.SessionEntry, capture ingest.SessionContentCapture, err error) {
	fail := func(cause error) ([]schema.SessionEntry, ingest.SessionContentCapture, error) {
		if ctx.Err() != nil {
			cause = ctx.Err()
		}
		// A refusal and an integrity failure each name their own repair, and
		// cancellation has none, so only the remaining causes are told what to run.
		var refusal *ContentCaptureRefusal
		if errors.As(cause, &refusal) {
			return nil, capture, fmt.Errorf("store complete content read: no complete transcript returned: %w", cause)
		}
		if errors.Is(cause, ErrContentIntegrity) || ctx.Err() != nil {
			return nil, capture, fmt.Errorf("store complete content read: verification or hydration failed; no complete transcript returned: %w", cause)
		}
		return nil, capture, fmt.Errorf("store complete content read: verification or hydration failed; no complete transcript returned: %w; run peasant harvest index --force --session %s to repair it", cause, id)
	}
	if softMaxBytes < 0 {
		return fail(fmt.Errorf("negative page budget; use zero defaults or a positive override"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	var found bool
	capture, found, err = readCapture(conn, id)
	if err != nil {
		return fail(err)
	}
	// The omitted-record capture is read whole here too: it carries the same
	// full-capture proof, and its placeholders are entries like any other.
	invalidAuthority := !found || !PublishableWithOmissions(capture)
	invalidCaptureProof := capture.FullCaptureSHA256 == "" || capture.SessionID != id
	if invalidAuthority || invalidCaptureProof {
		return fail(contentCaptureRefusal(conn, id, capture, found))
	}
	shimmed, shimErr := shimmedOnConn(conn, string(id))
	if shimErr != nil {
		return fail(shimErr)
	}
	if shimmed {
		return loadShimFullSessionEntries(ctx, conn, id, capture, softMaxBytes, generationRefs, fail)
	}
	if err := verifyCaptureProjection(ctx, conn, id, capture, false); err != nil {
		return fail(err)
	}
	for from := 0; ; {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		page, err := readContentPageOnConn(ctx, conn, id, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent, FromIndex: from, Limit: 100, SoftMaxBytes: contentPageBudget(from, softMaxBytes)})
		if err != nil {
			return fail(err)
		}
		entries = append(entries, page.Entries...)
		if page.NextIndex == nil {
			if len(entries) != capture.EntryCount {
				return fail(contentIntegrityError())
			}
			return entries, capture, nil
		}
		if len(page.Entries) == 0 || *page.NextIndex <= from || *page.NextIndex <= page.Entries[len(page.Entries)-1].EntryIndex {
			return fail(fmt.Errorf("full content cursor did not advance"))
		}
		from = *page.NextIndex
	}
}

// shimPreviewPage serves one bounded preview page for a harmonized session
// from its partition-0 body rows: the mirror holds no rows for such
// sessions, so without this branch available reads would serve nothing for
// valid incomplete authority. Entries shape through the shared shim exactly
// as the bounded mirror readers shape them, and the cursor advances under
// the same contract as the mirror pager. The caller's capture rides along
// on the returned page.
func shimPreviewPage(conn *sqlite.Conn, id ingest.SessionID, opts ingest.SessionEntryReadOptions, page ingest.SessionEntryReadPage) (ingest.SessionEntryReadPage, error) {
	records, err := shimBodyRecordsOnConn(conn, string(id), nil, nil)
	if err != nil {
		return page, err
	}
	bounded, err := shimBoundedOnConn(conn, string(id))
	if err != nil {
		return page, err
	}
	shape := shimListEntries
	if opts.GenerationRefs {
		shape = shimListEntriesWithRefs
	}
	entries, err := shape(records, bounded)
	if err != nil {
		return page, err
	}
	paged, next, bytesRead := shimContentPage(entries, opts.FromIndex, opts.Limit, opts.SoftMaxBytes)
	page.Entries = paged
	page.BytesRead = bytesRead
	if next >= 0 {
		page.NextIndex = &next
	}
	return page, nil
}

// loadShimFullSessionEntries serves verified full body rows with the same
// cursor contract as the mirror pager: entries slice by index cursor and
// byte budget, and the cursor refuses to stall or run past the capture's
// entry count.
func loadShimFullSessionEntries(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, capture ingest.SessionContentCapture, softMaxBytes int64, generationRefs bool, fail func(cause error) ([]schema.SessionEntry, ingest.SessionContentCapture, error)) ([]schema.SessionEntry, ingest.SessionContentCapture, error) {
	verified, err := verifyShimCaptureProjection(ctx, conn, id, capture, generationRefs)
	if err != nil {
		return fail(err)
	}
	var entries []schema.SessionEntry
	for from := 0; ; {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		page, next, _ := shimContentPage(verified, from, 100, contentPageBudget(from, softMaxBytes))
		entries = append(entries, page...)
		if next < 0 {
			if len(entries) != capture.EntryCount {
				return fail(contentIntegrityError())
			}
			return entries, capture, nil
		}
		if len(page) == 0 || next <= from {
			return fail(fmt.Errorf("full content cursor did not advance"))
		}
		from = next
	}
}

// shimContentPage slices verified full entries by the pager contract: at
// most limit entries past the index cursor within the byte budget, with the
// next cursor at the first unsliced entry, or -1 at the end.
func shimContentPage(verified []schema.SessionEntry, from, limit int, softMaxBytes int64) (page []schema.SessionEntry, next int, bytesRead int64) {
	next = -1
	for _, e := range verified {
		if e.EntryIndex < from {
			continue
		}
		if len(page) >= limit {
			next = e.EntryIndex
			break
		}
		n := entryStringBytes(e)
		if len(page) > 0 && bytesRead+n > softMaxBytes {
			next = e.EntryIndex
			break
		}
		page = append(page, e)
		bytesRead += n
	}
	return page, next, bytesRead
}

// loadAvailableSessionEntriesOnConn returns the content that is actually
// stored, with no completeness, publication-readiness, recovery or native-source
// gate: the verified full text when the capture is complete, and the bounded
// projection SQLite already holds otherwise. A damaged complete capture still
// fails, because a preview may show less than the session, never something the
// database cannot prove it stored. Available mode chooses an honest preview
// for valid incomplete coverage, not for corruption: corrupt retained evidence
// refuses instead of serving a preview. The caller validates the stored index
// format on the same connection before calling this. Readers return raw
// evidence and never echo raw payload bytes, labels, or position strings into
// diagnostics, counts, logs, or errors.
func loadAvailableSessionEntriesOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID) (entries []schema.SessionEntry, capture ingest.SessionContentCapture, err error) {
	return loadAvailableSessionEntriesShapedOnConn(ctx, conn, id, false)
}

// loadAvailableSessionEntriesShapedOnConn is loadAvailableSessionEntriesOnConn
// with the choice of entry shape: generationRefs keeps each entry's source ref
// and provenance when the session reads from a managed generation, on the
// complete path and on the bounded one.
func loadAvailableSessionEntriesShapedOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, generationRefs bool) (entries []schema.SessionEntry, capture ingest.SessionContentCapture, err error) {
	capture, found, err := readCapture(conn, id)
	if err != nil {
		return nil, capture, err
	}
	// A capture the full readers may serve is served whole here as well, so a
	// preview of an omitted-record session shows the placeholders in place
	// rather than the bounded projection.
	if found && PublishableWithOmissions(capture) {
		return loadFullSessionEntriesShapedOnConn(ctx, conn, id, 0, generationRefs)
	}
	if generationRefs {
		entries, err = listEntriesWithGenerationRefsOnConn(conn, id)
	} else {
		entries, err = listEntriesOnConn(conn, id)
	}
	if err != nil {
		return nil, capture, err
	}
	// Honest preview for valid incomplete coverage, not for corruption: validate
	// retained evidence as one set before serving the bounded projection.
	// Legacy wholly-absent coordinates remain preview-eligible after all other
	// evidence validates; any other corruption refuses.
	if _, err := ingest.CollectRetainedUnknown(entries, ""); err != nil {
		if errors.Is(err, ingest.ErrUnknownPositionUnavailable) && ingest.LegacyCoordinatesWhollyAbsent(entries) {
			return entries, capture, nil
		}
		return nil, capture, fmt.Errorf("store available content read: stored retained evidence is corrupt; no preview was served; re-index the source with a position-aware adapter")
	}
	return entries, capture, nil
}

// listEntriesWithGenerationRefsOnConn lists a session's stored projection as
// listEntriesOnConn does. For a session that reads from a managed generation it
// keeps each entry's source ref and provenance; any other session has none and
// is listed unchanged.
func listEntriesWithGenerationRefsOnConn(conn *sqlite.Conn, id ingest.SessionID) ([]schema.SessionEntry, error) {
	shimmed, err := shimmedOnConn(conn, string(id))
	if err != nil {
		return nil, err
	}
	if !shimmed {
		return listEntriesOnConn(conn, id)
	}
	records, err := shimBodyRecordsOnConn(conn, string(id), nil, nil)
	if err != nil {
		return nil, err
	}
	bounded, err := shimBoundedOnConn(conn, string(id))
	if err != nil {
		return nil, err
	}
	entries, err := shimListEntriesWithRefs(records, bounded)
	if err != nil {
		return nil, fmt.Errorf("store: list shim entries with their source refs for %s: %w", id, err)
	}
	return entries, nil
}

// loadLatestAttemptAvailableEntriesOnConn serves the latest attempt to an
// available (mounted preview) read. It binds the read to the latest-attempt
// generation's own rows, so the preview carries the newer bounded projection
// and never the active authority's full content, and it synthesizes the
// latest attempt's capture from the recorded pointer so PartialPreviewNeeded
// and BoundedPreview are true.
//
// The capture is deliberately synthesized from the pointer, not read from
// session_content_captures: that row is the active authority's certificate, and
// reading it here would certify the preview with the full authority's state.
// The internal authority read (readCapture) keeps serving the active authority
// for the store's own decisions.
func loadLatestAttemptAvailableEntriesOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, pointer latestAttemptPointer) (entries []schema.SessionEntry, capture ingest.SessionContentCapture, err error) {
	if err := ctx.Err(); err != nil {
		return nil, capture, err
	}
	capture, err = latestAttemptCapture(id, pointer)
	if err != nil {
		return nil, capture, err
	}
	if err := latestAttemptGenerationRowExistsOnConn(conn, id, pointer.generationID); err != nil {
		return nil, capture, err
	}
	records, err := shimBodyRecordsForGenerationOnConn(conn, string(id), pointer.generationID, nil, nil)
	if err != nil {
		return nil, capture, err
	}
	bounded, err := shimBoundedOnConn(conn, string(id))
	if err != nil {
		return nil, capture, err
	}
	entries, err = shimListEntries(records, bounded)
	if err != nil {
		return nil, capture, fmt.Errorf("store latest-attempt available content read: shape the latest attempt's stored evidence for session %s: %w; no preview was served; re-index the source or repair the latest attempt", id, err)
	}
	return entries, capture, nil
}

// latestAttemptGenerationRowExistsOnConn refuses an available read whose
// latest-attempt pointer names no stored generation row. Serving the empty
// projection instead would draw a partial-flagged transcript with nothing in it,
// which reads as an empty session rather than as a broken latest attempt.
func latestAttemptGenerationRowExistsOnConn(conn *sqlite.Conn, id ingest.SessionID, generationID string) error {
	found := false
	if err := sqlitex.Execute(conn, `SELECT 1 FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id), generationID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			return nil
		},
	}); err != nil {
		return fmt.Errorf("store latest-attempt available content read: locate latest-attempt generation %s for session %s: %w; no preview was served; repair or clear the latest-attempt pointer", generationID, id, err)
	}
	if !found {
		return fmt.Errorf("store latest-attempt available content read: session %s records latest-attempt generation %s but no generation row exists; no preview was served; re-index the source to rebuild the latest attempt", id, generationID)
	}
	return nil
}

// latestAttemptCapture synthesizes the latest attempt's capture from
// its recorded pointer: incomplete, preview-only, with the failure code and
// message the latest-attempt commit recorded and the time the source was captured.
// The failure code is parsed through its constructor, so a code this build
// cannot name refuses instead of reading as "no failure".
func latestAttemptCapture(id ingest.SessionID, pointer latestAttemptPointer) (ingest.SessionContentCapture, error) {
	code, err := ingest.NewContentCaptureFailureCode(pointer.failureCode)
	if err != nil {
		return ingest.SessionContentCapture{}, fmt.Errorf("store latest-attempt available content read: the latest attempt for session %s records failure code %q, which this build cannot name; no preview was served; restore valid capture state or use a Peasant build that knows this code: %w", id, pointer.failureCode, err)
	}
	return ingest.SessionContentCapture{
		SessionID:        id,
		Status:           ingest.ContentCaptureIncomplete,
		SourceAuthority:  ingest.ContentSourceNewIngest,
		TranscriptOrigin: ingest.TranscriptOriginFile,
		CaptureFormat:    ingest.ContentCaptureFormatPreviewOnly,
		CapturedAtMs:     pointer.capturedAtMs,
		FailureCode:      code,
		FailureMessage:   pointer.failureMessage,
	}, nil
}

func entryStringBytes(e schema.SessionEntry) int64 {
	var n int64
	for _, v := range []*string{e.ContentPreview, e.ToolInput, e.ToolOutput, e.Extra, e.EntryID, e.ParentEntryID, e.ToolCallID, e.ToolNamesCSV, e.PartType} {
		if v != nil {
			n += int64(len(*v))
		}
	}
	return n
}
