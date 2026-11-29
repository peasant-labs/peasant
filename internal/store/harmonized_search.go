package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// SearchState is the store-global search index health (design §3.5): exactly
// one row. It is set when a delete used untrustworthy FTS values; search
// refuses while it is set; the whole-index rebuild clears it.
type SearchState struct {
	NeedsRebuild bool
}

// SearchNeedsOptimizeRatio is the size-ratio threshold harvest verify
// --content reports: a needs-optimize state above 1.5x a fresh build.
const SearchNeedsOptimizeRatio = 1.5

// searchFreshBuildFactor is the measured fresh-build cost: about 0.39x the
// indexed text bytes on the live store.
const searchFreshBuildFactor = 0.39

// searchStateReadOnConn reports the store-global search index health on the
// caller's connection.
func searchStateReadOnConn(conn *sqlite.Conn) (SearchState, error) {
	var state SearchState
	if err := sqlitex.Execute(conn, `SELECT needs_rebuild FROM session_search_state WHERE id = 1`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			state.NeedsRebuild = stmt.ColumnInt64(0) == 1
			return nil
		},
	}); err != nil {
		return SearchState{}, fmt.Errorf("store: read the search index health: %w; run `peasant harvest verify --content` to inspect the index", err)
	}
	return state, nil
}

// SearchStateSetNeedsRebuild flags the store-global search index for a
// whole-index rebuild on the caller's connection: a deleting transaction
// calls it when the deleted row failed the serializeEntry digest check, so
// its indexed values cannot be trusted for the BEFORE DELETE un-indexing.
// (The contract sketch names tx *sqlitex.Tx; the vendored sqlite fork has no
// Tx type — every store helper takes *sqlite.Conn — so the seam takes the
// connection.)
func SearchStateSetNeedsRebuild(ctx context.Context, conn *sqlite.Conn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if conn == nil {
		return fmt.Errorf("store: flag the search index for rebuild with no connection: pass the deleting transaction's connection; nothing was flagged; retry with the caller's *sqlite.Conn")
	}
	if err := sqlitex.Execute(conn, `UPDATE session_search_state SET needs_rebuild = 1 WHERE id = 1`, nil); err != nil {
		return fmt.Errorf("store: flag the search index for rebuild: %w; the stale postings are still indexed and search refuses until the flag is set; retry the delete", err)
	}
	return nil
}

// verifyBodyForDelete reports whether a body row's stored columns are exactly
// what the FTS insert indexed: serializeEntry(row) must hash to body_digest.
// A mismatch — or a row that fails to hash at all — counts as untrusted, and
// the deleting transaction must set needs_rebuild instead of trusting the
// BEFORE DELETE trigger's values.
func verifyBodyForDelete(row EntryRecord) bool {
	if row.BodyDigest == "" {
		return false
	}
	data, err := json.Marshal(entryFromRow(row))
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == row.BodyDigest
}

// trustBodyForDelete owns missing-row and digest semantics for every delete
// path. Missing or unserializable bodies are untrusted, never assumed safe.
func trustBodyForDelete(conn *sqlite.Conn, sid schema.SessionID, digest string) (found, trusted bool, err error) {
	err = sqlitex.Execute(conn, `SELECT `+sqlSelectBodyColumns+` FROM session_entry_bodies WHERE session_id=? AND body_digest=?`, &sqlitex.ExecOptions{
		Args: []any{string(sid), digest}, ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			trusted = verifyBodyForDelete(scanEntryRecord(stmt))
			return nil
		},
	})
	if err != nil {
		return false, false, fmt.Errorf("store: verify body %s of session %s before delete: %w; nothing was deleted; retry the operation", digest, sid, err)
	}
	return found, trusted, nil
}

// SearchState returns the store-global search index health.
func (s *Store) SearchState(ctx context.Context) (SearchState, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return SearchState{}, fmt.Errorf("store: take connection to read the search index health: %w", err)
	}
	defer s.pool.Put(conn)
	return searchStateReadOnConn(conn)
}

// RebuildSearchIndex runs the whole-index rebuild in one transaction: it
// re-tokenizes the union view and clears the needs_rebuild flag, so search
// is trusted again. FTS5 cannot remove postings by rowid without the
// original values, so the rebuild is whole-index, never per-row.
//
// The rebuild is one FTS5 statement, which cannot report a count part way
// through. A batched form (delete-all, then ranged inserts from the union
// view) was measured on a synthetic 20.7 MB corpus: 1.64x the one-statement
// rebuild at 512-row pages and 1.22x at 16384-row pages, slower in every
// paired run. The accepted fallback keeps this statement and reports an
// uncounted step rather than a fraction the store cannot know.
//
// progress, when non-nil, is called once with (0, 0) before the rebuild so a
// caller can announce the uncounted step. It is called on the calling
// goroutine.
func (s *Store) RebuildSearchIndex(ctx context.Context, progress func(done, of int64)) error {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to rebuild the search index: %w", err)
	}
	defer s.pool.Put(conn)
	// Pool.Take arms the connection's interrupt from the take context. SQLite
	// can abort the rebuild statement when that fires, and the aborted
	// statement can make its own ROLLBACK fail. The rebuild therefore checks
	// the context at its boundaries (before the statement, and before the
	// caller's transaction commits) instead of interrupting the statement.
	conn.SetInterrupt(nil)
	if progress != nil {
		progress(0, 0)
	}
	err = runSearchRebuildTransaction(ctx, conn, func() error {
		if seam := s.searchRebuildSeam; seam != nil {
			if err := seam(conn); err != nil {
				return err
			}
		}
		return rebuildSearchIndexOnConn(ctx, conn)
	})
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("store: rebuild the search index: %w; the index is unchanged and search still refuses", ctx.Err())
	}
	return err
}

// runSearchRebuildTransaction runs the rebuild inside one transaction and
// returns the transaction's error, including a COMMIT failure. The deferred
// end function reports a failed COMMIT by writing into its error argument,
// so the caller must return that variable: returning a separate nil would
// report a rolled-back rebuild as a success. A cancellation that arrives
// before the commit rolls the transaction back.
func runSearchRebuildTransaction(ctx context.Context, conn *sqlite.Conn, rebuild func() error) (err error) {
	endFn, err := beginWrite(conn, "rebuild the search index")
	if err != nil {
		return fmt.Errorf("%w; the index is unchanged and search still refuses", err)
	}
	defer func() {
		if err == nil {
			err = ctx.Err()
		}
		endFn(&err)
	}()
	return rebuild()
}

// EnsureSearchIndexHealthy runs the index-health gate every writer-lane entry
// point calls before other work: when needs_rebuild is set it rebuilds the
// whole index and clears the flag, so the flag keeps the state crash-safe.
// It reports whether it rebuilt.
func (s *Store) EnsureSearchIndexHealthy(ctx context.Context) (bool, error) {
	return s.EnsureSearchIndexHealthyWithProgress(ctx, nil)
}

// EnsureSearchIndexHealthyWithProgress is EnsureSearchIndexHealthy with the
// rebuild reported as upgrade step events: one step_started, a progress event
// with no count, and one step_finished, carrying how much the store's
// write-ahead log grew between the first and last event. The one-statement
// rebuild cannot report a text-position count, so the step's unit is
// UpgradeUnitNone and no fraction is claimed. Events arrive in order on the
// calling goroutine. A rebuild that fails or is cancelled sends no
// step_finished. progress may be nil.
func (s *Store) EnsureSearchIndexHealthyWithProgress(ctx context.Context, progress func(UpgradeEvent)) (bool, error) {
	state, err := s.SearchState(ctx)
	if err != nil {
		return false, err
	}
	if !state.NeedsRebuild {
		return false, nil
	}
	step := searchRebuildStep()
	started := time.Now()
	// The path is read once, before the rebuild holds the pool's only
	// connection. Events then measure the log with a file stat, never a
	// second connection: a nested Take on a one-connection pool would wait on
	// the rebuild that is asking for the measurement.
	walPath, walMeasured := s.walPath(ctx)
	startWAL := int64(0)
	if walMeasured {
		startWAL = walFileBytes(walPath)
	}
	report := func(kind UpgradeEventKind) {
		if progress == nil {
			return
		}
		event := UpgradeEvent{Kind: kind, Step: step, Index: 1, Total: 1, Elapsed: time.Since(started)}
		if walMeasured {
			event.WALBytes = max(0, walFileBytes(walPath)-startWAL)
		}
		progress(event)
	}
	report(UpgradeEventStepStarted)
	if err := s.RebuildSearchIndex(ctx, func(int64, int64) { report(UpgradeEventStepProgress) }); err != nil {
		return false, err
	}
	report(UpgradeEventStepFinished)
	return true, nil
}

// walPath reads the store's database file path from the connection's own
// database list. It reports false for an in-memory or unknown database, so a
// caller never claims a measured log that does not exist.
func (s *Store) walPath(ctx context.Context) (string, bool) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return "", false
	}
	path := dbMainFileOnConn(conn)
	s.pool.Put(conn)
	if path == "" {
		return "", false
	}
	return path, true
}

// searchRebuildStep is the standalone whole-index rebuild a writer-lane entry
// point runs when the health flag is set. It is not a schema step and cannot
// report a text-position count, so it is long and uncounted: a surface shows
// its elapsed time and the write-ahead log's growth rather than a fraction.
func searchRebuildStep() UpgradeStep {
	return UpgradeStep{
		Kind:   UpgradeStepSearch,
		Title:  "rebuild the search index",
		Cost:   UpgradeCostScalesWithText,
		Counts: UpgradeUnitNone,
	}
}

// rebuildSearchIndexOnConn runs the whole-index rebuild on the caller's
// connection: it re-tokenizes the union view and clears the needs_rebuild
// flag. Callers already inside a transaction (prune, the sweep) run it
// inline; RebuildSearchIndex wraps it in its own transaction. This is the
// one home for the rebuild statements. A cancelled context stops before the
// statement or before the flag clear, and the caller's transaction rolls the
// whole rebuild back.
func rebuildSearchIndexOnConn(ctx context.Context, conn *sqlite.Conn) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("store: rebuild the search index: %w; the index is unchanged and search still refuses", err)
	}
	// The wider postings budget and its removal commit with the rebuild in
	// the caller's transaction, so the store keeps no trace of either.
	if err := widenSearchRebuildHashOnConn(conn); err != nil {
		return err
	}
	if err := sqlitex.Execute(conn, `INSERT INTO session_search_fts(session_search_fts) VALUES('rebuild')`, nil); err != nil {
		return fmt.Errorf("store: rebuild the search index over the union view: %w; the index is unchanged and search still refuses; free disk space and retry", err)
	}
	if err := restoreSearchRebuildHashOnConn(conn); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("store: rebuild the search index: %w; the index is unchanged and search still refuses", err)
	}
	if err := sqlitex.Execute(conn, `UPDATE session_search_state SET needs_rebuild = 0 WHERE id = 1`, nil); err != nil {
		return fmt.Errorf("store: clear the search rebuild flag after the rebuild: %w; the index was rebuilt but search still refuses; retry the flag clear", err)
	}
	return nil
}

// fts5DefaultHashBytes is FTS5's own in-memory postings budget
// (FTS5_DEFAULT_HASHSIZE in the bundled SQLite): the pending postings size
// at which it writes them to a new segment. It is the budget every write
// except a whole-index rebuild uses.
const fts5DefaultHashBytes = 1 << 20

// searchHashConfigKey is the FTS5 configuration option that sets the
// in-memory postings budget.
const searchHashConfigKey = "hashsize"

// widenSearchRebuildHashOnConn raises the union search index's in-memory
// postings budget to defaults.SearchRebuildHashBytes for the whole-index
// rebuild that follows on this connection. With FTS5's default budget a
// rebuild writes a segment per megabyte of postings and merges those
// segments again and again while it runs; a wider budget writes fewer,
// larger segments and merges each posting fewer times. The postings, and so
// every search result and rank, are the same. FTS5 keeps the option in the
// index's _config table, so restoreSearchRebuildHashOnConn must follow.
func widenSearchRebuildHashOnConn(conn *sqlite.Conn) error {
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_search_fts(session_search_fts, rank) VALUES(?, ?)`, &sqlitex.ExecOptions{
		Args: []any{searchHashConfigKey, defaults.SearchRebuildHashBytes},
	}); err != nil {
		return fmt.Errorf("store: raise the search index's postings budget to %d bytes before its rebuild: %w; the index is unchanged; retry, and if it fails again check that the database is writable", defaults.SearchRebuildHashBytes, err)
	}
	return nil
}

// restoreSearchRebuildHashOnConn returns the union search index to FTS5's
// default postings budget and removes the stored option, so the store holds
// the configuration it had before widenSearchRebuildHashOnConn (Peasant
// stores no budget otherwise). Setting the default first makes every
// connection, this one included, reload FTS5's configuration; deleting the
// row then leaves the index on the built-in default. A store with no stored
// budget is left untouched.
func restoreSearchRebuildHashOnConn(conn *sqlite.Conn) error {
	stored := false
	if err := sqlitex.ExecuteTransient(conn, `SELECT 1 FROM session_search_fts_config WHERE k = ?`, &sqlitex.ExecOptions{
		Args:       []any{searchHashConfigKey},
		ResultFunc: func(*sqlite.Stmt) error { stored = true; return nil },
	}); err != nil {
		return fmt.Errorf("store: read the search index's stored postings budget after its rebuild: %w; the rebuild is not committed; retry", err)
	}
	if !stored {
		return nil
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_search_fts(session_search_fts, rank) VALUES(?, ?)`, &sqlitex.ExecOptions{
		Args: []any{searchHashConfigKey, fts5DefaultHashBytes},
	}); err != nil {
		return fmt.Errorf("store: return the search index's postings budget to the default after its rebuild: %w; the rebuild is not committed; retry", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `DELETE FROM session_search_fts_config WHERE k = ?`, &sqlitex.ExecOptions{
		Args: []any{searchHashConfigKey},
	}); err != nil {
		return fmt.Errorf("store: remove the search index's stored postings budget after its rebuild: %w; the rebuild is not committed; retry", err)
	}
	return nil
}

// SearchRefusalError is the actionable refusal search reads return while the
// rebuild flag is set: it names what failed, why, where, and the fix.
func SearchRefusalError() error {
	return fmt.Errorf("store: search refuses while the search index needs a rebuild (a delete used untrustworthy values, so stale postings may remain): run `peasant harvest verify --content` to inspect the index and rebuild it; after the rebuild search is trusted again")
}

// UnifiedSearchHit is one consolidated-index hit row: the session and entry
// coordinates plus the display columns the search payload shapes.
type UnifiedSearchHit struct {
	SessionID   string
	EntryIndex  int
	Role        string
	Project     string
	ProjectHash string
	Snippet     string
	Rank        float64
	Harness     string
	GitBranch   string
	GitRemote   string
	ProjectName string
	GitWorktree string
}

const unifiedSearchColumns = `
    f.session_id,
    f.entry_index,
    COALESCE(e.role, b.role) AS role,
    COALESCE(p.canonical_cwd, s.project_hash, '') AS project,
    s.project_hash,
    snippet(session_search_fts, -1, '[', ']', '…', 12) AS snippet,
    bm25(session_search_fts) AS rank,
    s.model_harness,
    COALESCE(s.git_branch, ''),
    COALESCE(p.canonical_remote, ''),
    COALESCE(p.canonical_cwd, ''),
    COALESCE(s.git_worktree, '')`

// unifiedSearchSQLTemplate shares the consolidated row universe between ranked
// and existence reads. Below BodyRowIDBase a hit joins the mirror row; above it
// the digest join admits only active-generation, main-partition bodies. The DDL
// keeps its own literal because SQLite cannot reference a Go constant.
const unifiedSearchSQLTemplate = `SELECT%s
FROM session_search_fts f
LEFT JOIN session_entries e ON e.rowid = f.rowid AND f.rowid < %d
LEFT JOIN session_entry_bodies b ON b.body_id = f.rowid AND f.rowid >= %d
JOIN sessions s        ON s.session_id = f.session_id
LEFT JOIN projects p   ON p.project_hash = s.project_hash
WHERE session_search_fts MATCH ?
  AND (
    (
      f.rowid < %d AND e.session_id IS NOT NULL
      AND COALESCE(e.part_type, '') <> 'pi.carrier'
      AND NOT EXISTS (
        SELECT 1 FROM sessions s2
        JOIN session_generations g ON g.session_id = s2.session_id AND g.generation_id = s2.active_generation_id
        WHERE s2.session_id = e.session_id
      )
      AND NOT (
        e.depth > 0
        AND e.content_preview IS NOT NULL
        AND e.content_preview IS (
          SELECT pe.content_preview FROM session_entries pe
          WHERE pe.session_id = e.session_id AND pe.entry_index = e.parent_index
        )
      )
    )
    OR
    (
      f.rowid >= %d AND b.session_id IS NOT NULL
      AND COALESCE(b.part_type, '') <> 'pi.carrier'
      AND EXISTS (
        SELECT 1 FROM sessions s2
        JOIN session_generations g ON g.session_id = s2.session_id AND g.generation_id = s2.active_generation_id
        JOIN session_generation_entries m ON m.session_id = b.session_id AND m.generation_id = %s AND m.partition_id = 0 AND m.body_digest = b.body_digest
        WHERE s2.session_id = b.session_id
      )
      AND NOT (
        b.depth > 0
        AND b.content_preview IS NOT NULL
        AND b.parent_index IS NOT NULL
        AND b.content_preview IS (
          SELECT pb.content_preview
          FROM session_generation_entries pm
          JOIN session_entry_bodies pb ON pb.session_id = pm.session_id AND pb.body_digest = pm.body_digest
          WHERE pm.session_id = b.session_id
            AND pm.generation_id = %s
            AND pm.partition_id = 0
            AND pm.entry_index = b.parent_index
        )
      )
    )
  )%s
%s`

const (
	searchActiveGenPre82    = `g.generation_id`
	searchActiveGenSchema82 = `COALESCE(g.mapping_set_id, g.generation_id)`
	searchParentGenPre82    = `(SELECT active_generation_id FROM sessions WHERE session_id = b.session_id)`
	searchParentGenSchema82 = `(SELECT COALESCE(g2.mapping_set_id, s3.active_generation_id) FROM sessions s3 LEFT JOIN session_generations g2 ON g2.session_id = s3.session_id AND g2.generation_id = s3.active_generation_id WHERE s3.session_id = b.session_id)`
)

const searchRankedTail = "ORDER BY rank, f.session_id, f.entry_index\nLIMIT ? OFFSET ?"

func searchFilterSQL(filters SearchFilters) (string, []any) {
	conditions, args := filters.where()
	if len(conditions) == 0 {
		return "", args
	}
	return "\n  AND (" + strings.Join(conditions, " AND ") + ")", args
}

func renderUnifiedSearchSQL(filters SearchFilters, columns, tail string, hasMappingSet bool) (string, []any) {
	activeGen, parentGen := searchActiveGenPre82, searchParentGenPre82
	if hasMappingSet {
		activeGen, parentGen = searchActiveGenSchema82, searchParentGenSchema82
	}
	predicate, args := searchFilterSQL(filters)
	return fmt.Sprintf(unifiedSearchSQLTemplate, columns,
		BodyRowIDBase, BodyRowIDBase, BodyRowIDBase, BodyRowIDBase,
		activeGen, parentGen, predicate, tail), args
}

func unifiedSearchSQL(filters SearchFilters) (string, []any) {
	return renderUnifiedSearchSQL(filters, unifiedSearchColumns, searchRankedTail, true)
}

func unifiedSearchExistsSQL(filters SearchFilters) (string, []any) {
	return renderUnifiedSearchSQL(filters, " 1", "LIMIT 1", true)
}

func unifiedSearchSQLOnConn(conn *sqlite.Conn, filters SearchFilters) (string, []any, error) {
	hasMappingSet, err := mappingSetColumnOnConn(conn)
	if err != nil {
		return "", nil, err
	}
	query, args := renderUnifiedSearchSQL(filters, unifiedSearchColumns, searchRankedTail, hasMappingSet)
	return query, args, nil
}

func unifiedSearchExistsSQLOnConn(conn *sqlite.Conn, filters SearchFilters) (string, []any, error) {
	hasMappingSet, err := mappingSetColumnOnConn(conn)
	if err != nil {
		return "", nil, err
	}
	query, args := renderUnifiedSearchSQL(filters, " 1", "LIMIT 1", hasMappingSet)
	return query, args, nil
}

// searchUnifiedOnConn runs the consolidated-index query on the caller's
// connection. The caller checks the rebuild flag first: while it is set
// search refuses instead of serving postings that may be stale.
func searchUnifiedOnConn(conn *sqlite.Conn, match string, limit, offset int, filters SearchFilters) ([]UnifiedSearchHit, error) {
	query, args, err := unifiedSearchSQLOnConn(conn, filters)
	if err != nil {
		return nil, fmt.Errorf("store: search the consolidated index for %q at offset %d with limit %d: %w", match, offset, limit, err)
	}
	args = append(append([]any{match}, args...), limit, offset)
	var hits []UnifiedSearchHit
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			hits = append(hits, UnifiedSearchHit{
				SessionID:   stmt.ColumnText(0),
				EntryIndex:  int(stmt.ColumnInt64(1)),
				Role:        stmt.ColumnText(2),
				Project:     stmt.ColumnText(3),
				ProjectHash: stmt.ColumnText(4),
				Snippet:     stmt.ColumnText(5),
				Rank:        stmt.ColumnFloat(6),
				Harness:     stmt.ColumnText(7),
				GitBranch:   stmt.ColumnText(8),
				GitRemote:   stmt.ColumnText(9),
				ProjectName: stmt.ColumnText(10),
				GitWorktree: stmt.ColumnText(11),
			})
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: search the consolidated index for %q at offset %d with limit %d: %w", match, offset, limit, err)
	}
	return hits, nil
}

const legacySearchColumns = `
    f.session_id,
    f.entry_index,
    e.role,
    COALESCE(p.canonical_cwd, s.project_hash, '') AS project,
    s.project_hash,
    snippet(session_entries_fts, -1, '[', ']', '…', 12) AS snippet,
    bm25(session_entries_fts) AS rank,
    s.model_harness,
    COALESCE(s.git_branch, ''),
    COALESCE(p.canonical_remote, ''),
    COALESCE(p.canonical_cwd, ''),
    COALESCE(s.git_worktree, '')`

// legacySearchSQLTemplate shares the legacy row universe between ranked and
// existence reads. The representation filter keeps converted sessions' leftover
// mirror rows from returning beside body hits.
const legacySearchSQLTemplate = `SELECT%s
FROM session_entries_fts f
JOIN session_entries e ON e.rowid = f.rowid
JOIN sessions s        ON s.session_id = f.session_id
LEFT JOIN projects p   ON p.project_hash = s.project_hash
WHERE session_entries_fts MATCH ?
  AND COALESCE(e.part_type, '') <> 'pi.carrier'
  AND NOT EXISTS (
    SELECT 1 FROM sessions s2
    JOIN session_generations g ON g.session_id = s2.session_id AND g.generation_id = s2.active_generation_id
    WHERE s2.session_id = e.session_id
  )
  AND NOT (
    e.depth > 0
    AND e.content_preview IS NOT NULL
    AND e.content_preview IS (
      SELECT pe.content_preview FROM session_entries pe
      WHERE pe.session_id = e.session_id AND pe.entry_index = e.parent_index
    )
  )%s
%s`

func renderLegacySearchSQL(filters SearchFilters, columns, tail string) (string, []any) {
	predicate, args := searchFilterSQL(filters)
	return fmt.Sprintf(legacySearchSQLTemplate, columns, predicate, tail), args
}

func legacySearchSQL(filters SearchFilters) (string, []any) {
	return renderLegacySearchSQL(filters, legacySearchColumns, searchRankedTail)
}

func legacySearchExistsSQL(filters SearchFilters) (string, []any) {
	return renderLegacySearchSQL(filters, " 1", "LIMIT 1")
}

// searchTableExists reports whether a table exists on the caller's connection.
func searchTableExists(conn *sqlite.Conn, table string) bool {
	found := false
	_ = sqlitex.Execute(conn, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, &sqlitex.ExecOptions{
		Args: []any{table},
		ResultFunc: func(*sqlite.Stmt) error {
			found = true
			return nil
		},
	})
	return found
}

// LegacySearchIndexExists reports whether the transition-window legacy index
// still exists.
func LegacySearchIndexExists(conn *sqlite.Conn) bool {
	return searchTableExists(conn, "session_entries_fts")
}

// UnifiedSearchIndexExists reports whether the consolidated index exists.
func UnifiedSearchIndexExists(conn *sqlite.Conn) bool {
	return searchTableExists(conn, "session_search_fts")
}

// SearchMergedOnConn runs the production transition-window search on the
// caller's connection: both indexes when both exist, otherwise whichever
// exists. Both sides are read with the full window so the merged pagination
// never skips a row that ranks past one side's bound. Pairs deduplicate by
// session and entry, with the unified body hit winning.
// Filters narrow both indexes before ranking and pagination; their zero value
// preserves the unfiltered SQL byte for byte.
func SearchMergedOnConn(conn *sqlite.Conn, match string, limit, offset int, filters SearchFilters) ([]UnifiedSearchHit, error) {
	legacy := LegacySearchIndexExists(conn)
	unified := UnifiedSearchIndexExists(conn)
	switch {
	case legacy && unified:
		window := limit + offset
		legacyHits, err := searchLegacyOnConn(conn, match, window, 0, filters)
		if err != nil {
			return nil, err
		}
		unifiedHits, err := searchUnifiedOnConn(conn, match, window, 0, filters)
		if err != nil {
			return nil, err
		}
		merged := append(append([]UnifiedSearchHit(nil), legacyHits...), unifiedHits...)
		sortUnifiedHits(merged)
		seen := make(map[string]struct{}, len(merged))
		deduped := merged[:0]
		for _, hit := range merged {
			key := hit.SessionID + "\x00" + fmt.Sprintf("%d", hit.EntryIndex)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			deduped = append(deduped, hit)
		}
		if offset >= len(deduped) {
			return nil, nil
		}
		end := offset + limit
		if end > len(deduped) {
			end = len(deduped)
		}
		return append([]UnifiedSearchHit(nil), deduped[offset:end]...), nil
	case unified:
		return searchUnifiedOnConn(conn, match, limit, offset, filters)
	case legacy:
		return searchLegacyOnConn(conn, match, limit, offset, filters)
	default:
		return nil, fmt.Errorf("store: search %q at offset %d with limit %d: no search index exists; run `peasant harvest index` to build one", match, offset, limit)
	}
}

func searchLegacyOnConn(conn *sqlite.Conn, match string, limit, offset int, filters SearchFilters) ([]UnifiedSearchHit, error) {
	query, args := legacySearchSQL(filters)
	args = append(append([]any{match}, args...), limit, offset)
	var hits []UnifiedSearchHit
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			hits = append(hits, UnifiedSearchHit{
				SessionID:   stmt.ColumnText(0),
				EntryIndex:  int(stmt.ColumnInt64(1)),
				Role:        stmt.ColumnText(2),
				Project:     stmt.ColumnText(3),
				ProjectHash: stmt.ColumnText(4),
				Snippet:     stmt.ColumnText(5),
				Rank:        stmt.ColumnFloat(6),
				Harness:     stmt.ColumnText(7),
				GitBranch:   stmt.ColumnText(8),
				GitRemote:   stmt.ColumnText(9),
				ProjectName: stmt.ColumnText(10),
				GitWorktree: stmt.ColumnText(11),
			})
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: search the legacy mirror index for %q at offset %d with limit %d: %w", match, offset, limit, err)
	}
	return hits, nil
}

// SearchMatchesAnyOnConn checks the same row universe as ranked search without
// ranking, snippets, ordering or merging. Each index read stops at its first
// match. The caller owns the snapshot, format validation and rebuild refusal.
func SearchMatchesAnyOnConn(conn *sqlite.Conn, match string, filters SearchFilters) (bool, error) {
	legacy := LegacySearchIndexExists(conn)
	unified := UnifiedSearchIndexExists(conn)
	if !legacy && !unified {
		return false, fmt.Errorf("store: check for search matches for %q: no search index exists; run `peasant harvest index` to build one", match)
	}
	if unified {
		query, args, err := unifiedSearchExistsSQLOnConn(conn, filters)
		if err != nil {
			return false, fmt.Errorf("store: check for search matches for %q: %w", match, err)
		}
		found, err := searchExistsOnConn(conn, query, append([]any{match}, args...))
		if err != nil || found {
			return found, err
		}
	}
	if legacy {
		query, args := legacySearchExistsSQL(filters)
		return searchExistsOnConn(conn, query, append([]any{match}, args...))
	}
	return false, nil
}

func searchExistsOnConn(conn *sqlite.Conn, query string, args []any) (bool, error) {
	found := false
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args:       args,
		ResultFunc: func(*sqlite.Stmt) error { found = true; return nil },
	}); err != nil {
		return false, fmt.Errorf("store: check for an indexed transcript match: %w; no match determination was made; run `peasant harvest verify --content` to inspect the index before retrying", err)
	}
	return found, nil
}

// HasAnySessions reports whether the store contains a session without counting
// the full table. It is used to explain an empty search result.
func (s *Store) HasAnySessions(ctx context.Context) (bool, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return false, fmt.Errorf("store: take connection to check for sessions: %w", err)
	}
	defer s.pool.Put(conn)
	found := false
	if err := sqlitex.ExecuteTransient(conn, `SELECT 1 FROM sessions LIMIT 1`, &sqlitex.ExecOptions{
		ResultFunc: func(*sqlite.Stmt) error { found = true; return nil },
	}); err != nil {
		return false, fmt.Errorf("store: check whether any sessions exist: %w; could not diagnose the empty result; retry the read", err)
	}
	return found, nil
}

func sortUnifiedHits(hits []UnifiedSearchHit) {
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Rank != hits[j].Rank {
			return hits[i].Rank < hits[j].Rank
		}
		if hits[i].SessionID != hits[j].SessionID {
			return hits[i].SessionID < hits[j].SessionID
		}
		return hits[i].EntryIndex < hits[j].EntryIndex
	})
}

// CheckSessionEntriesRowidCeiling enforces the disjoint rowid spaces: every
// session_entries rowid must stay below BodyRowIDBase, the FTS rowid base for
// bodies. It refuses with an actionable error when the ceiling is reached.
func (s *Store) CheckSessionEntriesRowidCeiling(ctx context.Context) error {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to check the rowid-space ceiling: %w", err)
	}
	defer s.pool.Put(conn)
	return checkSessionEntriesRowidCeilingOnConn(conn)
}

func checkSessionEntriesRowidCeilingOnConn(conn *sqlite.Conn) error {
	var maxRowid int64
	if err := sqlitex.ExecuteTransient(conn, `SELECT coalesce(max(rowid), 0) FROM session_entries`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			maxRowid = stmt.ColumnInt64(0)
			return nil
		},
	}); err != nil {
		return fmt.Errorf("store: read max(session_entries.rowid) for the rowid-space guard: %w", err)
	}
	if maxRowid >= BodyRowIDBase {
		return fmt.Errorf("store: max(session_entries.rowid) = %d reaches the body rowid base %d: the two FTS rowid spaces would meet and union hits could collide; nothing was indexed; re-allocate the store before writing more mirror rows", maxRowid, int64(BodyRowIDBase))
	}
	return nil
}

// SearchSizeReport is the harvest verify --content size-ratio report: the
// index bytes, the indexed text bytes, the live document count, the
// fresh-build estimate, the ratio, and the needs-optimize state.
type SearchSizeReport struct {
	IndexBytes         int64
	TextBytes          int64
	LiveDocs           int64
	FreshEstimateBytes float64
	Ratio              float64
	NeedsOptimize      bool
}

// SearchSizeReport measures the ratio of the index's page count to its live
// documents' fresh-build estimate and reports the needs-optimize state when
// the ratio exceeds SearchNeedsOptimizeRatio.
func (s *Store) SearchSizeReport(ctx context.Context) (SearchSizeReport, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return SearchSizeReport{}, fmt.Errorf("store: take connection to measure the search index size: %w", err)
	}
	defer s.pool.Put(conn)
	return searchSizeReportOnConn(conn)
}

func searchSizeReportOnConn(conn *sqlite.Conn) (SearchSizeReport, error) {
	var report SearchSizeReport
	if err := sqlitex.ExecuteTransient(conn, `SELECT coalesce(sum(pgsize), 0) FROM dbstat WHERE name LIKE 'session_search_fts%'`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			report.IndexBytes = stmt.ColumnInt64(0)
			return nil
		},
	}); err != nil {
		return SearchSizeReport{}, fmt.Errorf("store: measure the search index footprint from dbstat: %w; run `peasant harvest verify --content` again after freeing disk space", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `SELECT count(*), coalesce(sum(coalesce(length(content_preview), 0) + coalesce(length(tool_input), 0) + coalesce(length(tool_output), 0)), 0) FROM session_search_source`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			report.LiveDocs = stmt.ColumnInt64(0)
			report.TextBytes = stmt.ColumnInt64(1)
			return nil
		},
	}); err != nil {
		return SearchSizeReport{}, fmt.Errorf("store: measure the indexed text over the union view: %w", err)
	}
	if report.TextBytes <= 0 {
		report.FreshEstimateBytes = 0
		report.Ratio = 1
		report.NeedsOptimize = false
		return report, nil
	}
	report.FreshEstimateBytes = searchFreshBuildFactor * float64(report.TextBytes)
	if report.FreshEstimateBytes <= 0 {
		report.Ratio = 1
		report.NeedsOptimize = false
		return report, nil
	}
	report.Ratio = float64(report.IndexBytes) / report.FreshEstimateBytes
	report.NeedsOptimize = report.Ratio > SearchNeedsOptimizeRatio
	return report, nil
}

// verifyBodiesForDeleteOnConn verifies every body row of the given sessions
// before any delete: a row whose serialization fails to hash-match counts as
// untrusted. On the first mismatch it sets needs_rebuild on the same
// connection and reports true, so the caller deletes anyway and the
// whole-index rebuild clears the stale postings. A match means the BEFORE
// DELETE trigger un-indexes exactly.
func verifyBodiesForDeleteOnConn(conn *sqlite.Conn, sessionIDs []string) (bool, error) {
	if len(sessionIDs) == 0 {
		return false, nil
	}
	placeholders := make([]string, len(sessionIDs))
	args := make([]any, len(sessionIDs))
	for i, id := range sessionIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	query := `SELECT session_id, body_digest FROM session_entry_bodies WHERE session_id IN (` + strings.Join(placeholders, `,`) + `)`
	mismatch := false
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			if mismatch {
				return nil
			}
			sid, err := schema.NewSessionID(stmt.ColumnText(0))
			if err != nil {
				return err
			}
			_, trusted, err := trustBodyForDelete(conn, sid, stmt.ColumnText(1))
			if err != nil {
				return err
			}
			if !trusted {
				mismatch = true
			}
			return nil
		},
	}); err != nil {
		return false, fmt.Errorf("store: verify %d sessions' bodies before delete: %w; nothing was deleted", len(sessionIDs), err)
	}
	if mismatch {
		if err := SearchStateSetNeedsRebuild(context.Background(), conn); err != nil {
			return true, fmt.Errorf("store: flag the search index for rebuild after an untrusted delete: %w; the row was verified but the flag is not set — retry the delete", err)
		}
	}
	return mismatch, nil
}
