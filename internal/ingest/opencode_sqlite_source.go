package ingest

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
)

// payloadSize measures SQLite payloads without materializing their rows.
func (a *OpenCodeAdapter) payloadSize(ctx context.Context, session DiscoveredSession) (int64, error) {
	var size OpenCodePayloadSize
	err := a.withOpenCodeSQLiteSource(ctx, session.SourcePath.String(), func(source OpenCodeSQLiteSource) error {
		switch session.TranscriptOrigin {
		case TranscriptOriginOpenCodeLegacySQLite:
			id, err := NewOpenCodeLegacySessionID(string(session.SessionID))
			if err != nil {
				return err
			}
			size, err = source.LegacySessionPayloadSize(ctx, id)
			return err
		case TranscriptOriginOpenCodeCurrentSQLite:
			id, err := NewOpenCodeCurrentSessionID(string(session.SessionID))
			if err != nil {
				return err
			}
			size, err = source.CurrentSessionPayloadSize(ctx, id)
			return err
		default:
			return nil
		}
	})
	return size.Bytes, err
}

// OpenCodeCatalogScope identifies one bounded catalog projection.
type OpenCodeCatalogScope string

const (
	OpenCodeCatalogTables  OpenCodeCatalogScope = "tables"
	OpenCodeCatalogColumns OpenCodeCatalogScope = "columns"
	OpenCodeCatalogIndexes OpenCodeCatalogScope = "indexes"
)

// OpenCodeCatalogOverflowError reports that a bounded catalog projection
// contained a sentinel row beyond the retained evidence limit.
type OpenCodeCatalogOverflowError struct {
	Scope OpenCodeCatalogScope
	Table string
	Limit int
}

func (e *OpenCodeCatalogOverflowError) Error() string {
	location := string(e.Scope)
	if e.Table != "" {
		location += " for table " + e.Table
	}
	return fmt.Sprintf("bounded OpenCode catalog %s contained more than %d rows; retained evidence is incomplete", location, e.Limit)
}

const (
	defaultOpenCodeSQLiteBusyTimeout  = 250 * time.Millisecond
	defaultOpenCodeSQLiteQueryTimeout = 5 * time.Second
	// MaxOpenCodeLegacyPageSize is the fixed upper bound for every legacy
	// transcript source page.
	MaxOpenCodeLegacyPageSize = 128
	// MaxOpenCodeCurrentPageSize is the fixed upper bound for every current
	// session message source page.
	MaxOpenCodeCurrentPageSize = 128
	// openCodeCurrentPartPageSize bounds each session_part query for one
	// assistant message. A message's parts are read in pages of this size, so a
	// session's part table is never loaded whole and one huge message still reads
	// in bounded steps.
	openCodeCurrentPartPageSize = 256
	// MaxOpenCodeCurrentPartRowsPerMessagePage bounds the part rows one message
	// page may carry. A completed message that exceeds the cap is kept whole and
	// the page stops before the next row; when earlier messages have already
	// spent the cap, a later assistant message is not read at all. Either way
	// the page ends at a message boundary and resumes there. One message's own
	// parts are always admitted, because a message is the slice unit.
	MaxOpenCodeCurrentPartRowsPerMessagePage = 8192
	// The assistant message discriminator this build interprets. The split part
	// types come from the typed OpenCodeCurrentPartType closed set.
	openCodeCurrentAssistantMessageType = "assistant"
)

// OpenCodeCurrentPageSize is a validated, positive current source page size.
type OpenCodeCurrentPageSize struct{ value int }

// NewOpenCodeCurrentPageSize validates a requested current source page size.
func NewOpenCodeCurrentPageSize(value int) (OpenCodeCurrentPageSize, error) {
	if value <= 0 || value > MaxOpenCodeCurrentPageSize {
		return OpenCodeCurrentPageSize{}, fmt.Errorf("validate OpenCode current page size %d failed before source access: the size must be between 1 and the fixed maximum %d, so the read cannot be proven bounded; choose a size within that range", value, MaxOpenCodeCurrentPageSize)
	}
	return OpenCodeCurrentPageSize{value: value}, nil
}

// Value returns the validated integer page size.
func (s OpenCodeCurrentPageSize) Value() int { return s.value }

// OpenCodeCurrentPartType is a validated session_part type. It is the closed
// set the split assistant part read interprets: text, reasoning, or tool.
type OpenCodeCurrentPartType struct{ value string }

var (
	// OpenCodeCurrentPartTypeText is a text part.
	OpenCodeCurrentPartTypeText = OpenCodeCurrentPartType{value: "text"}
	// OpenCodeCurrentPartTypeReasoning is a reasoning part.
	OpenCodeCurrentPartTypeReasoning = OpenCodeCurrentPartType{value: "reasoning"}
	// OpenCodeCurrentPartTypeTool is a tool call part.
	OpenCodeCurrentPartTypeTool = OpenCodeCurrentPartType{value: "tool"}
)

// AllOpenCodeCurrentPartTypes lists every part type the split-part read
// interprets, in declaration order. A row outside this set is an accounted
// omission.
var AllOpenCodeCurrentPartTypes = []OpenCodeCurrentPartType{
	OpenCodeCurrentPartTypeText,
	OpenCodeCurrentPartTypeReasoning,
	OpenCodeCurrentPartTypeTool,
}

// NewOpenCodeCurrentPartType validates one part type token. Only the declared
// set is admitted; an unknown token is refused at the source boundary.
func NewOpenCodeCurrentPartType(value string) (OpenCodeCurrentPartType, error) {
	if err := validateOpenCodeCurrentToken("part type", value); err != nil {
		return OpenCodeCurrentPartType{}, err
	}
	for _, partType := range AllOpenCodeCurrentPartTypes {
		if partType.value == value {
			return partType, nil
		}
	}
	return OpenCodeCurrentPartType{}, fmt.Errorf("validate OpenCode current part type %q failed before projection: the type is outside the supported text/reasoning/tool closed set %v; upgrade Peasant for a newly supported part or repair the source row", value, openCodeCurrentPartTypeKinds())
}

// IsValid reports whether the part type is one of the declared values.
func (partType OpenCodeCurrentPartType) IsValid() bool {
	for _, declared := range AllOpenCodeCurrentPartTypes {
		if declared == partType {
			return true
		}
	}
	return false
}

// String returns the validated part type.
func (partType OpenCodeCurrentPartType) String() string { return partType.value }

// openCodeCurrentPartTypeKinds is the closed set as strings, for the
// record-kind vocabulary declaration.
func openCodeCurrentPartTypeKinds() []string {
	kinds := make([]string, len(AllOpenCodeCurrentPartTypes))
	for index, partType := range AllOpenCodeCurrentPartTypes {
		kinds[index] = partType.String()
	}
	return kinds
}

// OpenCodeCurrentSessionID is a validated current session identifier.
type OpenCodeCurrentSessionID struct{ value string }

// NewOpenCodeCurrentSessionID validates a current session identifier.
func NewOpenCodeCurrentSessionID(value string) (OpenCodeCurrentSessionID, error) {
	if err := validateOpenCodeCurrentToken("session identifier", value); err != nil {
		return OpenCodeCurrentSessionID{}, err
	}
	return OpenCodeCurrentSessionID{value: value}, nil
}

// String returns the validated session identifier.
func (id OpenCodeCurrentSessionID) String() string { return id.value }

// OpenCodeCurrentMessageID is a validated current message identifier.
type OpenCodeCurrentMessageID struct{ value string }

// NewOpenCodeCurrentMessageID validates a current message identifier.
func NewOpenCodeCurrentMessageID(value string) (OpenCodeCurrentMessageID, error) {
	if err := validateOpenCodeCurrentToken("message identifier", value); err != nil {
		return OpenCodeCurrentMessageID{}, err
	}
	return OpenCodeCurrentMessageID{value: value}, nil
}

// String returns the validated message identifier.
func (id OpenCodeCurrentMessageID) String() string { return id.value }

// OpenCodeCurrentMessageType is a validated current projection row type.
type OpenCodeCurrentMessageType struct{ value string }

// NewOpenCodeCurrentMessageType validates a current projection row type.
func NewOpenCodeCurrentMessageType(value string) (OpenCodeCurrentMessageType, error) {
	if err := validateOpenCodeCurrentToken("message type", value); err != nil {
		return OpenCodeCurrentMessageType{}, err
	}
	return OpenCodeCurrentMessageType{value: value}, nil
}

// String returns the validated current projection row type.
func (messageType OpenCodeCurrentMessageType) String() string { return messageType.value }

func validateOpenCodeCurrentToken(kind, value string) error {
	if value == "" || strings.TrimSpace(value) != value || strings.IndexByte(value, 0) >= 0 {
		return fmt.Errorf("validate OpenCode current %s %q failed before source access: the value is empty, has surrounding whitespace, or contains a NUL byte and cannot safely participate in a bounded read; use the exact non-empty value returned by the source", kind, value)
	}
	return nil
}

// OpenCodeCurrentSeq is a validated non-negative sequence value.
type OpenCodeCurrentSeq struct{ value int64 }

// NewOpenCodeCurrentSeq validates a current message sequence value.
func NewOpenCodeCurrentSeq(value int64) (OpenCodeCurrentSeq, error) {
	if value < 0 {
		return OpenCodeCurrentSeq{}, fmt.Errorf("validate OpenCode current sequence %d failed before source access: seq must be non-negative but may be sparse; use the exact non-negative seq returned by the source", value)
	}
	return OpenCodeCurrentSeq{value: value}, nil
}

// Value returns the validated sequence value.
func (sequence OpenCodeCurrentSeq) Value() int64 { return sequence.value }

// OpenCodeCurrentCursor resumes current message ordering after one seq value.
type OpenCodeCurrentCursor struct{ sequence OpenCodeCurrentSeq }

// NewOpenCodeCurrentCursor creates an explicit sequence cursor.
func NewOpenCodeCurrentCursor(sequence OpenCodeCurrentSeq) OpenCodeCurrentCursor {
	return OpenCodeCurrentCursor{sequence: sequence}
}

// Seq returns the last sequence represented by the cursor.
func (cursor OpenCodeCurrentCursor) Seq() OpenCodeCurrentSeq { return cursor.sequence }

// OpenCodeCurrentSessionCursor resumes current session enumeration after one
// stable session identifier.
type OpenCodeCurrentSessionCursor struct{ sessionID OpenCodeCurrentSessionID }

// NewOpenCodeCurrentSessionCursor creates a current session cursor.
func NewOpenCodeCurrentSessionCursor(sessionID OpenCodeCurrentSessionID) OpenCodeCurrentSessionCursor {
	return OpenCodeCurrentSessionCursor{sessionID: sessionID}
}

// SessionID returns the last identifier represented by the cursor.
func (cursor OpenCodeCurrentSessionCursor) SessionID() OpenCodeCurrentSessionID {
	return cursor.sessionID
}

// OpenCodeCurrentSessionPageRequest requests one bounded page of current
// session identifiers.
type OpenCodeCurrentSessionPageRequest struct {
	PageSize OpenCodeCurrentPageSize
	After    *OpenCodeCurrentSessionCursor
}

// OpenCodeCurrentSessionPage is a detached bounded session identifier page.
type OpenCodeCurrentSessionPage struct {
	SessionIDs []OpenCodeCurrentSessionID
	Next       *OpenCodeCurrentSessionCursor
}

// OpenCodeCurrentPageRequest requests one bounded page for one current session.
// Before, when present, is an exclusive native sequence bound: the page carries
// only rows whose seq is strictly less than it. A fork read uses it to acquire
// exactly the checked capture prefix instead of the parent's whole suffix.
type OpenCodeCurrentPageRequest struct {
	SessionID OpenCodeCurrentSessionID
	PageSize  OpenCodeCurrentPageSize
	After     *OpenCodeCurrentCursor
	Before    *OpenCodeCurrentSeq
}

// OpenCodeCurrentMessageRow is one detached row from the materialized current projection.
// Parts carries the split assistant content rows a 2.4.x store writes to
// session_part, in ordinal order. A legacy row keeps its content inline in Data
// and carries no parts, so both shapes decode through the same projection.
type OpenCodeCurrentMessageRow struct {
	ID          OpenCodeCurrentMessageID
	SessionID   OpenCodeCurrentSessionID
	Type        OpenCodeCurrentMessageType
	TimeCreated int64
	TimeUpdated int64
	Data        string
	Seq         OpenCodeCurrentSeq
	Parts       []OpenCodeCurrentPartRow
}

// OpenCodeCurrentPartRow is one detached session_part row for an assistant
// message. The type column and the type field inside Data agree; Data is the
// encoded assistant content part, with the type column's value filled in when
// the stored object omitted it.
type OpenCodeCurrentPartRow struct {
	MessageID   OpenCodeCurrentMessageID
	Ordinal     int64
	Type        OpenCodeCurrentPartType
	TimeCreated int64
	TimeUpdated int64
	Data        string
}

// OpenCodeCurrentPartDropReason is the closed set of reasons the source read
// refuses one session_part row. A typed reason lets a test and a diagnostic
// agree on the refusal without matching free text; Detail carries the
// row-specific evidence.
type OpenCodeCurrentPartDropReason struct{ value string }

var (
	OpenCodeCurrentPartDropTypeNotText        = OpenCodeCurrentPartDropReason{value: "type_column_not_text"}
	OpenCodeCurrentPartDropTimeCreatedInvalid = OpenCodeCurrentPartDropReason{value: "time_created_not_integer"}
	OpenCodeCurrentPartDropTimeUpdatedInvalid = OpenCodeCurrentPartDropReason{value: "time_updated_not_integer"}
	OpenCodeCurrentPartDropDataNotText        = OpenCodeCurrentPartDropReason{value: "data_column_not_text"}
	OpenCodeCurrentPartDropInvalidType        = OpenCodeCurrentPartDropReason{value: "type_token_invalid"}
	OpenCodeCurrentPartDropUnsupportedType    = OpenCodeCurrentPartDropReason{value: "type_outside_closed_set"}
	OpenCodeCurrentPartDropInvalidJSON        = OpenCodeCurrentPartDropReason{value: "data_not_valid_json"}
	OpenCodeCurrentPartDropNotObject          = OpenCodeCurrentPartDropReason{value: "data_not_object"}
	OpenCodeCurrentPartDropDataTypeNotString  = OpenCodeCurrentPartDropReason{value: "data_type_not_string"}
	OpenCodeCurrentPartDropTypeMismatch       = OpenCodeCurrentPartDropReason{value: "type_column_mismatch"}
	OpenCodeCurrentPartDropContentInvalid     = OpenCodeCurrentPartDropReason{value: "content_invalid"}
)

// AllOpenCodeCurrentPartDropReasons lists every declared refusal reason.
var AllOpenCodeCurrentPartDropReasons = []OpenCodeCurrentPartDropReason{
	OpenCodeCurrentPartDropTypeNotText,
	OpenCodeCurrentPartDropTimeCreatedInvalid,
	OpenCodeCurrentPartDropTimeUpdatedInvalid,
	OpenCodeCurrentPartDropDataNotText,
	OpenCodeCurrentPartDropInvalidType,
	OpenCodeCurrentPartDropUnsupportedType,
	OpenCodeCurrentPartDropInvalidJSON,
	OpenCodeCurrentPartDropNotObject,
	OpenCodeCurrentPartDropDataTypeNotString,
	OpenCodeCurrentPartDropTypeMismatch,
	OpenCodeCurrentPartDropContentInvalid,
}

// String returns the reason token.
func (reason OpenCodeCurrentPartDropReason) String() string { return reason.value }

// IsValid reports whether the reason is one of the declared values.
func (reason OpenCodeCurrentPartDropReason) IsValid() bool {
	for _, declared := range AllOpenCodeCurrentPartDropReasons {
		if declared == reason {
			return true
		}
	}
	return false
}

// OpenCodeCurrentPartDrop records one session_part row the source could not
// hand to the projection. The row is retained in the source but omitted from
// the projection as an accounted omission: the caller records a diagnostic and
// does not certify the capture complete. Type is the raw type token when the
// row named a readable one; otherwise it is empty and the diagnostic says
// unknown.
type OpenCodeCurrentPartDrop struct {
	MessageID OpenCodeRawRowIdentifier
	Ordinal   int64
	Type      string
	Code      OpenCodeGraphDiagnosticCode
	Reason    OpenCodeCurrentPartDropReason
	Detail    string
}

// OpenCodeCurrentPage is a detached bounded current message page.
type OpenCodeCurrentPage struct {
	Messages     []OpenCodeCurrentMessageRow
	DroppedParts []OpenCodeCurrentPartDrop
	Next         *OpenCodeCurrentCursor
}

// OpenCodeLegacyPageSize is a validated, positive legacy source page size.
type OpenCodeLegacyPageSize struct{ value int }

// NewOpenCodeLegacyPageSize validates a requested legacy source page size.
func NewOpenCodeLegacyPageSize(value int) (OpenCodeLegacyPageSize, error) {
	if value <= 0 || value > MaxOpenCodeLegacyPageSize {
		return OpenCodeLegacyPageSize{}, fmt.Errorf("validate OpenCode legacy page size %d failed before source access: the size must be between 1 and the fixed maximum %d, so the read cannot be proven bounded; choose a size within that range", value, MaxOpenCodeLegacyPageSize)
	}
	return OpenCodeLegacyPageSize{value: value}, nil
}

// Value returns the validated integer page size.
func (s OpenCodeLegacyPageSize) Value() int { return s.value }

// OpenCodeLegacySessionID is a validated legacy session identifier.
type OpenCodeLegacySessionID struct{ value string }

// NewOpenCodeLegacySessionID validates a legacy session identifier.
func NewOpenCodeLegacySessionID(value string) (OpenCodeLegacySessionID, error) {
	if err := validateOpenCodeLegacyIdentifier("session", value); err != nil {
		return OpenCodeLegacySessionID{}, err
	}
	return OpenCodeLegacySessionID{value: value}, nil
}

// String returns the validated session identifier.
func (id OpenCodeLegacySessionID) String() string { return id.value }

// OpenCodeLegacyMessageID is a validated legacy message identifier.
type OpenCodeLegacyMessageID struct{ value string }

// NewOpenCodeLegacyMessageID validates a legacy message identifier.
func NewOpenCodeLegacyMessageID(value string) (OpenCodeLegacyMessageID, error) {
	if err := validateOpenCodeLegacyIdentifier("message", value); err != nil {
		return OpenCodeLegacyMessageID{}, err
	}
	return OpenCodeLegacyMessageID{value: value}, nil
}

// String returns the validated message identifier.
func (id OpenCodeLegacyMessageID) String() string { return id.value }

// OpenCodeLegacyPartID is a validated legacy part identifier.
type OpenCodeLegacyPartID struct{ value string }

// NewOpenCodeLegacyPartID validates a legacy part identifier.
func NewOpenCodeLegacyPartID(value string) (OpenCodeLegacyPartID, error) {
	if err := validateOpenCodeLegacyIdentifier("part", value); err != nil {
		return OpenCodeLegacyPartID{}, err
	}
	return OpenCodeLegacyPartID{value: value}, nil
}

// String returns the validated part identifier.
func (id OpenCodeLegacyPartID) String() string { return id.value }

func validateOpenCodeLegacyIdentifier(kind, value string) error {
	if value == "" || strings.TrimSpace(value) != value || strings.IndexByte(value, 0) >= 0 {
		return fmt.Errorf("validate OpenCode legacy %s identifier %q failed before source access: the identifier is empty, has surrounding whitespace, or contains a NUL byte and cannot safely scope a bounded read; use the exact non-empty identifier returned by the source", kind, value)
	}
	return nil
}

// OpenCodeLegacySessionCursor resumes ordered session-ID enumeration.
type OpenCodeLegacySessionCursor struct{ sessionID OpenCodeLegacySessionID }

// NewOpenCodeLegacySessionCursor validates an explicit session cursor.
func NewOpenCodeLegacySessionCursor(sessionID OpenCodeLegacySessionID) (OpenCodeLegacySessionCursor, error) {
	if err := validateOpenCodeLegacyIdentifier("session cursor", sessionID.value); err != nil {
		return OpenCodeLegacySessionCursor{}, err
	}
	return OpenCodeLegacySessionCursor{sessionID: sessionID}, nil
}

// SessionID returns the last session identifier represented by the cursor.
func (c OpenCodeLegacySessionCursor) SessionID() OpenCodeLegacySessionID { return c.sessionID }

// OpenCodeLegacyMessageCursor resumes message ordering by (time_created, id).
type OpenCodeLegacyMessageCursor struct {
	timeCreated int64
	messageID   OpenCodeLegacyMessageID
}

// NewOpenCodeLegacyMessageCursor validates an explicit message cursor.
func NewOpenCodeLegacyMessageCursor(timeCreated int64, messageID OpenCodeLegacyMessageID) (OpenCodeLegacyMessageCursor, error) {
	if err := validateOpenCodeLegacyIdentifier("message cursor", messageID.value); err != nil {
		return OpenCodeLegacyMessageCursor{}, err
	}
	return OpenCodeLegacyMessageCursor{timeCreated: timeCreated, messageID: messageID}, nil
}

// TimeCreated returns the cursor's message creation time.
func (c OpenCodeLegacyMessageCursor) TimeCreated() int64 { return c.timeCreated }

// MessageID returns the cursor's message identifier tie-breaker.
func (c OpenCodeLegacyMessageCursor) MessageID() OpenCodeLegacyMessageID { return c.messageID }

// OpenCodeLegacyPartCursor resumes part ordering by part identifier.
type OpenCodeLegacyPartCursor struct{ partID OpenCodeLegacyPartID }

// NewOpenCodeLegacyPartCursor validates an explicit part cursor.
func NewOpenCodeLegacyPartCursor(partID OpenCodeLegacyPartID) (OpenCodeLegacyPartCursor, error) {
	if err := validateOpenCodeLegacyIdentifier("part cursor", partID.value); err != nil {
		return OpenCodeLegacyPartCursor{}, err
	}
	return OpenCodeLegacyPartCursor{partID: partID}, nil
}

// PartID returns the last part identifier represented by the cursor.
func (c OpenCodeLegacyPartCursor) PartID() OpenCodeLegacyPartID { return c.partID }

// OpenCodeLegacySessionPageRequest requests one bounded session-ID page.
type OpenCodeLegacySessionPageRequest struct {
	PageSize OpenCodeLegacyPageSize
	After    *OpenCodeLegacySessionCursor
}

// OpenCodeLegacyMessagePageRequest requests one bounded page for one session.
type OpenCodeLegacyMessagePageRequest struct {
	SessionID OpenCodeLegacySessionID
	PageSize  OpenCodeLegacyPageSize
	After     *OpenCodeLegacyMessageCursor
}

// OpenCodeLegacySessionPartPageRequest requests every part row of one session in
// part identifier order, so the projection reads a session's parts once and
// partitions them into message parts and orphans in memory.
type OpenCodeLegacySessionPartPageRequest struct {
	SessionID OpenCodeLegacySessionID
	PageSize  OpenCodeLegacyPageSize
	After     *OpenCodeLegacyPartCursor
}

// OpenCodeSessionRecordSelection selects metadata without accepting SQL or a
// table name. Preferred uses V2 when supported; Legacy reads only legacy records.
type OpenCodeSessionRecordSelection uint8

const (
	OpenCodeSessionRecordsPreferred OpenCodeSessionRecordSelection = iota
	OpenCodeSessionRecordsLegacy
)

// OpenCodeSessionRecordPageRequest requests bounded session metadata. Its zero
// selection prefers V2; discovery also pages legacy records in a mixed store.
//
// At most one of SessionID and ParentID is set. SessionID reads exactly that
// row; ParentID pages the rows whose parent link names that session, so a
// caller that has located one session can read the children the database
// records for it. With neither set the whole table is paged.
type OpenCodeSessionRecordPageRequest struct {
	Selection OpenCodeSessionRecordSelection
	PageSize  OpenCodeCurrentPageSize
	After     *OpenCodeSessionRecordCursor
	SessionID *OpenCodeSessionLinkID // Optional exact lookup for captured materialization.
	// ParentID pages the rows whose parent_id names this session. The harness
	// database is external and read-only, and parent_id carries no index
	// upstream, so each page scans that database's session table: a parent with
	// N children costs ceil(N/128) scans per supported session table, and the
	// caller pages to completion. That is a bounded read of the harness source,
	// never a scan of the peasant store.
	ParentID *OpenCodeSessionLinkID
}

// OpenCodeSessionLinkID is a validated identifier from the shared session
// table. It names either a session or its parent.
type OpenCodeSessionLinkID struct{ value string }

// NewOpenCodeSessionLinkID validates one session table identifier.
func NewOpenCodeSessionLinkID(value string) (OpenCodeSessionLinkID, error) {
	if err := validateOpenCodeCurrentToken("session link identifier", value); err != nil {
		return OpenCodeSessionLinkID{}, err
	}
	return OpenCodeSessionLinkID{value: value}, nil
}

// String returns the validated identifier.
func (id OpenCodeSessionLinkID) String() string { return id.value }

// OpenCodeSessionRecordCursor continues session record enumeration after one
// session identifier.
type OpenCodeSessionRecordCursor struct{ sessionID OpenCodeSessionLinkID }

// OpenCodeSessionRecord is one detached session row. ParentID is the zero
// value for a root session. TimeUpdated is the upstream session clock, which
// OpenCode moves on every session mutation, including revert and undo.
// Directory, Title, and TimeCreated carry the session's working directory,
// title, and creation time when the session table exposes them; they stay
// empty for an older layout that lacks those columns.
type OpenCodeSessionRecord struct {
	// ModelVariant is optional native evidence decoded tolerantly from model.
	// It is read independently of whether all attribution columns exist.
	ModelVariant string
	SessionID    OpenCodeSessionLinkID
	ParentID     OpenCodeSessionLinkID
	TimeUpdated  int64
	Directory    string
	Title        string
	TimeCreated  int64
	// The extended record columns are read together only when the session table
	// carries every one of them. An older layout that lacks any of them leaves
	// these fields at their zero value rather than failing the read. Agent labels
	// a subagent session, the token counts and Cost carry the session-level
	// aggregates without folding entries, Version is the harness version, Slug is
	// the display-name fallback, and Revert carries the raw revert marker.
	Agent            string
	TokensInput      int64
	TokensOutput     int64
	TokensReasoning  int64
	TokensCacheRead  int64
	TokensCacheWrite int64
	Cost             float64
	Version          string
	Slug             string
	Revert           string
}

// OpenCodeSessionRecordSkip records one session row the bounded read could not
// decode. Reason explains why the row was dropped and names the row's
// best-effort raw identifier when the identifier itself decoded.
type OpenCodeSessionRecordSkip struct {
	Reason string
}

// OpenCodeSessionTable names the closed set of metadata tables. Its zero
// value means no supported table was selected.
type OpenCodeSessionTable string

const (
	OpenCodeSessionTableLegacy OpenCodeSessionTable = "session"
	OpenCodeSessionTableV2     OpenCodeSessionTable = "session_v2"
)

// OpenCodeSessionRecordPage is a bounded page from the selected metadata table.
// Supported is false without a usable identity column. The default table is selected
// from schema evidence, preferring session_v2 with id as its sole
// primary key. Missing optional columns degrade metadata; an id-only v2 table
// still enumerates existence. Legacy clockless layouts retain their previous
// compatibility behavior. Skipped rows with valid IDs still prove presence.
type OpenCodeSessionRecordPage struct {
	Table     OpenCodeSessionTable
	Supported bool
	HasParent bool
	HasClock  bool
	Records   []OpenCodeSessionRecord
	// PresentSessionIDs names every row on this page whose identifier decoded,
	// including a row whose parent link or clock was dropped. A session that
	// still has a row here exists in OpenCode. Absence from this table alone does
	// not prove absence from another supported table or establish deletion history.
	PresentSessionIDs []OpenCodeSessionLinkID
	Skipped           []OpenCodeSessionRecordSkip
	Next              *OpenCodeSessionRecordCursor
}

// OpenCodeLegacyMessageRow is one detached current row from legacy message.
type OpenCodeLegacyMessageRow struct {
	ID          OpenCodeLegacyMessageID
	SessionID   OpenCodeLegacySessionID
	TimeCreated int64
	TimeUpdated int64
	Data        string
}

// OpenCodeLegacyPartRow is one detached current row from legacy part.
type OpenCodeLegacyPartRow struct {
	ID          OpenCodeLegacyPartID
	MessageID   OpenCodeLegacyMessageID
	SessionID   OpenCodeLegacySessionID
	TimeCreated int64
	TimeUpdated int64
	Data        string
}

// OpenCodeLegacySessionPage is a detached bounded session-ID page.
type OpenCodeLegacySessionPage struct {
	SessionIDs []OpenCodeLegacySessionID
	Next       *OpenCodeLegacySessionCursor
}

// OpenCodeLegacyMessagePage is a detached bounded message page.
type OpenCodeLegacyMessagePage struct {
	Messages []OpenCodeLegacyMessageRow
	Next     *OpenCodeLegacyMessageCursor
}

// OpenCodeRawRowIdentifier is a best-effort identifier read directly from a text
// column of a row the bounded read could not decode. It is deliberately not
// validated, so it stays distinct from the validated identity handles and never
// drives a read; it only names a dropped row in a diagnostic.
type OpenCodeRawRowIdentifier struct{ value string }

// NewOpenCodeRawRowIdentifier wraps a raw column value with no validation.
func NewOpenCodeRawRowIdentifier(value string) OpenCodeRawRowIdentifier {
	return OpenCodeRawRowIdentifier{value: value}
}

// String returns the raw identifier text, which may be empty.
func (r OpenCodeRawRowIdentifier) String() string { return r.value }

// IsEmpty reports whether the source column was absent or not text.
func (r OpenCodeRawRowIdentifier) IsEmpty() bool { return r.value == "" }

// OpenCodeOrphanPartDrop records one part row the bounded read could not decode
// into a typed row. PartID and MessageID are the row's best-effort raw
// identifiers, read directly from the text columns even when the rest of the
// row does not decode; either is empty when its column is not text. Reason
// explains why the row was dropped. The read always drops such a row rather
// than failing; the caller decides whether the drop is tolerable, because a
// part whose message is present is a session failure, not an orphan.
type OpenCodeOrphanPartDrop struct {
	PartID    OpenCodeRawRowIdentifier
	MessageID OpenCodeRawRowIdentifier
	Reason    string
}

// OpenCodeLegacyPartPage is a detached bounded part page. Dropped is populated
// only by the orphan read and names orphan rows that could not be decoded.
type OpenCodeLegacyPartPage struct {
	Parts   []OpenCodeLegacyPartRow
	Dropped []OpenCodeOrphanPartDrop
	Next    *OpenCodeLegacyPartCursor
}

// OpenCodeSQLiteSourcePath is an absolute path to an OpenCode-owned SQLite
// database. Construct paths with NewOpenCodeSQLiteSourcePath so the source
// opener never interprets a caller-supplied SQLite URI.
type OpenCodeSQLiteSourcePath struct {
	path string
}

// NewOpenCodeSQLiteSourcePath validates an OpenCode SQLite source path without
// opening or otherwise inspecting the source.
func NewOpenCodeSQLiteSourcePath(path string) (OpenCodeSQLiteSourcePath, error) {
	if path == "" {
		return OpenCodeSQLiteSourcePath{}, fmt.Errorf("validate OpenCode SQLite source path failed before opening the source: the path is empty, so no database location can be identified; supply an absolute path to a synthetic or explicitly selected OpenCode database")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return OpenCodeSQLiteSourcePath{}, fmt.Errorf("validate OpenCode SQLite source path %q failed before opening the source: the path contains a NUL byte and cannot name a filesystem entry; no database was accessed; supply an absolute filesystem path without control bytes", path)
	}
	if !filepath.IsAbs(path) {
		return OpenCodeSQLiteSourcePath{}, fmt.Errorf("validate OpenCode SQLite source path %q failed before opening the source: relative paths depend on process state and could select the wrong database; no database was accessed; resolve the path to an absolute location first", path)
	}

	return OpenCodeSQLiteSourcePath{path: filepath.Clean(path)}, nil
}

// String returns the validated filesystem path. It is not a SQLite URI.
func (p OpenCodeSQLiteSourcePath) String() string {
	return p.path
}

// OpenCodeSQLiteDeadlineClock creates bounded operation contexts. Tests can
// provide a controlled implementation; production uses the system clock.
type OpenCodeSQLiteDeadlineClock interface {
	WithTimeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

// OpenCodeSQLiteSourceOptions contains validated source timing policy.
// Construct options with DefaultOpenCodeSQLiteSourceOptions or
// NewOpenCodeSQLiteSourceOptions.
type OpenCodeSQLiteSourceOptions struct {
	busyTimeout            time.Duration
	queryTimeout           time.Duration
	clock                  OpenCodeSQLiteDeadlineClock
	cancellationCheckpoint openCodeSQLiteCancellationCheckpoint
	openConnection         openCodeSQLiteConnectionOpener
	readSnapshot           bool // private materialization-only read transaction
}

// openCodeSQLiteConnectionOpener remains package-private so production callers
// cannot replace the restrictive source connection with an arbitrary executor.
// It exists solely to prove the one-connection lifecycle against the same
// production opener path used by Catalog and page reads.
type openCodeSQLiteConnectionOpener func(string, ...sqlite.OpenFlags) (*sqlite.Conn, error)

type openCodeSQLiteCancellationCheckpoint interface {
	AfterPendingRow(context.Context, openCodeCurrentPendingPageState) error
}

type openCodeCurrentPendingPageState struct {
	row   OpenCodeCurrentMessageRow
	count int
}

type contextOpenCodeSQLiteCancellationCheckpoint struct{}

func (contextOpenCodeSQLiteCancellationCheckpoint) AfterPendingRow(ctx context.Context, _ openCodeCurrentPendingPageState) error {
	return ctx.Err()
}

// DefaultOpenCodeSQLiteSourceOptions returns the bounded production policy.
func DefaultOpenCodeSQLiteSourceOptions() OpenCodeSQLiteSourceOptions {
	return OpenCodeSQLiteSourceOptions{
		busyTimeout:            defaultOpenCodeSQLiteBusyTimeout,
		queryTimeout:           defaultOpenCodeSQLiteQueryTimeout,
		clock:                  systemOpenCodeSQLiteDeadlineClock{},
		cancellationCheckpoint: contextOpenCodeSQLiteCancellationCheckpoint{},
		openConnection:         sqlite.OpenConn,
	}
}

// NewOpenCodeSQLiteSourceOptions validates an explicit timing policy.
func NewOpenCodeSQLiteSourceOptions(
	busyTimeout time.Duration,
	queryTimeout time.Duration,
	clock OpenCodeSQLiteDeadlineClock,
) (OpenCodeSQLiteSourceOptions, error) {
	options := OpenCodeSQLiteSourceOptions{
		busyTimeout:            busyTimeout,
		queryTimeout:           queryTimeout,
		clock:                  clock,
		cancellationCheckpoint: contextOpenCodeSQLiteCancellationCheckpoint{},
		openConnection:         sqlite.OpenConn,
	}
	if err := options.validate(); err != nil {
		return OpenCodeSQLiteSourceOptions{}, err
	}
	return options, nil
}

func (o OpenCodeSQLiteSourceOptions) validate() error {
	if o.busyTimeout <= 0 {
		return fmt.Errorf("validate OpenCode SQLite source options failed before opening the source: busy timeout %s is not positive, so lock waits would be unbounded or disabled; use a positive timeout no longer than the query timeout", o.busyTimeout)
	}
	if o.queryTimeout <= 0 {
		return fmt.Errorf("validate OpenCode SQLite source options failed before opening the source: query timeout %s is not positive, so source reads would not have a policy deadline; use a positive bounded timeout", o.queryTimeout)
	}
	if o.busyTimeout > o.queryTimeout {
		return fmt.Errorf("validate OpenCode SQLite source options failed before opening the source: busy timeout %s exceeds query timeout %s, so lock waiting could outlive the read operation; reduce the busy timeout to the query timeout or less", o.busyTimeout, o.queryTimeout)
	}
	if o.clock == nil {
		return fmt.Errorf("validate OpenCode SQLite source options failed before opening the source: deadline clock is nil, so bounded reads cannot create cancellation contexts; provide a clock or use DefaultOpenCodeSQLiteSourceOptions")
	}
	if o.cancellationCheckpoint == nil {
		return fmt.Errorf("validate OpenCode SQLite source options failed before opening the source: cancellation checkpoint is nil, so a context ending after row decode could escape the atomic-page lifecycle; use a source options constructor with the default context checkpoint")
	}
	if o.openConnection == nil {
		return fmt.Errorf("validate OpenCode SQLite source options failed before opening the source: connection opener is nil, so the single restrictive source lifecycle cannot be created; use DefaultOpenCodeSQLiteSourceOptions or NewOpenCodeSQLiteSourceOptions")
	}
	return nil
}

type systemOpenCodeSQLiteDeadlineClock struct{}

func (systemOpenCodeSQLiteDeadlineClock) WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, timeout)
}

// OpenCodePayloadSize is one session's payload cost, read without reading the
// payloads themselves. Rows is the number of payload-bearing rows the session
// carries (legacy part rows, or current message rows), and Bytes is the summed
// byte length of their data columns. The preview reads it before materializing
// so it can bound an especially long session. SQLite computes LENGTH from a
// record header, so this read never loads the payloads into memory.
type OpenCodePayloadSize struct {
	Rows  int64
	Bytes int64
}

// OpenCodeSQLiteSource exposes bounded, detached catalog and transcript
// pages plus bounded cleanup. It deliberately provides no raw connection, SQL,
// arguments, transactions, query kinds, table names, writable surfaces, or
// callbacks.
type OpenCodeSQLiteSource interface {
	Catalog(context.Context) (OpenCodeSchemaEvidence, error)
	CurrentSessionIDs(context.Context, OpenCodeCurrentSessionPageRequest) (OpenCodeCurrentSessionPage, error)
	LegacySessionIDs(context.Context, OpenCodeLegacySessionPageRequest) (OpenCodeLegacySessionPage, error)
	CurrentFreshnessBySession(context.Context) (map[string]time.Time, error)
	LegacyFreshnessBySession(context.Context) (map[string]time.Time, error)
	LegacyMessages(context.Context, OpenCodeLegacyMessagePageRequest) (OpenCodeLegacyMessagePage, error)
	LegacySessionParts(context.Context, OpenCodeLegacySessionPartPageRequest) (OpenCodeLegacyPartPage, error)
	LegacySessionPayloadSize(context.Context, OpenCodeLegacySessionID) (OpenCodePayloadSize, error)
	CurrentSessionPayloadSize(context.Context, OpenCodeCurrentSessionID) (OpenCodePayloadSize, error)
	SessionRecords(context.Context, OpenCodeSessionRecordPageRequest) (OpenCodeSessionRecordPage, error)
	ProjectAttribution(context.Context) (OpenCodeProjectAttribution, error)
	EventSequenceBySession(context.Context) (OpenCodeEventSequence, error)
	MaxEventSeq(context.Context, OpenCodeSessionLinkID) (OpenCodeSessionSeq, error)
	CurrentMessages(context.Context, OpenCodeCurrentPageRequest) (OpenCodeCurrentPage, error)
	CurrentSessionHasSubstantive(context.Context, OpenCodeCurrentSessionID) (bool, error)
	Close(context.Context) error
}

// OpenCodeForkBoundaryType is the closed set of native session_v2 fork
// boundary kinds. "before" copies the source rows before the named message;
// "through" copies the source rows through the named message.
type OpenCodeForkBoundaryType string

const (
	OpenCodeForkBoundaryBefore  OpenCodeForkBoundaryType = "before"
	OpenCodeForkBoundaryThrough OpenCodeForkBoundaryType = "through"
)

// OpenCodeForkEvidence is the native fork pointer one session_v2 row carries:
// the source session plus the source message that bounds the copied prefix.
// BoundaryMessageID is the native source message identity; the caller resolves
// it to a sequence in the source session before building a proof.
type OpenCodeForkEvidence struct {
	SourceSessionID   OpenCodeSessionLinkID
	BoundaryType      OpenCodeForkBoundaryType
	BoundaryMessageID string
}

// OpenCodeForkEvidenceSource is the optional native fork read. A source that
// does not implement it simply has no native fork evidence; a malformed row
// reports absence rather than guessing a relationship.
type OpenCodeForkEvidenceSource interface {
	SessionForkEvidence(context.Context, OpenCodeSessionLinkID) (OpenCodeForkEvidence, bool, error)
}

// OpenCodeEventSequence is the newest event sequence per session, read once from
// the event_sequence table. Present is false when the table is absent, so the
// caller falls back to the per-session MAX(seq) seek. BySession maps a session
// identifier to its newest sequence.
type OpenCodeEventSequence struct {
	Present   bool
	BySession map[string]int64
}

// OpenCodeSessionSeq is one session's newest event sequence read from the event
// table by the fallback seek. Present is false when the session has no event
// rows, so the caller keeps the clock-only signal for it.
type OpenCodeSessionSeq struct {
	Present bool
	Seq     int64
}

// OpenCodeProjectID is a validated identifier from the project table. It keeps
// the project surface off bare strings so a raw value never drives a read.
type OpenCodeProjectID struct{ value string }

// NewOpenCodeProjectID validates one project identifier.
func NewOpenCodeProjectID(value string) (OpenCodeProjectID, error) {
	if err := validateOpenCodeCurrentToken("project identifier", value); err != nil {
		return OpenCodeProjectID{}, err
	}
	return OpenCodeProjectID{value: value}, nil
}

// String returns the validated identifier.
func (id OpenCodeProjectID) String() string { return id.value }

// OpenCodeProjectRecord is one row of the project table. Worktree is the
// project's canonical root path and Name is its display name, which OpenCode may
// leave empty. VCS names the version-control kind. Only the columns the read
// allowlist permits are carried.
type OpenCodeProjectRecord struct {
	ID       OpenCodeProjectID
	Worktree string
	VCS      string
	Name     string
}

// OpenCodeProjectDirectoryRecord maps one directory to its project. Type is the
// directory kind, for example git_worktree for a linked worktree of the project.
type OpenCodeProjectDirectoryRecord struct {
	ProjectID OpenCodeProjectID
	Directory string
	Type      string
}

// OpenCodeProjectAttribution is the project and directory catalog read once per
// database. ProjectsPresent and DirectoriesPresent are false when the
// corresponding table or its required columns are absent, so an older layout
// yields no project attribution and discovery keeps its git resolution.
type OpenCodeProjectAttribution struct {
	ProjectsPresent    bool
	DirectoriesPresent bool
	Projects           []OpenCodeProjectRecord
	Directories        []OpenCodeProjectDirectoryRecord
}
