package store

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

var _ ingest.PublicationInputReader = (*Store)(nil)
var _ ingest.PublicationCaptureStore = (*Store)(nil)

// stampMetadataConversationTurnCount replaces the served metadata's turn
// counts with the store's two stored counts and re-signs the document, so an
// envelope that carries the repaired counts still validates against its own
// integrity digest. Both are stamped unconditionally from the stored row. The
// stored capture document keeps the adapter's raw count.
func stampMetadataConversationTurnCount(metadata *schema.UnifiedMetadata, stats CapturedStats) {
	wire := capturedStatsToWire(stats)
	metadata.Stats.TurnCount = wire.TurnCount
	metadata.Stats.ConversationTurnCount = wire.ConversationTurnCount
	metadata.MetadataHash = schema.ComputeMetadataHash(metadata)
}

func publicationRepairError(reason string) error {
	return fmt.Errorf("store: %s during publication metadata capture/read; publication is held to avoid mixing source evidence; run peasant ingest with stored sources and retry", reason)
}

// publicationSessionMissingError is the publication read's refusal of a
// session the store does not hold. It keeps the repair message, and it is
// ErrSessionNotFound, so a caller tells a missing session from a damaged
// capture without reading the message.
type publicationSessionMissingError struct{}

func (publicationSessionMissingError) Error() string {
	return publicationRepairError("session is missing from database").Error()
}

func (publicationSessionMissingError) Is(target error) bool { return target == ErrSessionNotFound }

// Bulk discovery uses the same integrity rules without acquiring a connection
// per session. A damaged capture is selected for normal-ingest repair.
func publicationLocationSnapshotValid(stmt *sqlite.Stmt) bool {
	var m schema.UnifiedMetadata
	kind, err := ingest.NewCWDProvenanceKind(stmt.ColumnText(14))
	if err != nil || json.Unmarshal([]byte(stmt.ColumnText(10)), &m) != nil || validateCaptureMetadata(&m, kind) != nil {
		return false
	}
	parent, remote := "", ""
	if m.ParentUUID != nil {
		parent = string(*m.ParentUUID)
	}
	if m.Git.Remote != nil {
		remote = *m.Git.Remote
	}
	return string(m.SessionID) == stmt.ColumnText(0) && string(m.HostSlug) == stmt.ColumnText(1) && parent == stmt.ColumnText(2) && string(m.Project.Hash) == stmt.ColumnText(5) && ingest.NormalizeRemoteForMatch(remote) == ingest.NormalizeRemoteForMatch(stmt.ColumnText(7)) && m.MetadataHash == stmt.ColumnText(11) && m.ContentHash == stmt.ColumnText(12) && m.CWD == stmt.ColumnText(13)
}

func validateCaptureMetadata(m *schema.UnifiedMetadata, kind ingest.CWDProvenanceKind) error {
	if _, err := ingest.NewCWDProvenanceKind(string(kind)); err != nil {
		return err
	}
	// The capture rule is defined once, in the ingest pipeline, and enforced on
	// this side by the same function: the pipeline only ever offers a snapshot
	// the rule accepts, so a refusal here is a genuine disagreement rather than
	// a snapshot the caller could not certify.
	if err := ingest.ValidatePublicationCaptureSnapshot(m, kind); err != nil {
		return publicationRepairError(err.Error())
	}
	return nil
}

// Validate source evidence before any dimensions or session facts change.
// Project attribution may transition with the adapter's tracked project repair.
func validatePublicationCapture(entry ingest.StoreEntry) error {
	m := entry.Metadata
	if err := validateCaptureMetadata(m, entry.CWDProvenance); err != nil {
		return err
	}
	if entry.Session.SessionID != "" && entry.Session.SessionID != m.SessionID {
		return publicationRepairError("discovered and captured session identities disagree")
	}
	return nil
}

// Validate the resulting relation inside the same transaction as the upsert,
// before publishing its capture revision. Receipts are not changed by ingest.
// The shared host dimension retains its first remote spelling; compare remote
// identity like ingest does, without discarding the capture's source spelling.
//
// Independently admitted Codex/OpenCode orphans store a nil FK cache while
// their managed metadata keeps the logical ParentUUID. A stored empty parent
// with a logical parent that names no stored session is the valid orphan
// state, not a mismatch; the old read origin and relationships remain
// canonical and are never inferred from the nil.
func validateStoredPublicationCapture(conn *sqlite.Conn, entry ingest.StoreEntry) error {
	m := entry.Metadata
	var storedParent, storedProject, storedSlug, storedRemote string
	if err := sqlitex.ExecuteTransient(conn, `SELECT s.project_hash, COALESCE(s.parent_id,''), h.host_slug, COALESCE(h.git_remote,'')
FROM sessions s JOIN host_slugs h ON h.opaque_id=s.opaque_host_id WHERE s.session_id=?`, &sqlitex.ExecOptions{
		Args: []any{string(m.SessionID)}, ResultFunc: func(stmt *sqlite.Stmt) error {
			storedProject, storedParent, storedSlug, storedRemote = stmt.ColumnText(0), stmt.ColumnText(1), stmt.ColumnText(2), stmt.ColumnText(3)
			return nil
		},
	}); err != nil {
		return err
	}
	parent, remote := "", ""
	if m.ParentUUID != nil {
		parent = string(*m.ParentUUID)
	}
	if m.Git.Remote != nil {
		remote = *m.Git.Remote
	}
	if storedProject == string(m.Project.Hash) && storedSlug == string(m.HostSlug) && ingest.NormalizeRemoteForMatch(storedRemote) == ingest.NormalizeRemoteForMatch(remote) {
		if storedParent == parent {
			return nil
		}
		// For an independently admitted child the FK cache is nullable
		// availability, not the durable relation. Missing, unselected,
		// unavailable, self-parent, cyclic and failed targets all resolve to a
		// nil cache while the managed metadata keeps the logical ParentUUID, so
		// an empty stored cache with a named logical parent is the valid
		// orphan state. A populated cache that disagrees is still a mismatch
		// that holds publication, and the old read origin and relationships
		// remain canonical rather than being inferred from the nil.
		if storedParent == "" && parent != "" && ingest.IndependentAdmissionHarness(m.ModelHarness) {
			return nil
		}
	}
	return publicationRepairError("captured metadata disagrees with stored attribution")
}

// publicationCaptureSnapshot is the capture state as it stood BEFORE a session
// upsert. It must be read first: the upsert names every column the v51 trigger
// watches, so the trigger clears the indexed binding and the recovered
// provenance on every write, and the post-upsert row can no longer say whether
// a session fact actually changed.
//
// It deliberately carries no index binding. Nothing on this path may read or
// re-state one: the binding is the index writer's success evidence.
type publicationCaptureSnapshot struct {
	Found         bool
	Revision      int64
	MetadataHash  string
	ContentHash   string
	SchemaVersion int
	CWD           string
	CWDProvenance string
}

func readPublicationCaptureSnapshot(conn *sqlite.Conn, id ingest.SessionID) (snapshot publicationCaptureSnapshot, err error) {
	err = sqlitex.ExecuteTransient(conn, `SELECT s.publication_capture_revision,
 COALESCE(s.session_cwd,''),s.cwd_provenance_kind,p.capture_revision,p.schema_version,p.metadata_hash,p.content_hash
 FROM sessions s JOIN session_publication_metadata p ON p.session_id=s.session_id WHERE s.session_id=?`, &sqlitex.ExecOptions{
		Args: []any{string(id)}, ResultFunc: func(stmt *sqlite.Stmt) error {
			// A snapshot only describes a capture the session actually carries.
			if stmt.ColumnInt64(0) != stmt.ColumnInt64(3) {
				return nil
			}
			snapshot = publicationCaptureSnapshot{
				Found: true, Revision: stmt.ColumnInt64(0),
				CWD: stmt.ColumnText(1), CWDProvenance: stmt.ColumnText(2),
				SchemaVersion: stmt.ColumnInt(4), MetadataHash: stmt.ColumnText(5), ContentHash: stmt.ColumnText(6),
			}
			return nil
		},
	})
	if err != nil {
		return publicationCaptureSnapshot{}, fmt.Errorf("store: read publication capture for session %s before its metadata upsert: %w; nothing was changed; restore database access and retry ingest", id, err)
	}
	return snapshot, nil
}

// unchangedCapture reports that this write re-states exactly the capture the
// session already carried. Only the metadata digest, the transcript digest, the
// schema version and the recovered working directory decide it; each session
// column the trigger watches is derived from that same metadata, so an
// identical digest means no watched fact moved.
//
// Whether the INDEX has caught up is deliberately not part of it. An unchanged
// session keeps its capture revision whether or not its index write succeeded,
// because requiring the binding here would judge a session "changed" on its
// second unchanged re-ingest -- the first having cleared the binding -- and the
// revision climb would resume for exactly the sessions whose index write is
// held or failing, which are the ones that can least afford it.
func (snapshot publicationCaptureSnapshot) unchangedCapture(entry ingest.StoreEntry) bool {
	return snapshot.sameMetadata(entry) && snapshot.CWDProvenance == string(entry.CWDProvenance)
}

func (snapshot publicationCaptureSnapshot) sameMetadata(entry ingest.StoreEntry) bool {
	m := entry.Metadata
	return snapshot.Found && snapshot.Revision > 0 &&
		snapshot.MetadataHash == m.MetadataHash && snapshot.ContentHash == m.ContentHash &&
		snapshot.SchemaVersion == m.SchemaVersion && snapshot.CWD == m.CWD
}

// persistActivationPublicationCapture records the certified publication-capture
// agreement for one index write in the caller's transaction and reports whether
// a capture was recorded. A kind the caller could not certify is not a capture:
// it records nothing, so the ingest proceeds and the stored provenance is left
// exactly as it was. Any other disagreement refuses the whole write, so a
// half-bound state is never committed.
//
// An index write reads the stored copy, which cannot lead to a folder the way the
// harness's own files do. While the metadata is the one already captured, the
// recorded provenance stays.
func persistActivationPublicationCapture(conn *sqlite.Conn, sessionID ingest.SessionID, capture *ingest.PublicationCaptureWrite) (int64, bool, error) {
	kind := capture.CWDProvenance
	if kind == "" || kind == ingest.CWDNotRecovered {
		return 0, false, nil
	}
	entry := ingest.StoreEntry{
		Metadata:      &capture.Metadata,
		CWDProvenance: kind,
		Session:       ingest.DiscoveredSession{SessionID: sessionID},
	}
	if err := validatePublicationCapture(entry); err != nil {
		return 0, false, err
	}
	if err := validateStoredPublicationCapture(conn, entry); err != nil {
		return 0, false, err
	}
	prior, err := readPublicationCaptureSnapshot(conn, sessionID)
	if err != nil {
		return 0, false, err
	}
	if recorded := ingest.CWDProvenanceKind(prior.CWDProvenance); recorded != ingest.CWDNotRecovered && prior.sameMetadata(entry) {
		entry.CWDProvenance = recorded
	}
	revision, err := persistPublicationCapture(conn, entry, prior)
	if err != nil {
		return 0, false, err
	}
	return revision, true, nil
}

func persistPublicationCapture(conn *sqlite.Conn, entry ingest.StoreEntry, prior publicationCaptureSnapshot) (int64, error) {
	m := entry.Metadata
	body, err := json.Marshal(m)
	if err != nil {
		return 0, publicationRepairError("metadata cannot be encoded")
	}
	var revision int64
	if prior.unchangedCapture(entry) {
		// Re-ingesting an unchanged session is not a new capture. Allocating a
		// revision here would leave the index stamp one behind on every single
		// harvest, so the session could never be published again: the stamp can
		// never catch a number that moves each time it is read. Re-state the
		// capture the upsert's trigger just cleared, at its own revision.
		//
		// The index binding is NOT re-stated. This is a metadata transaction,
		// and the binding is the index writer's success evidence: only a
		// successful index write may certify one. Re-binding here would report
		// a held or refused reindex as publishable, which is fabricated
		// success. The binding comes back when the index writer re-stamps it.
		revision = prior.Revision
		if err = sqlitex.ExecuteTransient(conn, `UPDATE sessions SET session_cwd=?, cwd_provenance_kind=?,
 publication_capture_revision=? WHERE session_id=?`, &sqlitex.ExecOptions{
			Args: []any{m.CWD, string(entry.CWDProvenance), revision, string(m.SessionID)},
		}); err != nil {
			return 0, fmt.Errorf("store: restore unchanged publication capture; transaction rolled back, retry ingest: %w", err)
		}
	} else {
		err = sqlitex.ExecuteTransient(conn, `UPDATE sessions SET session_cwd=?, cwd_provenance_kind=?,
 publication_capture_revision=publication_capture_revision+1 WHERE session_id=? RETURNING publication_capture_revision`, &sqlitex.ExecOptions{
			Args:       []any{m.CWD, string(entry.CWDProvenance), string(m.SessionID)},
			ResultFunc: func(stmt *sqlite.Stmt) error { revision = stmt.ColumnInt64(0); return nil },
		})
		if err != nil {
			return 0, fmt.Errorf("store: allocate publication capture revision; transaction rolled back, retry ingest: %w", err)
		}
	}
	// The snapshot is rewritten on BOTH paths. The digest that decided the
	// restore covers the metadata but not its redaction record or derivation
	// time, so re-serialising is what keeps the stored snapshot equal to the
	// metadata this ingest actually captured, at whichever revision it carries.
	err = sqlitex.ExecuteTransient(conn, `INSERT INTO session_publication_metadata
 (session_id,capture_revision,schema_version,metadata_json,metadata_hash,content_hash,captured_at)
 VALUES (?,?,?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET
 capture_revision=excluded.capture_revision,schema_version=excluded.schema_version,metadata_json=excluded.metadata_json,
 metadata_hash=excluded.metadata_hash,content_hash=excluded.content_hash,captured_at=excluded.captured_at`, &sqlitex.ExecOptions{
		Args: []any{string(m.SessionID), revision, m.SchemaVersion, string(body), m.MetadataHash, m.ContentHash, time.Now().UnixMilli()},
	})
	if err != nil {
		return 0, fmt.Errorf("store: persist publication snapshot; transaction rolled back, retry ingest: %w", err)
	}
	return revision, nil
}

func checkPublicationIndexRevision(conn *sqlite.Conn, id ingest.SessionID, expected int64) error {
	if expected == 0 {
		return nil
	}
	var current int64
	err := sqlitex.ExecuteTransient(conn, `SELECT s.publication_capture_revision FROM sessions s
 JOIN session_publication_metadata p ON p.session_id=s.session_id AND p.capture_revision=s.publication_capture_revision
 WHERE s.session_id=? AND s.cwd_provenance_kind!='not_recovered'`, &sqlitex.ExecOptions{
		Args: []any{string(id)}, ResultFunc: func(stmt *sqlite.Stmt) error { current = stmt.ColumnInt64(0); return nil },
	})
	if err != nil {
		return err
	}
	if expected < 0 {
		return publicationRepairError("stale index capture revision; existing entries were not changed")
	}
	// No current capture means there is nothing this write could race: the
	// session's counter advanced past a capture that no longer exists. The
	// entries are written, and the binding predicate, which needs the capture
	// row, leaves publication held until a capture exists again.
	if current == 0 {
		return nil
	}
	if current != expected {
		return publicationRepairError("stale index capture revision; existing entries were not changed")
	}
	return nil
}

func stampPublicationIndex(conn *sqlite.Conn, id ingest.SessionID, revision int64) error {
	return sqlitex.ExecuteTransient(conn, `UPDATE sessions SET indexed_publication_capture_revision=? WHERE session_id=?`, &sqlitex.ExecOptions{Args: []any{revision, string(id)}})
}

// LoadPublicationInput reads recorded capture evidence for ingest/repair and
// diagnostics. Publication consumers use WithCommittedPublicationInput instead,
// which includes the current generation's derived facts. This capture-only read
// takes one deferred read transaction. Every constituent
// reader uses this same connection, including extension rows and current metrics.
// Missing/unsupported captures return needs_ingest. Corrupt or conflicting
// evidence returns an error, never an approximation or a filesystem fallback.
func (s *Store) LoadPublicationInput(ctx context.Context, id ingest.SessionID) (bundle ingest.PublicationInputBundle, err error) {
	bundle.Readiness = ingest.PublicationNeedsIngest
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return bundle, err
	}
	defer s.pool.Put(conn)
	end := sqlitex.Transaction(conn)
	defer end(&err)
	return s.loadPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{})
}

// loadPublicationInputOnConn reads capture evidence and content on the caller's
// transaction, so the committed-generation reader can include them in its read.
func (s *Store) loadPublicationInputOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, selection ingest.SessionReadSelection) (bundle ingest.PublicationInputBundle, err error) {
	bundle.Readiness = ingest.PublicationNeedsIngest
	defer func() {
		if err != nil {
			bundle.Readiness = ingest.PublicationNeedsIngest
			bundle.Entries = nil
		}
	}()
	found := false
	err = sqlitex.ExecuteTransient(conn, publicationMetadataSelect+` WHERE s.session_id=?`, &sqlitex.ExecOptions{
		Args: []any{string(id)}, ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			var scanErr error
			bundle, scanErr = scanPublicationMetadata(stmt, id, selection.LastGood)
			return scanErr
		},
	})
	if err != nil {
		return bundle, err
	}
	if !found {
		return bundle, publicationSessionMissingError{}
	}
	if bundle.Readiness != ingest.PublicationReady {
		return bundle, nil
	}
	if err = s.ValidateIndexFormatsOnConn(conn, []schema.SessionID{id}); err != nil {
		return bundle, err
	}
	if err = sqlitex.ExecuteTransient(conn, `SELECT `+sqlRecordedDirectory+` FROM sessions s JOIN projects p ON p.project_hash=s.project_hash WHERE s.session_id=?`, &sqlitex.ExecOptions{Args: []any{string(id)}, ResultFunc: func(stmt *sqlite.Stmt) error { bundle.ProjectPath = stmt.ColumnText(0); return nil }}); err != nil {
		return bundle, err
	}
	bundle.Entries, bundle.ContentCapture, err = loadFullSessionEntriesOnConn(ctx, conn, id, 0)
	if err != nil {
		return bundle, err
	}
	if bundle.ContentCapture.SessionID != id || bundle.ContentCapture.PublicationCaptureRevision != bundle.CaptureRevision {
		return bundle, publicationRepairError("full content identity or publication revision disagrees with eligible metadata")
	}
	// The published metadata part must agree with the served detail: both read
	// the one stored conversation count, never the raw capture document.
	if stats, statsErr := readCapturedStatsOnConn(conn, id); statsErr == nil {
		stampMetadataConversationTurnCount(&bundle.Metadata, stats)
	} else if !errors.Is(statsErr, ErrNoCapturedStats) {
		return bundle, statsErr
	}
	metrics, err := getMetricsOnConn(conn, id)
	if err != nil {
		return bundle, err
	}
	if metrics != nil {
		quality := metrics.QualityMetrics
		bundle.Quality = &quality
	}
	bundle.Associations = make([]schema.PublishedAssociation, 0)
	err = sqlitex.ExecuteTransient(conn, sqlListCurrentSessionCommitAssociations, &sqlitex.ExecOptions{
		Args: []any{string(id)}, ResultFunc: func(stmt *sqlite.Stmt) error {
			association, scanErr := scanSessionCommitAssociation(stmt)
			if scanErr != nil {
				return scanErr
			}
			bundle.Associations = append(bundle.Associations, schema.PublishedAssociation{ID: association.ID, ObservedCommitHash: association.ObservedCommitHash})
			return nil
		},
	})
	return bundle, err
}

const publicationMetadataSelect = `SELECT s.project_hash,s.session_origin,s.publication_capture_revision,
 s.indexed_publication_capture_revision,COALESCE(s.session_cwd,''),s.cwd_provenance_kind,
 COALESCE(s.parent_id,''),h.host_slug,COALESCE(h.git_remote,''),
 p.capture_revision,p.schema_version,p.metadata_json,p.metadata_hash,p.content_hash,s.session_id,
 c.status,c.full_capture_sha256,c.publication_capture_revision,COALESCE(c.failure_code,''),COALESCE(c.capture_format,''),
 s.latest_attempt_generation_id
 FROM sessions s JOIN host_slugs h ON h.opaque_id=s.opaque_host_id
 LEFT JOIN session_publication_metadata p ON p.session_id=s.session_id
 LEFT JOIN session_content_captures c ON c.session_id=s.session_id`

// Both the full bundle and list projection validate exactly the same evidence.
//
// A session with a latest attempt is refused while the attempt is
// pending: publishing would certify the newer incomplete preview as the
// session. allowLatestAttempt is set only by an explicit last-good read, which
// answers for the last-good authority instead and therefore clears the flag.
func scanPublicationMetadata(stmt *sqlite.Stmt, id ingest.SessionID, allowLatestAttempt bool) (bundle ingest.PublicationInputBundle, err error) {
	bundle, err = scanPublicationMetadataProof(stmt, id)
	eligible, captureErr := publicationContentEligible(stmt, 15, bundle.CaptureRevision)
	if err != nil || captureErr != nil || !eligible {
		bundle.Readiness = ingest.PublicationNeedsIngest
	}
	if bundle.LatestAttemptPending {
		if allowLatestAttempt {
			bundle.LatestAttemptPending = false
		} else {
			bundle.Readiness = ingest.PublicationNeedsIngest
		}
	}
	if err == nil {
		err = captureErr
	}
	return bundle, err
}

// readableMetadataSchemaVersions is the set form of the versions this build
// reads as current. Publication readiness compares a stored capture's version
// against this set, not against the current version exactly, so a declared
// refresh-free schema bump does not make every stored capture read as needing a
// re-ingest.
var readableMetadataSchemaVersions = func() map[int]bool {
	versions := ingest.ReadableMetadataSchemaVersions()
	set := make(map[int]bool, len(versions))
	for _, version := range versions {
		set[version] = true
	}
	return set
}()

// publicationContentCertificate reads the full-content certificate the writer
// derived from the stored entries. It does not verify the payload: complete
// readers still validate the stored content against its proof before serving it.
// Both readiness queries select the same five capture columns in this order:
// status, full-capture proof, publication revision, failure code, capture format.
// Judging that certificate through PublishableWithOmissions keeps the decision
// identical to the content reader and writer, including accounted omissions.
func publicationContentCertificate(stmt *sqlite.Stmt, offset int) (bool, int64, error) {
	if stmt.ColumnType(offset) == sqlite.TypeNull {
		return false, 0, nil
	}
	status, err := ingest.NewContentCaptureStatus(stmt.ColumnText(offset))
	if err != nil {
		return false, 0, publicationRepairError("invalid full content capture status")
	}
	hash := stmt.ColumnText(offset + 1)
	if hash != "" || status == ingest.ContentCaptureComplete {
		decoded, decodeErr := hex.DecodeString(hash)
		if decodeErr != nil || len(decoded) != 32 {
			return false, 0, publicationRepairError("malformed full content SHA-256 proof")
		}
	}
	contentRevision := stmt.ColumnInt64(offset + 2)
	if contentRevision < 0 {
		return false, 0, publicationRepairError("negative full content publication revision")
	}
	// An unrecognized code or format fails CLOSED: readiness acts on these
	// values, so a state this build cannot name must never read as publishable.
	code, err := ingest.NewContentCaptureFailureCode(stmt.ColumnText(offset + 3))
	if err != nil {
		return false, 0, publicationRepairError("invalid full content capture failure code")
	}
	format, err := ingest.NewContentCaptureFormat(stmt.ColumnText(offset + 4))
	if err != nil {
		return false, 0, publicationRepairError("invalid full content capture format")
	}
	capture := ingest.SessionContentCapture{Status: status, FailureCode: code, CaptureFormat: format}
	// A publishable capture that is not complete still needs its full-capture
	// proof: its entries are read and hashed like any other full capture.
	if status != ingest.ContentCaptureComplete && hash == "" {
		return false, contentRevision, nil
	}
	return PublishableWithOmissions(capture), contentRevision, nil
}

// publicationContentEligible adds the publication-revision binding to the
// independently certified stored content.
func publicationContentEligible(stmt *sqlite.Stmt, offset int, revision int64) (bool, error) {
	eligible, contentRevision, err := publicationContentCertificate(stmt, offset)
	return publicationContentBound(eligible, contentRevision, revision), err
}

func publicationContentBound(eligible bool, contentRevision, revision int64) bool {
	return eligible && revision > 0 && contentRevision == revision
}

// Metadata/index proof is also used to bind content-only retained backfills.
// It does not require a previous full capture: that is the state being repaired.
func scanPublicationMetadataProof(stmt *sqlite.Stmt, id ingest.SessionID) (bundle ingest.PublicationInputBundle, err error) {
	bundle.Readiness = ingest.PublicationNeedsIngest
	// A non-null latest-attempt pointer means a newer incomplete preview stands beside
	// the last-good full generation: publication must refuse while it is
	// pending. The flag is read in the same snapshot as every other evidence
	// column, so readiness cannot observe a half-changed state.
	bundle.LatestAttemptPending = stmt.ColumnType(20) != sqlite.TypeNull
	err = func() error {
		var parseErr error
		bundle.ReceiptProjectHash, parseErr = schema.NewProjectHash(stmt.ColumnText(0))
		if parseErr != nil {
			return publicationRepairError("invalid stored project identity")
		}
		bundle.SessionOrigin, parseErr = sessionorigin.Parse(stmt.ColumnText(1))
		if parseErr != nil {
			return publicationRepairError("invalid stored session origin")
		}
		bundle.CaptureRevision = stmt.ColumnInt64(2)
		if stmt.ColumnType(9) == sqlite.TypeNull || !readableMetadataSchemaVersions[stmt.ColumnInt(10)] {
			return nil
		}
		kind, parseErr := ingest.NewCWDProvenanceKind(stmt.ColumnText(5))
		if parseErr != nil {
			return publicationRepairError("invalid stored CWD provenance")
		}
		if kind == ingest.CWDNotRecovered {
			return nil
		}
		if json.Unmarshal([]byte(stmt.ColumnText(11)), &bundle.Metadata) != nil {
			return publicationRepairError("malformed metadata snapshot")
		}
		m := &bundle.Metadata
		if parseErr = validateCaptureMetadata(m, kind); parseErr != nil {
			return parseErr
		}
		parent, remote := "", ""
		if m.ParentUUID != nil {
			parent = string(*m.ParentUUID)
		}
		if m.Git.Remote != nil {
			remote = *m.Git.Remote
		}
		if m.SessionID != id || m.Project.Hash != bundle.ReceiptProjectHash || parent != stmt.ColumnText(6) || string(m.HostSlug) != stmt.ColumnText(7) || ingest.NormalizeRemoteForMatch(remote) != ingest.NormalizeRemoteForMatch(stmt.ColumnText(8)) || m.CWD != stmt.ColumnText(4) || m.MetadataHash != stmt.ColumnText(12) || m.ContentHash != stmt.ColumnText(13) {
			return publicationRepairError("snapshot identity, CWD or integrity columns disagree")
		}
		if bundle.CaptureRevision > 0 && bundle.CaptureRevision == stmt.ColumnInt64(3) && bundle.CaptureRevision == stmt.ColumnInt64(9) {
			bundle.Readiness = ingest.PublicationReady
		}
		return nil
	}()
	return bundle, err
}

var _ ingest.PublicationMetadataReader = (*Store)(nil)

// LoadPublicationMetadata reads only requested capture rows in one SQLite read
// transaction. Transcript entries, quality and association ledgers are not read.
func (s *Store) LoadPublicationMetadata(ctx context.Context, ids []ingest.SessionID) (result map[ingest.SessionID]ingest.PublicationMetadata, err error) {
	result = make(map[ingest.SessionID]ingest.PublicationMetadata, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var missing error = publicationSessionMissingError{}
	for _, id := range ids {
		result[id] = ingest.PublicationMetadata{Readiness: ingest.PublicationNeedsIngest, Error: missing}
	}
	requested, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)
	end := sqlitex.Transaction(conn)
	defer func() {
		end(&err)
		if err != nil {
			result = nil
		}
	}()
	err = sqlitex.ExecuteTransient(conn, publicationMetadataSelect+` WHERE s.session_id IN (SELECT value FROM json_each(?))`, &sqlitex.ExecOptions{
		Args: []any{string(requested)}, ResultFunc: func(stmt *sqlite.Stmt) error {
			id, parseErr := ingest.NewSessionID(stmt.ColumnText(14))
			if parseErr != nil {
				return parseErr
			}
			bundle, scanErr := scanPublicationMetadata(stmt, id, false)
			if scanErr == nil && bundle.Readiness == ingest.PublicationReady {
				if stats, statsErr := readCapturedStatsOnConn(conn, id); statsErr == nil {
					stampMetadataConversationTurnCount(&bundle.Metadata, stats)
				} else if !errors.Is(statsErr, ErrNoCapturedStats) {
					return statsErr
				}
			}
			result[id] = ingest.PublicationMetadata{Metadata: bundle.Metadata, Readiness: bundle.Readiness, CaptureRevision: bundle.CaptureRevision, Error: scanErr}
			return nil
		},
	})
	return result, err
}
