package store

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peasant-labs/peasant/internal/attachments"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// DefaultPoolSize is the SQLite connection-pool size used when neither
// WithPoolSize nor the EnvPoolSize override is set. The web server
// (internal/api) needs concurrent connections; one-shot CLI commands open this
// many too, but the cost is amortized over the process lifetime.
const DefaultPoolSize = 10

// EnvPoolSize overrides the pool size. Each Open eagerly opens PoolSize
// connections up front; the PRAGMAs run lazily, once per connection, on that
// connection's first Take. The migration-state check runs once per Open, not
// once per connection. The test suite opens hundreds of stores but takes only
// one or two connections from each, so it sets this low to avoid opening
// DefaultPoolSize connections every time. It is a consistency knob, not a
// performance milestone: a measurement of 400 golden Opens put the
// one-connection default within about 1% of the ten-connection pool — a
// negligible share of the suite's CPU. Mirrors the village backend's
// POOL_MAX_CONNS env knob. An explicit WithPoolSize option takes precedence
// over this environment default.
const EnvPoolSize = "PEASANT_DB_POOL_SIZE"

// resolvePoolSize picks the pool size: an explicit WithPoolSize option wins,
// then the EnvPoolSize override (if a positive integer), else DefaultPoolSize.
func resolvePoolSize(optPoolSize int) int {
	if optPoolSize > 0 {
		return optPoolSize
	}
	if v := os.Getenv(EnvPoolSize); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return DefaultPoolSize
}

// BlobReadCount returns the total number of immutable content blob reads
// executed by this Store instance since open or the last ResetBlobReadCount.
func (s *Store) BlobReadCount() int64 {
	if s == nil {
		return 0
	}
	return s.blobReads.Load()
}

// ResetBlobReadCount resets the content blob read counter to zero.
func (s *Store) ResetBlobReadCount() {
	if s == nil {
		return
	}
	s.blobReads.Store(0)
}

// AllTableNamesFromDB retrieves the list of tables from the database.
func AllTableNamesFromDB(s *Store) ([]string, error) {
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)

	var tables []string
	stmt, err := conn.Prepare("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name;")
	if err != nil {
		return nil, err
	}
	defer stmt.Finalize()

	for {
		if hasRow, err := stmt.Step(); err != nil {
			return nil, err
		} else if !hasRow {
			break
		}
		name := stmt.GetText("name")
		tables = append(tables, name)
	}
	return tables, nil
}

// TableRowCount returns the number of rows in a table.
func TableRowCount(s *Store, tableName string) (int64, error) {
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return 0, err
	}
	defer s.pool.Put(conn)

	stmt, err := conn.Prepare("SELECT COUNT(*) FROM " + tableName)
	if err != nil {
		return 0, err
	}
	defer stmt.Finalize()

	if hasRow, err := stmt.Step(); err != nil {
		return 0, err
	} else if !hasRow {
		return 0, nil
	}
	return stmt.GetInt64("COUNT(*)"), nil
}

// TableSelectLimit returns sample rows from a table as formatted strings.
// It limits to the first N rows and shows key columns only.
func TableSelectLimit(s *Store, tableName string, limit int) ([]string, error) {
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)

	// Get column info for the table
	colStmt, err := conn.Prepare("PRAGMA table_info(" + tableName + ")")
	if err != nil {
		return nil, err
	}
	defer colStmt.Finalize()

	var colNames []string
	for {
		if hasRow, err := colStmt.Step(); err != nil {
			return nil, err
		} else if !hasRow {
			break
		}
		colNames = append(colNames, colStmt.GetText("name"))
	}

	// Limit to first 5 columns for readability
	if len(colNames) > 5 {
		colNames = colNames[:5]
	}

	// Build query for sample data
	cols := strings.Join(colNames, ", ")
	query := "SELECT " + cols + " FROM " + tableName + " LIMIT " + fmt.Sprintf("%d", limit)

	stmt, err := conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	defer stmt.Finalize()

	var results []string
	for {
		if hasRow, err := stmt.Step(); err != nil {
			return nil, err
		} else if !hasRow {
			break
		}

		var parts []string
		for _, col := range colNames {
			val := stmt.GetText(col)
			if val == "" {
				val = "(empty)"
			} else if len(val) > 30 {
				val = val[:27] + "..."
			}
			parts = append(parts, val)
		}
		results = append(results, strings.Join(parts, " | "))
	}

	return results, nil
}

// TaxonomyChainBadCount returns how many annotation_types lack a valid family→class FK chain.
// A return value of 0 means the taxonomy chain is intact.
func (s *Store) TaxonomyChainBadCount(ctx context.Context) (int64, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return 0, err
	}
	defer s.pool.Put(conn)

	var bad int64
	err = sqlitex.ExecuteTransient(conn,
		`SELECT COUNT(*) FROM annotation_types t
LEFT JOIN annotation_families f ON f.id = t.family_id
LEFT JOIN annotation_classes c ON c.id = f.class_id
WHERE f.id IS NULL OR c.id IS NULL`,
		&sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				bad = stmt.ColumnInt64(0)
				return nil
			},
		})
	return bad, err
}

// AnnotationsByTargetKind returns annotation counts from annotations_with_target VIEW
// grouped by target_kind. Map key is the target_kind; value is the count.
// Returns an empty map if no annotations exist (normal for a fresh database).
func (s *Store) AnnotationsByTargetKind(ctx context.Context) (map[string]int64, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)

	result := make(map[string]int64)
	err = sqlitex.ExecuteTransient(conn,
		`SELECT target_kind, COUNT(*) FROM annotations_with_target GROUP BY target_kind`,
		&sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				result[stmt.ColumnText(0)] = stmt.ColumnInt64(1)
				return nil
			},
		})
	return result, err
}

// AnnotationTypeDetail holds one annotation_types row for verbose verify display.
type AnnotationTypeDetail struct {
	TypeID string
	Status string
	Family string
	Class  string
}

// AnnotationTypeDetails returns all annotation types with their family and class,
// ordered by type_id. Used by runVerify --verbose.
func (s *Store) AnnotationTypeDetails(ctx context.Context) ([]AnnotationTypeDetail, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)

	var rows []AnnotationTypeDetail
	err = sqlitex.ExecuteTransient(conn,
		`SELECT t.type_id, s.name, f.family, c.class
FROM annotation_types t
JOIN annotation_statuses s ON s.id = t.status_id
JOIN annotation_families f ON f.id = t.family_id
JOIN annotation_classes c ON c.id = f.class_id
ORDER BY t.type_id`,
		&sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				rows = append(rows, AnnotationTypeDetail{
					TypeID: stmt.ColumnText(0),
					Status: stmt.ColumnText(1),
					Family: stmt.ColumnText(2),
					Class:  stmt.ColumnText(3),
				})
				return nil
			},
		})
	return rows, err
}

// Compile-time interface guards.
var (
	_ ingest.SessionStore                          = (*Store)(nil)
	_ ingest.MetricsStore                          = (*Store)(nil)
	_ ingest.AnnotationRunInputStore               = (*Store)(nil)
	_ ingest.ClassifierAnnotationBatchStore        = (*Store)(nil)
	_ ingest.ClassifierAnnotationSessionBatchStore = (*Store)(nil)
	_ ingest.PruneStore                            = (*Store)(nil)
)

// Store manages persistent storage of sessions and metrics via SQLite.
// It holds a connection pool, the installation salt (for opaque ID computation),
// and manages the database lifecycle.
type Store struct {
	pool                *sqlitex.Pool
	indexFormats        map[int]IndexFormat
	indexConversions    map[indexConversionKey]IndexFormatConversion
	generationArtifacts GenerationArtifactStore
	sessionLocker       SessionLocker
	salt                salt.Salt
	annotationWriteMu   sync.Mutex
	closed              atomic.Bool
	blobReads           atomic.Int64
	// sessionMembershipChunk is the per-store seam described in
	// index_coverage.go. Production leaves it nil, and SessionsWithoutEntries
	// then runs the real SQLite query.
	sessionMembershipChunk sessionMembershipChunkQuery
	// reclaimSeam is a nil production hook a crash-recovery test sets to stop
	// the reclaim after its row transaction commits and before any generation
	// directory is removed. It proves the row-first ordering is crash-safe.
	reclaimSeam func(stage string) error
	// searchRebuildSeam is a nil production hook a test sets to make the search
	// rebuild's transaction fail at COMMIT deterministically. It runs inside
	// that transaction, before the rebuild statements, so a caller that loses
	// the COMMIT error fails the test instead of reporting success.
	searchRebuildSeam func(conn *sqlite.Conn) error
	// writeConfig carries the resolved write.* budgets for the staging and
	// activation lanes (see WithWriteConfig).
	writeConfig ingest.WriteConfig
	// attachmentDir is the content-addressed image directory beside the database.
	attachmentDir string
	// secrets keeps the names of the passwords and keys found in saved copies.
	secrets secretCache
	// dbPath is the analytics database file this store opened. It anchors the
	// owner permanence file beside it across a database rebuild.
	dbPath string
	// claimBatchSize bounds one claim-pointer transaction. Production uses
	// claimUpdateBatchSize; a store-internal test lowers it to prove the loop.
	claimBatchSize int
	// claimBatchSeam is a nil production hook a store-internal test sets to
	// interrupt a claim after a bounded batch, proving the next run resumes.
	claimBatchSeam func(table string, batch, changed int) error
	// attachments is the one file-and-row store for this database. Put, GC, and
	// prune share its lock. It is constructed in Open and never replaced.
	attachments *attachments.Store
	// poolSize is the connection count of pool; the read-slot cap of the
	// context validator is derived from it.
	poolSize int
	// refreshReadSlots is the semaphore of the read-only refresh work (see
	// acquireRefreshReadSlot), made on first use.
	refreshReadSlotsOnce sync.Once
	refreshReadSlots     chan struct{}
	// refreshReadSlotSeam is a nil production hook a test sets to observe a
	// caller waiting for a read slot and to hold one once taken, so the slot
	// cap is observed through a wake source instead of a sleep.
	refreshReadSlotSeam func(ctx context.Context, stage refreshReadSlotStage)
	// settleValidatedMutation is nil in production. A test sets it to remove
	// one write from this store's validated settles; only a settle that
	// carries a validated answer reads it, and no production file assigns it
	// (a source guard enforces that).
	settleValidatedMutation func() unchangedSettleMutation
	// referenceInstallSeam is zero in production. A test sets it to observe
	// the reference install's connection or to add a read inside its
	// transaction.
	referenceInstallSeam referenceInstallSeam
}

// InstallationSalt returns the salt used by ingestion to derive canonical,
// installation-local project identities.
func (s *Store) InstallationSalt() salt.Salt {
	return s.salt
}

// PipelineOptions connects an ingest pipeline to this store: the store it
// writes, the metrics it keeps, and the salt its project ids derive from.
// Every run that imports into a store starts from these, because a run that
// leaves out the salt gives each project another id, and the next run then
// processes every session again.
func (s *Store) PipelineOptions() []ingest.PipelineOption {
	return []ingest.PipelineOption{
		ingest.WithStore(s),
		ingest.WithMetricsStore(s),
		ingest.WithSalt(s.InstallationSalt()),
	}
}

// pragmas are per-connection SQLite settings applied via PrepareConn.
var pragmas = []string{
	"PRAGMA journal_mode = WAL",
	"PRAGMA synchronous = NORMAL",
	"PRAGMA temp_store = MEMORY",
	"PRAGMA mmap_size = 268435456",
	"PRAGMA cache_size = -64000",
	"PRAGMA foreign_keys = ON",
	"PRAGMA busy_timeout = 5000",
}

// OpenOption configures Open behavior.
type OpenOption func(*openOptions)

type openOptions struct {
	indexFormats        []IndexFormat
	indexConversions    []IndexFormatConversion
	poolSize            int
	generationArtifacts GenerationArtifactStore
	sessionLocker       SessionLocker
	// walAutocheckpointDisabled keeps every committed frame in the write-ahead
	// log for the life of the pool. It exists so a test can count commits by
	// reading the log, and is never set on a production open.
	walAutocheckpointDisabled bool
	// skipLocalOwnerBootstrap suppresses the owner row/file bootstrap. It is
	// used only to build the pristine test template; production opens always
	// create or adopt the owner.
	skipLocalOwnerBootstrap bool
	// writeConfig carries the write.* budgets the staging and activation
	// lanes enforce. Nil means the shipped defaults at the host's worker
	// count; the pipeline passes its resolved configuration so the store
	// lanes ask the same splitter over the same knobs.
	writeConfig *ingest.WriteConfig
	// immutable opens a read-only store with SQLite's immutable=1 so it
	// needs no -shm file; see WithImmutableReadOnly.
	immutable bool
}

// WithImmutableReadOnly makes OpenReadOnlyWithOptions open the database with
// SQLite's immutable=1, for a data directory the process cannot write. A WAL
// database otherwise needs to create its -shm file next to the database even
// to read, and fails with "attempt to write a readonly database". The open is
// refused while a non-empty -wal file exists, because immutable reads would
// skip the committed frames in it.
// immutable=1 also tells SQLite no other process writes the file while it is
// open; on a directory this process cannot write that is normally true, but a
// writer with more permissions changing the file meanwhile would not be seen
// and could make reads inconsistent.
func WithImmutableReadOnly() OpenOption {
	return func(o *openOptions) { o.immutable = true }
}

// WithWriteConfig gives the store's staging and activation lanes their
// budgets: every batch bound is read from this configuration through the one
// splitter, never from a compiled literal. Pass a resolved configuration
// (WithDefaults applied); a nil option keeps the shipped defaults.
func WithWriteConfig(cfg ingest.WriteConfig) OpenOption {
	return func(o *openOptions) { o.writeConfig = &cfg }
}

// WithSkipLocalOwnerBootstrap suppresses the local owner row/file bootstrap.
// It exists only for a pristine test template; production opens always create
// or adopt the owner when the store opens.
func WithSkipLocalOwnerBootstrap() OpenOption {
	return func(o *openOptions) { o.skipLocalOwnerBootstrap = true }
}

// WithPoolSize sets the SQLite connection-pool size for this Open. Use a small
// value for callers that open many stores (e.g. tests, one-shot CLI commands)
// to avoid eagerly opening DefaultPoolSize connections — only the connections
// actually taken run their PRAGMAs. A value <= 0 falls back to the EnvPoolSize
// override / DefaultPoolSize.
func WithPoolSize(n int) OpenOption {
	return func(o *openOptions) { o.poolSize = n }
}

// WithWALAutocheckpointDisabled sets PRAGMA wal_autocheckpoint=0 on every
// connection of this Open, so the write-ahead log keeps one frame per written
// page until the pool closes. It is a measurement aid for tests that count
// database commits from the log's commit frames; production opens never use
// it, because a log that is never checkpointed grows without bound.
func WithWALAutocheckpointDisabled() OpenOption {
	return func(o *openOptions) { o.walAutocheckpointDisabled = true }
}

// WithGenerationArtifacts wires the owned-artifact file store and the
// per-session OS lock the V2 activation, snapshot and cleanup paths require.
// Without it, V2 activation and generation snapshots fail closed rather than
// falling back to a mutable native source.
func WithGenerationArtifacts(artifacts GenerationArtifactStore, locker SessionLocker) OpenOption {
	return func(o *openOptions) {
		o.generationArtifacts = artifacts
		o.sessionLocker = locker
	}
}

// ManagedGenerationOptions are the open options of a store that writes or
// reads managed generations: the managed-generation (V2) index format, and the
// owned-artifact file store and per-session lock rooted at the owned output
// directory. An empty root registers the index format only. Every ingest
// writer opens its store with them: one that does not indexes at the older
// baseline revision and refuses each session a managed run stored, as a
// newer producer.
func ManagedGenerationOptions(ownedRoot string) ([]OpenOption, error) {
	options := []OpenOption{WithIndexFormats(V2IndexFormat())}
	if ownedRoot == "" {
		return options, nil
	}
	artifacts, err := NewOSGenerationArtifactStore(ownedRoot)
	if err != nil {
		return nil, fmt.Errorf("open managed generation store: %w", err)
	}
	locker, err := NewFileSessionLocker(ownedRoot)
	if err != nil {
		return nil, fmt.Errorf("open managed generation lock: %w", err)
	}
	return append(options, WithGenerationArtifacts(artifacts, locker)), nil
}

// newSQLitePool opens the connection pool, retrying briefly when two first
// opens of the same brand-new file race the write-ahead-log conversion. SQLite
// returns SQLITE_BUSY when one connection tries to switch a database to WAL
// while another is still converting it; the loser retries until the winner's
// conversion is durable. Every other error, and the exhausted retry budget,
// return unchanged.
func newSQLitePool(dbPath string, opts sqlitex.PoolOptions) (*sqlitex.Pool, error) {
	const maxAttempts = 40
	for attempt := 0; ; attempt++ {
		pool, err := sqlitex.NewPool(dbPath, opts)
		if err == nil {
			return pool, nil
		}
		if attempt == maxAttempts-1 || !isTransientOpenContention(err) {
			return nil, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// isTransientOpenContention reports whether an open error is a lock that a
// brief retry can clear.
func isTransientOpenContention(err error) bool {
	message := err.Error()
	return strings.Contains(message, "database is locked") || strings.Contains(message, "SQLITE_BUSY")
}

// Open creates or opens the SQLite database at dbPath and configures its
// PRAGMAs. The caller must call Close when done.
//
// Open never changes the schema of a store that holds data. It creates a new
// store at the head schema from the committed baseline, opens a store that is
// already current, refuses a store a newer build upgraded, and refuses a
// behind store with a *SchemaBehindError, changing nothing. A store at the
// head schema that still owes a recount an earlier upgrade marked is behind
// too. Upgrade is the only function that applies migrations and runs
// recounts.
func Open(dbPath string, opts ...OpenOption) (*Store, error) {
	o := openOptions{}
	for _, opt := range opts {
		opt(&o)
	}
	formats, err := newIndexFormats(o.indexFormats)
	if err != nil {
		return nil, err
	}
	conversions, err := newIndexFormatConversions(o.indexConversions, formats)
	if err != nil {
		return nil, err
	}

	// A behind or newer store is refused before any connection that could
	// write is opened: a writable WAL connection creates sidecar files and
	// checkpoints the log when it closes, and a refusal must change no byte.
	head := CurrentSchemaVersion()
	if isStoreFilePath(dbPath) {
		version, exists, err := peekSchemaVersion(dbPath)
		if err != nil {
			return nil, err
		}
		if exists && version > head {
			return nil, newerSchemaError(dbPath, version)
		}
		if exists && version > 0 && version < head {
			return nil, &SchemaBehindError{DBPath: dbPath, From: version, To: head}
		}
	}

	prepare := preparePragmas
	if o.walAutocheckpointDisabled {
		prepare = func(conn *sqlite.Conn) error {
			if err := preparePragmas(conn); err != nil {
				return err
			}
			return sqlitex.ExecuteTransient(conn, "PRAGMA wal_autocheckpoint = 0;", nil)
		}
	}
	pool, err := newSQLitePool(dbPath, sqlitex.PoolOptions{
		PoolSize:    resolvePoolSize(o.poolSize),
		PrepareConn: prepare,
	})
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}

	conn, err := pool.Take(context.Background())
	if err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("store: take connection for the schema check: %w", err)
	}
	fail := func(err error) (*Store, error) {
		pool.Put(conn)
		_ = pool.Close()
		return nil, err
	}
	// A database upgraded by a newer release is refused before the salt
	// load: opening it would silently serve a schema this build cannot
	// understand.
	if err := refuseNewerSchemaOnConn(conn, dbPath); err != nil {
		return fail(err)
	}
	version, err := readPragmaInt(conn, "PRAGMA user_version")
	if err != nil {
		return fail(fmt.Errorf("store: read the schema version of %s: %w", dbPath, err))
	}
	if version == 0 {
		// A brand-new database is created at head from the committed baseline
		// snapshot. The read-only probe is only an optimization:
		// applyBaselineIfStillFresh re-checks the full predicate inside its
		// immediate transaction and rolls back when the database stopped being
		// fresh. A version-zero database that already holds objects is not
		// new: it is behind, and only Upgrade may change it.
		fresh, err := databaseIsFresh(conn)
		if err != nil {
			return fail(fmt.Errorf("store: probe whether the database is fresh: %w", err))
		}
		if fresh {
			if _, err := applyBaselineIfStillFresh(conn); err != nil {
				return fail(err)
			}
		}
		version, err = readPragmaInt(conn, "PRAGMA user_version")
		if err != nil {
			return fail(fmt.Errorf("store: read the schema version of %s after creating it: %w", dbPath, err))
		}
	}
	if version == 0 {
		// Version zero and not new: a file with another application's
		// identity is not a peasant store at all, and gets the migration
		// library's own refusal instead of an offer to upgrade it.
		appID, err := readPragmaInt(conn, "PRAGMA application_id")
		if err != nil {
			return fail(fmt.Errorf("store: read the application_id of %s: %w", dbPath, err))
		}
		if appID != int64(dbSchema.AppID) && appID != 0 {
			return fail(fmt.Errorf("store: open %s: database application_id = %#x (expected %#x); the file is not a peasant store; nothing was changed; point peasant at its own data directory, or move this file aside", dbPath, int32(appID), dbSchema.AppID))
		}
	}
	if int(version) != head {
		return fail(&SchemaBehindError{DBPath: dbPath, From: int(version), To: head})
	}
	if err := refuseUnreleasedSchemaOnConn(conn, dbPath); err != nil {
		return fail(err)
	}
	// A store at the head schema can still owe a recount that an earlier
	// upgrade marked and did not finish (a 0.17.0 open that was killed part
	// way, or a cancelled upgrade). Open never runs it: the store is behind
	// until Upgrade does.
	owed, err := owedRecountTitlesOnConn(conn)
	if err != nil {
		return fail(fmt.Errorf("store: open %s: %w", dbPath, err))
	}
	if len(owed) > 0 {
		return fail(&SchemaBehindError{DBPath: dbPath, From: head, To: head, Owed: owed})
	}
	pool.Put(conn)

	return newStoreOnPool(pool, dbPath, o, formats, conversions)
}

// newStoreOnPool finishes an open on a pool whose schema was already
// accepted: it loads the installation salt and wires the store's parts. It
// closes the pool when it fails.
func newStoreOnPool(pool *sqlitex.Pool, dbPath string, o openOptions, formats map[int]IndexFormat, conversions map[indexConversionKey]IndexFormatConversion) (*Store, error) {
	// Load the installation salt. Required by InsertSessions to compute opaque_host_id.
	// salt.Load is idempotent and creates the salt on first call.
	s, _, err := salt.Load(pool)
	if err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("store: load installation salt: %w", err)
	}

	if !o.skipLocalOwnerBootstrap {
		// A skip-migrations open may point at a pre-V83 database (a migration
		// fixture that seeds an old version), and Open never migrates. Only
		// bootstrap once the owner table exists; an explicit Upgrade creates the
		// owner row and file itself.
		version, err := readUserVersion(pool)
		if err != nil {
			_ = pool.Close()
			return nil, fmt.Errorf("store: read the schema version for the local owner: %w", err)
		}
		if version >= localOwnerSchemaVersion {
			conn, err := pool.Take(context.Background())
			if err != nil {
				_ = pool.Close()
				return nil, fmt.Errorf("store: take connection for the local owner: %w", err)
			}
			_, ownerErr := bootstrapLocalOwnerOnConn(conn, LocalOwnerFilePath(dbPath), time.Now().UnixMilli())
			pool.Put(conn)
			if ownerErr != nil {
				_ = pool.Close()
				return nil, fmt.Errorf("store: create or adopt the local owner: %w", ownerErr)
			}
		}
	}
	opened := &Store{pool: pool, salt: s, indexFormats: formats, indexConversions: conversions, generationArtifacts: o.generationArtifacts, sessionLocker: o.sessionLocker, attachmentDir: AttachmentDir(dbPath), dbPath: dbPath, claimBatchSize: claimUpdateBatchSize, poolSize: resolvePoolSize(o.poolSize)}
	opened.attachments = attachments.New(opened.attachmentDir, attachmentRows{opened}, attachments.Hooks{})
	opened.writeConfig = resolveStoreWriteConfig(o.writeConfig)
	return opened, nil
}

// readUserVersion returns the PRAGMA user_version value from the pool.
func readUserVersion(pool *sqlitex.Pool) (int, error) {
	conn, err := pool.Take(context.Background())
	if err != nil {
		return 0, err
	}
	defer pool.Put(conn)
	var version int
	err = sqlitex.ExecuteTransient(conn, "PRAGMA user_version", &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			version = int(stmt.ColumnInt64(0))
			return nil
		},
	})
	return version, err
}

// preparePragmas sets per-connection PRAGMAs for optimal performance.
func preparePragmas(conn *sqlite.Conn) error {
	for _, pragma := range pragmas {
		if err := sqlitex.ExecuteTransient(conn, pragma+";", nil); err != nil {
			return fmt.Errorf("store: set pragma: %w", err)
		}
	}
	return nil
}

// Close releases the connection pool. Safe to call multiple times.
// Pool returns the underlying SQLite connection pool.
// Used by packages that need direct pool access (e.g. salt.Load).
func (s *Store) Pool() *sqlitex.Pool {
	return s.pool
}

// Close releases the connection pool. It is idempotent, and it deliberately
// leaves the pool pointer in place: a background reader that loses the
// shutdown race then receives a "pool closed" error from Pool.Take instead of
// dereferencing nil. Writing the field here would also be an unsynchronized
// write racing those readers.
func (s *Store) Close() error {
	if s.pool == nil || !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	return s.pool.Close()
}
