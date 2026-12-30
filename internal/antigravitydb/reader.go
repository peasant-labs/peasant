// Package antigravitydb provides a bounded, read-only SQLite reader for
// Antigravity's optional conversation_summaries.db index database.
//
// The ingest package keeps every direct SQLite execution call site inside its
// statically-inventoried OpenCode executor (opencode_candidates_test.go), so
// Antigravity CLI summary enrichment lives in this dedicated internal package.
// Connections open strictly read-only with mode=ro&immutable=1, enable and
// verify PRAGMA query_only=ON, install a deny-by-default authorizer over
// allowlisted non-prose metadata columns only, and omit raw filesystem paths
// from returned error messages.
package antigravitydb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

var allowedSchemaCols = map[string]bool{
	"":     true,
	"name": true,
	"type": true,
	"sql":  true,
}

var allowedSummaryCols = map[string]bool{
	"conversation_id":        true,
	"workspace_uris":         true,
	"parent_conversation_id": true,
	"agent_name":             true,
	"last_modified_time":     true,
}

// Row holds the non-prose metadata columns allowed from conversation_summaries.
type Row struct {
	WorkspaceURIsRaw     string
	ParentConversationID string
	AgentName            string
	LastModifiedTime     string
}

// Reader queries optional non-prose metadata for single Antigravity sessions
// from a read-only conversation_summaries.db connection.
type Reader struct {
	conn                 *sqlite.Conn
	stmt                 *sqlite.Stmt
	idxWorkspaceURIs     int
	idxParentID          int
	idxAgentName         int
	idxLastModified      int
	hasQueryableMetadata bool
}

// OpenConn opens dbPath read-only with mode=ro&immutable=1, enables and
// verifies PRAGMA query_only=ON, and installs a deny-by-default authorizer.
func OpenConn(ctx context.Context, dbPath string, busyTimeout time.Duration) (*sqlite.Conn, error) {
	uri := url.URL{Scheme: "file", Path: dbPath}
	query := uri.Query()
	query.Set("mode", "ro")
	query.Set("immutable", "1")
	uri.RawQuery = query.Encode()

	conn, err := sqlite.OpenConn(uri.String(), sqlite.OpenReadOnly|sqlite.OpenURI|sqlite.OpenPrivateCache)
	if err != nil {
		return nil, fmt.Errorf("antigravitydb.OpenConn: failed to open summaries database read-only (code %s)", sqlite.ErrCode(err))
	}
	if busyTimeout > 0 {
		conn.SetBusyTimeout(busyTimeout)
	}
	if err := guardConn(ctx, conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
}

// guardConn makes conn refuse every write and every read outside the
// allowlist. It leaves conn open when it fails: the caller closes it after the
// interrupt is restored, because a closed connection takes no interrupt.
func guardConn(ctx context.Context, conn *sqlite.Conn) error {
	oldInterrupt := conn.SetInterrupt(ctx.Done())
	defer conn.SetInterrupt(oldInterrupt)

	if err := sqlitex.ExecuteTransient(conn, "PRAGMA query_only = ON", nil); err != nil {
		return fmt.Errorf("antigravitydb.OpenConn: enable PRAGMA query_only: %w", err)
	}
	if err := conn.SetAuthorizer(sqlite.AuthorizeFunc(authorizeSQLite)); err != nil {
		return fmt.Errorf("antigravitydb.OpenConn: install SQLite authorizer: %w", err)
	}
	var queryOnly int64
	if err := sqlitex.ExecuteTransient(conn, "PRAGMA query_only", &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			queryOnly = stmt.ColumnInt64(0)
			return nil
		},
	}); err != nil {
		return fmt.Errorf("antigravitydb.OpenConn: verify PRAGMA query_only: %w", err)
	}
	if queryOnly != 1 {
		return fmt.Errorf("antigravitydb.OpenConn: PRAGMA query_only verified %d instead of 1", queryOnly)
	}
	return nil
}

func authorizeSQLite(action sqlite.Action) sqlite.AuthResult {
	switch action.Type() {
	case sqlite.OpSelect, sqlite.OpFunction:
		return sqlite.AuthResultOK
	case sqlite.OpPragma:
		if strings.EqualFold(action.Pragma(), "query_only") && action.PragmaArg() == "" {
			return sqlite.AuthResultOK
		}
		if strings.EqualFold(action.Pragma(), "table_info") {
			arg := action.PragmaArg()
			if arg == "" || strings.EqualFold(arg, "conversation_summaries") {
				return sqlite.AuthResultOK
			}
		}
		return sqlite.AuthResultDeny
	case sqlite.OpRead:
		if db := action.Database(); db != "" && !strings.EqualFold(db, "main") {
			return sqlite.AuthResultDeny
		}
		table := strings.ToLower(action.Table())
		col := strings.ToLower(action.Column())
		switch table {
		case "sqlite_master", "sqlite_schema":
			if allowedSchemaCols[col] {
				return sqlite.AuthResultOK
			}
		case "conversation_summaries":
			if allowedSummaryCols[col] {
				return sqlite.AuthResultOK
			}
		}
		return sqlite.AuthResultDeny
	default:
		return sqlite.AuthResultDeny
	}
}

// OpenReader opens a read-only guarded conversation_summaries.db reader and
// prepares a bounded per-session lookup statement over allowed columns.
func OpenReader(ctx context.Context, dbPath string, busyTimeout time.Duration) (*Reader, error) {
	conn, err := OpenConn(ctx, dbPath, busyTimeout)
	if err != nil {
		return nil, err
	}
	reader, err := prepareReader(ctx, conn)
	if err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return reader, nil
}

// prepareReader reads which columns the database has and prepares the lookup.
// Like guardConn, it leaves conn open when it fails.
func prepareReader(ctx context.Context, conn *sqlite.Conn) (*Reader, error) {
	oldInterrupt := conn.SetInterrupt(ctx.Done())
	defer conn.SetInterrupt(oldInterrupt)

	var tableFound bool
	if err := sqlitex.ExecuteTransient(conn, `SELECT name FROM sqlite_schema WHERE type = 'table' AND name = 'conversation_summaries' LIMIT 1`, &sqlitex.ExecOptions{
		ResultFunc: func(*sqlite.Stmt) error {
			tableFound = true
			return nil
		},
	}); err != nil {
		return nil, err
	}
	if !tableFound {
		return &Reader{conn: conn}, nil
	}

	cols := make(map[string]bool)
	if err := sqlitex.ExecuteTransient(conn, `PRAGMA table_info(conversation_summaries)`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			cols[strings.ToLower(stmt.ColumnText(1))] = true
			return nil
		},
	}); err != nil {
		return nil, err
	}
	if !cols["conversation_id"] {
		return &Reader{conn: conn}, nil
	}

	reader := &Reader{
		conn:             conn,
		idxWorkspaceURIs: -1,
		idxParentID:      -1,
		idxAgentName:     -1,
		idxLastModified:  -1,
	}
	var selected []string
	if cols["workspace_uris"] {
		reader.idxWorkspaceURIs = len(selected)
		selected = append(selected, "workspace_uris")
	}
	if cols["parent_conversation_id"] {
		reader.idxParentID = len(selected)
		selected = append(selected, "parent_conversation_id")
	}
	if cols["agent_name"] {
		reader.idxAgentName = len(selected)
		selected = append(selected, "agent_name")
	}
	if cols["last_modified_time"] {
		reader.idxLastModified = len(selected)
		selected = append(selected, "last_modified_time")
	}
	if len(selected) == 0 {
		return reader, nil
	}
	querySQL := fmt.Sprintf("SELECT %s FROM conversation_summaries WHERE conversation_id = ?1 LIMIT 1", strings.Join(selected, ", "))
	stmt, err := conn.Prepare(querySQL)
	if err != nil {
		return nil, err
	}
	reader.stmt = stmt
	reader.hasQueryableMetadata = true
	return reader, nil
}

// Close finalizes the prepared statement and closes the SQLite connection.
func (r *Reader) Close() error {
	if r == nil {
		return nil
	}
	var err error
	if r.stmt != nil {
		err = errors.Join(err, r.stmt.Finalize())
		r.stmt = nil
	}
	if r.conn != nil {
		err = errors.Join(err, r.conn.Close())
		r.conn = nil
	}
	return err
}

// Lookup fetches the single summary row for conversationID if present.
func (r *Reader) Lookup(ctx context.Context, conversationID string) (Row, bool, error) {
	if r == nil || !r.hasQueryableMetadata || r.stmt == nil {
		return Row{}, false, nil
	}
	oldInterrupt := r.conn.SetInterrupt(ctx.Done())
	defer r.conn.SetInterrupt(oldInterrupt)
	defer func() {
		_ = r.stmt.Reset()
		_ = r.stmt.ClearBindings()
	}()

	r.stmt.BindText(1, conversationID)
	hasRow, err := r.stmt.Step()
	if err != nil || !hasRow {
		return Row{}, false, err
	}
	var row Row
	if r.idxWorkspaceURIs >= 0 {
		row.WorkspaceURIsRaw = r.stmt.ColumnText(r.idxWorkspaceURIs)
	}
	if r.idxParentID >= 0 {
		row.ParentConversationID = r.stmt.ColumnText(r.idxParentID)
	}
	if r.idxAgentName >= 0 {
		row.AgentName = r.stmt.ColumnText(r.idxAgentName)
	}
	if r.idxLastModified >= 0 {
		row.LastModifiedTime = r.stmt.ColumnText(r.idxLastModified)
	}
	return row, true, nil
}
