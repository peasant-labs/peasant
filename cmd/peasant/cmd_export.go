package main

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

// BuildExportCommand constructs the export command tree.
func BuildExportCommand() *cobra.Command {
	exportCmd := &cobra.Command{
		Use:   "export",
		Short: "Export session data, annotations, and schemas",
		Long: `Export session data, annotations, and schemas.

` + exportRedactionHelp,
	}

	exportCmd.AddCommand(
		buildExportSessionsCommand(),    // session transcript export
		buildExportAnnotationsCommand(), // annotation JSONL export
		buildExportSchemaCommand(),      // annotation schema export (renamed from eee)
		buildExportFrictionCommand(),    // friction episode export (moved from annotate export)
	)
	return exportCmd
}

// buildExportSchemaCommand constructs the `peasant export schema` subcommand.
// The --shape flag selects the output schema; currently only "eee" (EveryEvalEver) is supported.
func buildExportSchemaCommand() *cobra.Command {
	var (
		jsonOutput   bool
		statusFilter string
		includeAll   bool
		shape        string
	)

	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Export annotation types as structured schema configs",
		Long: `Export Peasant annotation types to a structured schema format.

Use --shape to select the output format:
  eee  (default) — EveryEvalEver metric configs

Maps Peasant annotation types to EEE metric types:
  - enumerated + text        -> categorical (nominal or ordinal)
  - described  + real/integer -> numeric (continuous)
  - described/enumerated + boolean -> boolean
  - described  + text        -> categorical (nominal)

Output includes configs array and summary statistics.

` + exportRedactionHelp,
		RunE: func(cmd *cobra.Command, args []string) error {
			if shape != "eee" {
				return fmt.Errorf(
					"export schema: unsupported --shape %q\n"+
						"What went wrong: the requested schema shape is not recognized.\n"+
						"Where: export schema command, --shape flag.\n"+
						"Fix: use --shape=eee (the only currently supported value).",
					shape,
				)
			}

			redaction, err := newExportRedaction(cmd)
			if err != nil {
				return err
			}
			db, cleanup, err := openDB(cmd)
			if err != nil {
				return err
			}
			defer cleanup()

			ctx := cmd.Context()

			// Build filter from flags.
			var status, origin string
			if statusFilter != "" {
				status = statusFilter
			} else if !includeAll {
				status = string(schema.StatusActive)
			}
			_ = origin // origin filter not exposed via CLI yet

			types, err := db.ListAnnotationTypes(ctx, status, origin)
			if err != nil {
				return fmt.Errorf("list annotation types: %w", err)
			}

			result, err := export.ExportEEE(types)
			if err != nil {
				return fmt.Errorf("export: %w", err)
			}
			result, err = redactExported(redaction, result, "annotation schema")
			if err != nil {
				return err
			}

			if jsonOutput {
				err = printExportJSON(cmd.OutOrStdout(), result)
			} else {
				printExportSummary(cmd.OutOrStdout(), result)
			}
			if err == nil {
				redaction.notice()
			}
			return err
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, defaults.JSONFlagName, false, "Output as JSON instead of human-readable")
	cmd.Flags().StringVar(&statusFilter, "status", "", "Filter by annotation type status (active, proposed, deprecated, retired)")
	cmd.Flags().BoolVar(&includeAll, "all", false, "Include deprecated and retired types")
	cmd.Flags().StringVar(&shape, "shape", "eee", "Schema shape to export (currently only 'eee')")
	registerUnredacted(cmd)

	return cmd
}

// buildExportFrictionCommand constructs the `peasant export friction` subcommand.
// Exports friction episode annotations as CSV or JSON.
// This was previously available as `peasant annotate export`.
func buildExportFrictionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "friction",
		Short: "Export friction episode annotations as CSV or JSON",
		Long: `Export friction episode annotations as CSV or JSON.

` + exportRedactionHelp,
		RunE: runAnnotateExport,
	}
	cmd.Flags().Bool(defaults.JSONFlagName, false, "Output as JSON instead of CSV")
	cmd.Flags().String("annotator", "", "Filter by annotator name (e.g., 'llm-judge:claude-opus-4-6', 'human-cli')")
	cmd.Flags().String("session", "", "Filter to a specific session ID")
	cmd.Flags().Bool("paired", false, "Pair human and agent annotations per session for agreement analysis")
	cmd.Flags().Bool("summary", false, "Output per-session summary instead of per-episode detail")
	registerUnredacted(cmd)

	return cmd
}

// frictionExportRow is the per-annotation row shape for friction episode exports.
type frictionExportRow struct {
	SessionID     string   `json:"session_id"`
	Value         string   `json:"value"`
	Annotator     string   `json:"annotator"`
	AnnotatorKind string   `json:"annotator_kind"`
	Confidence    *float64 `json:"confidence,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	StartEntry    *int     `json:"start_entry,omitempty"`
	EndEntry      *int     `json:"end_entry,omitempty"`
	CreatedAt     int64    `json:"created_at"`
}

// runAnnotateExport queries friction episode annotations and outputs as CSV or JSON.
func runAnnotateExport(cmd *cobra.Command, _ []string) error {
	asJSON, _ := cmd.Flags().GetBool(defaults.JSONFlagName)
	annotator, _ := cmd.Flags().GetString("annotator")
	sessionFilter, _ := cmd.Flags().GetString("session")
	paired, _ := cmd.Flags().GetBool("paired")
	summary, _ := cmd.Flags().GetBool("summary")

	redaction, err := newExportRedaction(cmd)
	if err != nil {
		return err
	}
	rows, err := queryFrictionAnnotations(cmd, annotator, sessionFilter)
	if err != nil {
		return err
	}

	if len(rows) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No friction episode annotations found.")
		return nil
	}
	// Every format below prints these rows, so they are redacted once here.
	rows, err = redactExported(redaction, rows, "friction annotations")
	if err != nil {
		return err
	}

	switch {
	case summary:
		err = exportSessionSummary(cmd, rows, asJSON, redaction)
	case paired:
		err = exportPaired(cmd, rows, asJSON)
	case asJSON:
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		err = enc.Encode(rows)
	default:
		writeFrictionCSV(cmd.OutOrStdout(), rows)
	}
	if err == nil {
		redaction.notice()
	}
	return err
}

func writeFrictionCSV(out io.Writer, rows []frictionExportRow) {
	w := csv.NewWriter(out)
	w.Write([]string{"session_id", "value", "annotator", "annotator_kind", "confidence", "reason", "start_entry", "end_entry", "created_at"})
	for _, r := range rows {
		conf := ""
		if r.Confidence != nil {
			conf = strconv.FormatFloat(*r.Confidence, 'f', 2, 64)
		}
		start, end := "", ""
		if r.StartEntry != nil {
			start = strconv.Itoa(*r.StartEntry)
		}
		if r.EndEntry != nil {
			end = strconv.Itoa(*r.EndEntry)
		}
		w.Write([]string{
			r.SessionID, r.Value, r.Annotator, r.AnnotatorKind,
			conf, r.Reason, start, end,
			strconv.FormatInt(r.CreatedAt, 10),
		})
	}
	w.Flush()
}

// queryFrictionAnnotations builds and executes the friction episode annotation query.
func queryFrictionAnnotations(cmd *cobra.Command, annotator, sessionFilter string) (_ []frictionExportRow, retErr error) {
	db, cleanup, err := openDB(cmd)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	var conditions []string
	var args []any

	conditions = append(conditions, "t.type_id = 'research.friction_episode'")
	conditions = append(conditions, "a.superseded_by IS NULL")

	if annotator != "" {
		conditions = append(conditions, "ann.name = ?")
		args = append(args, annotator)
	}
	if sessionFilter != "" {
		conditions = append(conditions, "COALESCE(ats.session_id, ate.session_id) = ?")
		args = append(args, sessionFilter)
	}

	where := "WHERE " + strings.Join(conditions, " AND ")

	query := fmt.Sprintf(`SELECT
		COALESCE(ats.session_id, ate.session_id) as session_id,
		a.value,
		ann.name as annotator_name,
		ak.name as annotator_kind,
		a.confidence,
		a.reason,
		ate.entry_index,
		ate.end_index,
		a.created_at
	FROM annotations a
	JOIN annotation_types t ON t.id = a.annotation_type_id
	JOIN annotators ann ON ann.id = a.annotator_id
	JOIN annotator_kinds ak ON ak.id = ann.kind_id
	LEFT JOIN annotation_target_sessions ats ON ats.annotation_id = a.id
	LEFT JOIN annotation_target_entries ate ON ate.annotation_id = a.id
	%s
	ORDER BY COALESCE(ats.session_id, ate.session_id), a.created_at`, where)

	pool := db.Pool()
	conn, connErr := pool.Take(cmd.Context())
	if connErr != nil {
		return nil, fmt.Errorf("take connection: %w", connErr)
	}
	defer pool.Put(conn)
	endSnapshot := sqlitex.Save(conn)
	defer endSnapshot(&retErr)

	var rows []frictionExportRow
	stmt, _, stmtErr := conn.PrepareTransient(query)
	if stmtErr != nil {
		return nil, fmt.Errorf("prepare export query: %w", stmtErr)
	}
	defer stmt.Finalize()

	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			stmt.BindText(i+1, v)
		}
	}

	for {
		hasRow, stepErr := stmt.Step()
		if stepErr != nil {
			return nil, fmt.Errorf("step: %w", stepErr)
		}
		if !hasRow {
			break
		}
		row := frictionExportRow{
			SessionID:     stmt.ColumnText(0),
			Value:         stmt.ColumnText(1),
			Annotator:     stmt.ColumnText(2),
			AnnotatorKind: stmt.ColumnText(3),
			Reason:        stmt.ColumnText(5),
			CreatedAt:     stmt.ColumnInt64(8),
		}
		if stmt.ColumnType(4) != sqlite.TypeNull { // confidence not null
			c := stmt.ColumnFloat(4)
			row.Confidence = &c
		}
		if stmt.ColumnType(6) != sqlite.TypeNull { // entry_index not null
			idx := stmt.ColumnInt(6)
			row.StartEntry = &idx
		}
		if stmt.ColumnType(7) != sqlite.TypeNull { // entry_end_index not null
			end := stmt.ColumnInt(7)
			row.EndEntry = &end
		}
		// COALESCE in the query handles both session-targeted and entry-targeted annotations.
		rows = append(rows, row)
	}

	coordinateSessions := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.StartEntry != nil {
			coordinateSessions = append(coordinateSessions, row.SessionID)
		}
	}
	if err := validateIndexStringIDsOnConn(db, conn, coordinateSessions); err != nil {
		return nil, err
	}
	return rows, nil
}

// exportPaired groups annotations by session and shows human vs agent side by side.
func exportPaired(cmd *cobra.Command, rows []frictionExportRow, asJSON bool) error {
	type pairedSession struct {
		SessionID string              `json:"session_id"`
		Human     []frictionExportRow `json:"human"`
		Agent     []frictionExportRow `json:"agent"`
	}

	sessions := make(map[string]*pairedSession)
	var order []string

	for _, r := range rows {
		ps, ok := sessions[r.SessionID]
		if !ok {
			ps = &pairedSession{SessionID: r.SessionID}
			sessions[r.SessionID] = ps
			order = append(order, r.SessionID)
		}
		if r.AnnotatorKind == "human" {
			ps.Human = append(ps.Human, r)
		} else {
			ps.Agent = append(ps.Agent, r)
		}
	}

	var result []pairedSession
	for _, sid := range order {
		result = append(result, *sessions[sid])
	}

	if asJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}

	// Text summary
	for _, ps := range result {
		fmt.Fprintf(cmd.OutOrStdout(), "\n=== %s ===\n", ps.SessionID)
		fmt.Fprintf(cmd.OutOrStdout(), "  Human annotations: %d\n", len(ps.Human))
		for _, a := range ps.Human {
			fmt.Fprintf(cmd.OutOrStdout(), "    - %s: %s\n", a.Value, a.Reason)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "  Agent annotations: %d\n", len(ps.Agent))
		for _, a := range ps.Agent {
			fmt.Fprintf(cmd.OutOrStdout(), "    - %s: %s\n", a.Value, a.Reason)
		}
	}
	return nil
}

// sessionSummaryRow is the per-session aggregation for summary exports.
type sessionSummaryRow struct {
	SessionID     string  `json:"session_id"`
	Project       string  `json:"project"`
	UserMessages  int     `json:"user_messages"`
	TotalTurns    int     `json:"total_turns"`
	DurationMins  int     `json:"duration_mins"`
	Injected      bool    `json:"injected"`
	Episodes      int     `json:"episodes"`
	BadHandoff    int     `json:"bad_handoff"`
	BadOutput     int     `json:"bad_output"`
	BadProcess    int     `json:"bad_process"`
	AvgConfidence float64 `json:"avg_confidence"`
}

// exportSessionSummary aggregates friction episodes per session and outputs as CSV or JSON.
func exportSessionSummary(cmd *cobra.Command, rows []frictionExportRow, asJSON bool, redaction exportRedaction) (retErr error) {
	db, cleanup, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	ctx := cmd.Context()

	// Get injection windows for tagging.
	windows, _ := db.InjectionWindows(ctx)

	sessions := make(map[string]*sessionSummaryRow)
	var order []string

	for _, r := range rows {
		s, ok := sessions[r.SessionID]
		if !ok {
			s = &sessionSummaryRow{SessionID: r.SessionID}
			sessions[r.SessionID] = s
			order = append(order, r.SessionID)
		}
		s.Episodes++
		switch r.Value {
		case "bad_handoff":
			s.BadHandoff++
		case "bad_output":
			s.BadOutput++
		case "bad_process":
			s.BadProcess++
		}
		if r.Confidence != nil {
			s.AvgConfidence += *r.Confidence
		}
	}

	// Enrich with session metadata from DB.
	pool := db.Pool()
	conn, connErr := pool.Take(ctx)
	if connErr != nil {
		return fmt.Errorf("take connection: %w", connErr)
	}
	defer pool.Put(conn)
	endSnapshot := sqlitex.Save(conn)
	defer endSnapshot(&retErr)
	if err := validateIndexStringIDsOnConn(db, conn, order); err != nil {
		return fmt.Errorf("export friction summary: verify selected indexes before counting turns: %w", err)
	}

	for _, sid := range order {
		s := sessions[sid]

		// Get session metadata.
		if err := sqlitex.ExecuteTransient(conn, `
			SELECT
				COALESCE(p.canonical_cwd, ''),
				s.start_ms,
				s.end_ms
			FROM sessions s
			LEFT JOIN projects p ON s.project_hash = p.project_hash
			WHERE s.session_id = ?
		`, &sqlitex.ExecOptions{
			Args: []any{sid},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				// Hide the path before its last part is taken: the last part of a
				// home directory is the username.
				cwd, err := redactExported(redaction, stmt.ColumnText(0), "project path")
				if err != nil {
					return err
				}
				// Extract project name from path.
				if cwd != "" {
					parts := strings.Split(cwd, "/")
					s.Project = parts[len(parts)-1]
				}
				startMs := stmt.ColumnInt64(1)
				endMs := stmt.ColumnInt64(2)
				if endMs > startMs {
					s.DurationMins = int((endMs - startMs) / 60000)
				}
				// Check injection status.
				for _, w := range windows {
					wEnd := w.EndMs
					if wEnd == 0 {
						wEnd = time.Now().UnixMilli()
					}
					if startMs >= w.StartMs && startMs <= wEnd {
						s.Injected = true
						break
					}
				}
				return nil
			},
		}); err != nil {
			return fmt.Errorf("export friction summary: read metadata for %s: %w", sid, err)
		}

		// Get turn counts from the session's current representation: mapped
		// body rows for harmonized sessions, the mirror otherwise (file-backed
		// sessions still own their mirror).
		countQuery := `
			SELECT
				COUNT(*) FILTER (WHERE role = 'user' AND depth = 0),
				COUNT(*)
			FROM session_entries WHERE session_id = ?
		`
		countArgs := []any{sid}
		var generationID any
		if err := sqlitex.ExecuteTransient(conn, `SELECT s.active_generation_id FROM sessions s
WHERE s.session_id = ?
AND EXISTS (SELECT 1 FROM session_generations g WHERE g.session_id = s.session_id AND g.generation_id = s.active_generation_id)`, &sqlitex.ExecOptions{
			Args: []any{sid},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				if stmt.ColumnType(0) != sqlite.TypeNull {
					generationID = stmt.ColumnText(0)
				}
				return nil
			},
		}); err != nil {
			return fmt.Errorf("export friction summary: resolve representation for %s: %w", sid, err)
		}
		if generationID, ok := generationID.(string); ok {
			countQuery = `
				SELECT
					COUNT(*) FILTER (WHERE b.role = 'user' AND b.depth = 0),
					COUNT(*)
				FROM session_generation_entries m
				JOIN session_entry_bodies b
				  ON b.session_id = m.session_id AND b.body_digest = m.body_digest
				WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = 0
			`
			countArgs = []any{sid, generationID}
		}
		if err := sqlitex.ExecuteTransient(conn, countQuery, &sqlitex.ExecOptions{
			Args: countArgs,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				s.UserMessages = stmt.ColumnInt(0)
				s.TotalTurns = stmt.ColumnInt(1)
				return nil
			},
		}); err != nil {
			return fmt.Errorf("export friction summary: count entries for %s: %w", sid, err)
		}
	}

	// Finalize averages.
	for _, s := range sessions {
		if s.Episodes > 0 {
			s.AvgConfidence /= float64(s.Episodes)
		}
	}

	var result []sessionSummaryRow
	for _, sid := range order {
		result = append(result, *sessions[sid])
	}
	// The project name joins the rows after they were redacted.
	result, err = redactExported(redaction, result, "friction summary")
	if err != nil {
		return err
	}

	if asJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}

	w := csv.NewWriter(cmd.OutOrStdout())
	w.Write([]string{"session_id", "project", "user_messages", "total_turns", "duration_mins", "injected", "episodes", "bad_handoff", "bad_output", "bad_process", "avg_confidence"})
	for _, s := range result {
		injected := "false"
		if s.Injected {
			injected = "true"
		}
		w.Write([]string{
			s.SessionID,
			s.Project,
			strconv.Itoa(s.UserMessages),
			strconv.Itoa(s.TotalTurns),
			strconv.Itoa(s.DurationMins),
			injected,
			strconv.Itoa(s.Episodes),
			strconv.Itoa(s.BadHandoff),
			strconv.Itoa(s.BadOutput),
			strconv.Itoa(s.BadProcess),
			strconv.FormatFloat(s.AvgConfidence, 'f', 2, 64),
		})
	}
	w.Flush()
	return nil
}

// printExportJSON outputs the EEE export result as JSON.
func printExportJSON(w io.Writer, result *export.ExportResult[export.EEEMetricConfig]) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

// printExportSummary outputs the human-readable EEE export summary.
func printExportSummary(w io.Writer, result *export.ExportResult[export.EEEMetricConfig]) {
	fmt.Fprintf(w, "EveryEvalEver Export\n")
	fmt.Fprintf(w, "====================\n\n")

	if result.TotalTypes == 0 {
		fmt.Fprintln(w, "No annotation types found matching the filter.")
		return
	}

	fmt.Fprintf(w, "Metric Configs (%d total):\n\n", result.TotalTypes)

	var categorical, numeric, boolean int
	for _, mc := range result.Configs {
		fmt.Fprintf(w, "  %-40s  type=%-12s", mc.Name, mc.Type)
		if mc.Scale != "" {
			fmt.Fprintf(w, "  scale=%s", mc.Scale)
		}
		if len(mc.Categories) > 0 {
			fmt.Fprintf(w, "  categories=%v", mc.Categories)
		}
		if mc.Range != nil {
			fmt.Fprintf(w, "  range=[%.1f, %.1f]", mc.Range.Min, mc.Range.Max)
		}
		if mc.LowerIsBetter != nil {
			fmt.Fprintf(w, "  lower_is_better=%v", *mc.LowerIsBetter)
		}
		fmt.Fprintln(w)

		switch mc.Type {
		case export.EEEMetricCategorical:
			categorical++
		case export.EEEMetricNumeric:
			numeric++
		case export.EEEMetricBoolean:
			boolean++
		}
	}

	fmt.Fprintf(w, "\nSummary: %d categorical, %d numeric, %d boolean\n",
		categorical, numeric, boolean)
}

// buildExportSessionsCommand constructs the `peasant export sessions` subcommand.
// Exports session transcripts as JSON files with full turn content (not truncated).
// Each session is written to <output-dir>/<session-id>.json.
func buildExportSessionsCommand() *cobra.Command {
	var (
		outputDir  string
		lastGood   bool
		jsonOutput bool
		toStdout   bool
	)

	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "Export session transcripts as JSON",
		Long: `Export session transcripts as JSON files with full turn content.

Each session uses a coherent snapshot of stored input and indexed coordinates,
producing a JSON envelope with full content. Stale or unproven inputs are refused.

A session that keeps a newer incomplete attempt beside its last-good generation
is refused by default: the newer attempt is never exported as the session, and
the last-good content is not leaked past the refusal. Pass --last-good to export
the last-good full authority explicitly.

Requires either --session for a single session or --sessions-from for a batch.
--sessions-from reads a file, or standard input when the value is -, holding one
id per line or the JSON array that 'peasant sessions list --json' prints.

With --json, stdout holds one JSON document: the sessions exported, the refusal
count by reason, and a warnings array naming every session that was refused. A
refused session is also reported on stderr with the reason stored for it and the
command that repairs it, and a run over more than one session ends with a
one-line summary on stderr: exported, refused, and why.

The command exits 1 when it refuses any session. The sessions it did export
stay written.

With --stdout and --session, the one session's transcript is written to stdout
instead of a file: the same JSON document the file would hold, followed by a
newline, and nothing else. No file or directory is created. The document is
built and checked in full before the first byte is written, so a refused,
stale, incomplete, or missing session writes nothing to stdout; its reason and
repair go to stderr and the command exits 1. Only a failure to write stdout
itself, such as a closed pipe, can leave a partial document, and it also exits
1, so treat stdout as a transcript only when the command exits 0. --stdout
cannot be combined with --sessions-from, --output-dir, or --json.

The instruction and memory files your agent loaded by itself, such as CLAUDE.md,
are left out unless you include them with --instructions include or --memory
include. ` + "`peasant config --help`" + ` shows how to set that for every transcript.

` + exportRedactionHelp,
		RunE: func(cmd *cobra.Command, args []string) error {
			if toStdout {
				if err := validateExportStdout(cmd); err != nil {
					return err
				}
			}
			sessionList, err := resolveExportSessionIDs(cmd)
			if err != nil {
				return err
			}
			sessionIDs := sessionList.IDs
			redaction, err := newExportRedaction(cmd)
			if err != nil {
				return err
			}

			if !toStdout {
				if err := ensureOutputDir(outputDir); err != nil {
					return fmt.Errorf(
						"export sessions: create output directory %q: %w\n"+
							"What went wrong: could not create the output directory.\n"+
							"Fix: check that the parent directory exists and is writable.",
						outputDir, err,
					)
				}
			}

			db, cleanup, err := openDB(cmd)
			if err != nil {
				return err
			}
			defer cleanup()

			cfg, err := loadCommandConfig(cmd, resolveConfigPath(cmd))
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			fs := &ingest.OSFileSystem{}
			filePolicy, err := loadedFilePolicy(cmd, cfg)
			if err != nil {
				return fmt.Errorf("export sessions: %w; nothing was exported", err)
			}
			var files loadedFilesReport

			warnings := clicontract.NewCollector(cmd.ErrOrStderr(), jsonOutput)
			refusals := map[string]int{}
			refuse := func(sid string, reason string, message string) {
				refusals[reason]++
				warnings.Warn(clicontract.Warning{Code: clicontract.WarningSessionRefused, SessionID: sid, Message: message})
			}
			for _, warning := range sessionList.Warnings() {
				warnings.Warn(warning)
			}
			exportedSessions := []exportedSession{}
			var succeeded, failed, repairable int
			for _, sid := range sessionIDs {
				// The default seam stays on the authority read; only the explicit
				// flag routes through the selected one. The last-good selection is
				// resolved server-side: the selector carries only the intent, and
				// the store picks the last-good authority itself. No session or
				// generation identifier is accepted from the caller.
				opts := redaction.options()
				if lastGood {
					opts.Selection = ingest.SessionReadSelection{LastGood: true}
				}
				var found loadedfiles.Found
				saved, choicesErr := savedFileChoices(ctx, db, sid)
				if choicesErr != nil {
					refuse(sid, exportRefusalOther, choicesErr.Error())
					failed++
					continue
				}
				opts.Keep, opts.Found = filePolicy.Keep(saved), &found
				exported, exportErr := exportSessionTranscript(ctx, db, fs, sid, opts, cfg.Output.BasePath)
				if exportErr != nil {
					refuse(sid, exportRefusalReason(exportErr), exportErr.Error())
					failed++
					var refusal *store.ContentCaptureRefusal
					if errors.As(exportErr, &refusal) && refusal.Repairable {
						repairable++
					}
					continue
				}

				sessionFiles := filePolicy.Result(saved, found)

				data, marshalErr := json.MarshalIndent(exported, "", "  ")
				if marshalErr != nil {
					refuse(sid, exportRefusalWrite, fmt.Sprintf("marshal JSON: %v", marshalErr))
					failed++
					continue
				}

				if toStdout {
					if writeErr := writeExportStdout(cmd.OutOrStdout(), data); writeErr != nil {
						refuse(sid, exportRefusalWrite, fmt.Sprintf("write stdout: %v", writeErr))
						failed++
						continue
					}
					succeeded++
					files.add(sid, sessionFiles)
					continue
				}

				outPath := filepath.Join(outputDir, sid+".json")

				// Atomic-write boundary: a failed export leaves an existing
				// target untouched. Marshal and redaction already validated
				// before this point, so stdout stays silent until the rename
				// commits the new bytes.
				if writeErr := writeFileAtomic(outPath, data, 0644); writeErr != nil {
					refuse(sid, exportRefusalWrite, fmt.Sprintf("write %s: %v", outPath, writeErr))
					failed++
					continue
				}

				// The count a reader is shown is the conversation turn count;
				// a payload from a producer older than it reports its turnCount.
				shownTurns := exported.TurnCount
				if exported.ConversationTurnCount != nil {
					shownTurns = int(*exported.ConversationTurnCount)
				}
				if !jsonOutput {
					fmt.Fprintf(cmd.OutOrStdout(), "exported %s -> %s (%d turns)\n", sid, outPath, shownTurns)
				}
				exportedSessions = append(exportedSessions, exportedSession{SessionID: sid, Path: outPath, Turns: shownTurns, LoadedFiles: jsonLoadedFilesOf(sid, sessionFiles, exportCommand), UnknownAgentData: found.UnknownKinds, LoadedFilesNotFound: found.Unplaced})
				files.add(sid, sessionFiles)
				succeeded++
			}

			if succeeded > 0 {
				redaction.notice()
				if !jsonOutput {
					files.print(cmd.ErrOrStderr(), exportCommand, false)
				}
			}
			// A bulk run ends with one summary line on stderr, so the refusals
			// and their reasons are visible without reading every warning.
			if len(sessionIDs) > 1 {
				fmt.Fprintln(cmd.ErrOrStderr(), exportSummaryLine(succeeded, len(sessionIDs), failed, repairable, refusals))
			}
			if jsonOutput {
				doc := exportSessionsDocument{
					Exported:       succeeded,
					Refused:        failed,
					RefusalReasons: refusals,
					Sessions:       exportedSessions,
					Meta:           warnings.Meta("", ""),
				}
				if err := clicontract.WriteJSON(cmd.OutOrStdout(), doc); err != nil {
					return err
				}
			}

			if failed > 0 {
				// The report above is complete, so the flag usage would only bury it.
				cmd.SilenceUsage = true
			}
			if succeeded > 0 && failed > 0 {
				return fmt.Errorf(
					"export sessions: %d of %d session(s) refused\n"+
						"What went wrong: the other sessions were exported, but these were not.\n"+
						"Fix: check the warnings above for why each was refused and what repairs it.",
					failed, len(sessionIDs),
				)
			}
			if succeeded == 0 && failed > 0 {
				return fmt.Errorf(
					"export sessions: all %d session(s) failed to export\n"+
						"What went wrong: no sessions were successfully exported.\n"+
						"Fix: check the warnings above for details on each failure.",
					failed,
				)
			}

			return nil
		},
	}

	cmd.Flags().String("session", "", "Single session ID to export")
	clicontract.RegisterSessionsFrom(cmd)
	// The earlier spelling keeps working, hidden, so existing scripts run.
	clicontract.AliasSessionsFrom(cmd, "session-from-file")
	cmd.Flags().StringVar(&outputDir, "output-dir", ".", "Directory to write exported session JSON files")
	cmd.Flags().BoolVar(&jsonOutput, defaults.JSONFlagName, false, "Print one JSON document of the exported sessions and warnings on stdout")
	cmd.Flags().BoolVar(&toStdout, "stdout", false, "Write the one --session transcript JSON document to stdout instead of a file; nothing else is written to stdout")
	cmd.Flags().BoolVar(&lastGood, "last-good", false, "Export the last-good full transcript when a newer incomplete attempt is kept beside it. Without it such a session is refused rather than exporting the incomplete attempt; the store resolves the last-good authority server-side, so no session or generation identifier is accepted")
	registerUnredacted(cmd)
	registerLoadedFileFlags(cmd)

	return cmd
}

// exportCommand is the command a message about the files of an export names.
const exportCommand = "peasant export sessions"

// validateExportStdout refuses --stdout unless it names exactly one session
// through --session and asks for no file or summary document.
func validateExportStdout(cmd *cobra.Command) error {
	for _, conflict := range []string{clicontract.SessionsFromFlag, "output-dir", defaults.JSONFlagName} {
		if cmd.Flags().Changed(conflict) {
			return clicontract.NewUsageError(fmt.Sprintf(
				"%s: conflicting flags --stdout and --%s\n"+
					"What went wrong: both --stdout and --%s were provided.\n"+
					"Why: --stdout writes one transcript document as the whole of stdout, so it takes no file, no list, and no summary document.\n"+
					"Fix: drop --%s, or drop --stdout to export files.",
				cmd.CommandPath(), conflict, conflict, conflict))
		}
	}
	if !cmd.Flags().Changed("session") {
		return clicontract.NewUsageError(fmt.Sprintf(
			"%s: --stdout needs --session\n"+
				"What went wrong: --stdout was provided without --session.\n"+
				"Why: stdout holds exactly one transcript document, so it exports exactly one session.\n"+
				"Fix: provide --session <session-id>.",
			cmd.CommandPath()))
	}
	return nil
}

// writeExportStdout writes one marshaled transcript and its newline in a
// single write, so stdout is never begun before the document is complete.
func writeExportStdout(w io.Writer, data []byte) error {
	_, err := w.Write(append(data, '\n'))
	return err
}

// exportedSession is one session in the export sessions --json document.
type exportedSession struct {
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
	Turns     int    `json:"turns"`
	// LoadedFiles, UnknownAgentData and LoadedFilesNotFound say the same as in
	// the document of a push.
	LoadedFiles         []jsonLoadedFiles `json:"loaded_files,omitempty"`
	UnknownAgentData    []string          `json:"unknown_agent_data,omitempty"`
	LoadedFilesNotFound bool              `json:"loaded_files_not_found,omitempty"`
}

// exportSessionsDocument is the export sessions --json document.
type exportSessionsDocument struct {
	Exported int `json:"exported"`
	Refused  int `json:"refused"`
	// RefusalReasons counts the refused sessions by reason; it is {} when none was.
	RefusalReasons map[string]int    `json:"refusal_reasons"`
	Sessions       []exportedSession `json:"sessions"`
	clicontract.Meta
}

// Refusal reasons a store capture refusal does not supply itself.
const (
	exportRefusalInconsistent  = "capture_inconsistent"
	exportRefusalLatestAttempt = "latest_attempt_incomplete"
	exportRefusalNotFound      = "session_not_found"
	exportRefusalWrite         = "write_failed"
	exportRefusalOther         = "export_failed"
)

// exportRefusalReason names why one session was refused, for the run's counts.
func exportRefusalReason(err error) string {
	var refusal *store.ContentCaptureRefusal
	switch {
	case errors.As(err, &refusal):
		return refusal.Reason
	case errors.Is(err, store.ErrContentIntegrity):
		return exportRefusalInconsistent
	case errors.Is(err, indexformat.ErrLatestAttemptIncomplete):
		return exportRefusalLatestAttempt
	case errors.Is(err, export.ErrSessionNotFound):
		return exportRefusalNotFound
	}
	return exportRefusalOther
}

// exportSummaryLine is the one line that ends a bulk export. Reasons print
// largest first, then by name, so the same run prints the same line.
func exportSummaryLine(exported, total, refused, repairable int, reasons map[string]int) string {
	line := fmt.Sprintf("%d of %d sessions exported, %d refused", exported, total, refused)
	if refused == 0 {
		return line
	}
	names := slices.Sorted(maps.Keys(reasons))
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(reasons[b], reasons[a]) })
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%d %s", reasons[name], name))
	}
	line += ": " + strings.Join(parts, ", ")
	if repairable > 0 {
		line += fmt.Sprintf("; peasant harvest index re-indexes %d of them", repairable)
	}
	return line
}

// resolveExportSessionIDs reads the session ids export sessions acts on:
// --session for one, or --sessions-from for a list. Exactly one is required.
func resolveExportSessionIDs(cmd *cobra.Command) (clicontract.SessionList, error) {
	list, set, err := clicontract.ResolveSessionsFrom(cmd)
	if err != nil || set {
		return list, err
	}
	if !cmd.Flags().Changed("session") {
		return clicontract.SessionList{}, clicontract.NewUsageError(fmt.Sprintf(
			"%s: missing required flag\n"+
				"What went wrong: neither --session nor --%s was provided.\n"+
				"Why: a session id source is required to identify what to export.\n"+
				"Fix: provide --session <session-id> for a single session, or --%s <file|-> for a list of session ids.",
			cmd.CommandPath(), clicontract.SessionsFromFlag, clicontract.SessionsFromFlag))
	}
	session, err := cmd.Flags().GetString("session")
	if err != nil {
		return clicontract.SessionList{}, err
	}
	return clicontract.SessionList{IDs: []string{session}}, nil
}

// buildExportAnnotationsCommand constructs the `peasant export annotations` subcommand.
// Exports all non-superseded annotations (session-level and entry-level) for the
// specified session(s) as JSONL files: one JSON object per line per annotation.
func buildExportAnnotationsCommand() *cobra.Command {
	var outputDir string

	cmd := &cobra.Command{
		Use:   "annotations",
		Short: "Export session annotations as JSONL",
		Long: `Export session annotations as JSONL, one file per session.

` + exportRedactionHelp + `

'peasant annotate import' reads these files. Use --unredacted when you move
your own annotations to another machine: hidden text can't be restored, so a
reason or an annotator name that holds an email comes back changed.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			sessionIDs, err := resolveSessionIDs(cmd)
			if err != nil {
				return err
			}

			redaction, err := newExportRedaction(cmd)
			if err != nil {
				return err
			}

			if err := ensureOutputDir(outputDir); err != nil {
				return fmt.Errorf(
					"export annotations: create output directory %q: %w\n"+
						"What went wrong: the output directory could not be created.\n"+
						"Fix: verify the path is writable and parent directories exist.",
					outputDir, err,
				)
			}

			db, cleanup, err := openDB(cmd)
			if err != nil {
				return err
			}
			defer cleanup()

			ctx := cmd.Context()
			w := cmd.OutOrStdout()
			errW := cmd.ErrOrStderr()

			var exported int
			for _, sid := range sessionIDs {
				annotations, err := export.ExportAnnotations(ctx, db, sid)
				if err == nil {
					annotations, err = redactExported(redaction, annotations, "annotations")
				}
				if err != nil {
					fmt.Fprintf(errW, "warning: export annotations for session %s: %v\n", sid, err)
					continue
				}

				outPath := filepath.Join(outputDir, sid+"--annotations.jsonl")
				if err := writeJSONL(outPath, annotations); err != nil {
					fmt.Fprintf(errW, "warning: write %s: %v\n", outPath, err)
					continue
				}
				exported++
			}

			if exported == 0 {
				return fmt.Errorf("export annotations: all %d session(s) failed", len(sessionIDs))
			}
			redaction.notice()
			fmt.Fprintf(w, "exported annotations for %d of %d session(s) to %s\n", exported, len(sessionIDs), outputDir)
			return nil
		},
	}

	cmd.Flags().String("session", "", "Single session ID whose annotations to export")
	cmd.Flags().String("session-from-file", "", "Path to a newline-delimited file of session IDs")
	cmd.Flags().StringVar(&outputDir, "output-dir", ".", "Directory to write exported annotation JSONL files")
	registerUnredacted(cmd)

	return cmd
}

// writeFileAtomic writes data to path atomically: bytes go to a temp file in
// the same directory, fsynced, then renamed over the target. A failed export
// leaves an existing target untouched; stdout stays silent until the rename.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".export-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// writeJSONL writes a slice of values as newline-delimited JSON to the given path.
// Each value is marshalled as a single JSON line. An empty slice produces an empty file.
//
// The write goes through the same atomic boundary as session exports: lines
// are encoded to a buffer first and committed with writeFileAtomic, so a
// failed annotations export leaves an existing target untouched instead of a
// truncated prefix.
func writeJSONL[T any](path string, records []T) (err error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	return writeFileAtomic(path, buf.Bytes(), 0644)
}
