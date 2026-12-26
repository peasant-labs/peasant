package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/projectlabel"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

// sessionListEntry is the JSON-serializable representation of a session for the list command.
type sessionListEntry struct {
	ID          string `json:"id"`
	Date        string `json:"date"`
	Project     string `json:"project"`
	ProjectHash string `json:"projectHash"`
	Turns       int    `json:"turns"`
	Tokens      int    `json:"tokens"`
	Preview     string `json:"preview"`
	// ParentSessionID, ParentUnresolved and RootSessionID carry the meaning of
	// the same fields on schema.LocalSessionRow. A row is a subagent session
	// exactly when ParentSessionID is set or ParentUnresolved is true.
	ParentSessionID  *string `json:"parentSessionId"`
	ParentUnresolved bool    `json:"parentUnresolved"`
	RootSessionID    *string `json:"rootSessionId"`
	// Facets lists every workflow facet that holds for the session, in
	// defaults.AllSessionWorkflowFacets order. It is [] when none holds.
	Facets []defaults.SessionWorkflowFacet `json:"facets"`
	// Owner is the projected artifact identity, always present on this
	// command's JSON rows (kind local, village, or unknown for local rows).
	Owner *schema.LocalArtifactIdentity `json:"owner"`
}

// buildSessionsListCommand constructs the `peasant sessions list` subcommand.
func buildSessionsListCommand() *cobra.Command {
	var (
		project string
		session string
		since   string
		until   string
		harness string
		tag     string
		sort    string
		reverse bool
		limit   int
		asJSON  bool

		includeSubagents bool

		has      []string
		minTurns int
		maxTurns int
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List sessions",
		Long:  "List ingested sessions with optional filtering. Outputs a table by default or JSON with --json.",
		RunE: func(cmd *cobra.Command, args []string) error {
			workflow, err := parseSessionWorkflowFilter(cmd, has, minTurns, maxTurns)
			if err != nil {
				return err
			}

			db, cleanup, err := openDBForRead(cmd)
			if err != nil {
				return err
			}
			defer cleanup()

			f, err := buildSessionListFilter(project, session, since, until, harness, tag, sort, reverse, limit)
			if err != nil {
				return err
			}

			f.MainOnly = !includeSubagents
			f.Facets, f.MinTurns, f.MaxTurns = workflow.facets, workflow.minTurns, workflow.maxTurns

			return listSessionsShared(cmd, db, f, asJSON)
		},
	}

	cmd.Flags().StringVar(&project, "project", "", "Filter by project name (matches git remote URL or directory basename)")
	cmd.Flags().StringVar(&session, "session", "", "Filter to one exact session id")
	cmd.Flags().StringVar(&since, "since", "", "Show sessions starting after this time ("+timeFilterHelp+")")
	cmd.Flags().StringVar(&until, "until", "", "Show sessions starting before this time ("+timeFilterHelp+")")
	cmd.Flags().StringVar(&harness, "harness", "", "Filter by harness ("+harvestableHarnessList()+")")
	cmd.Flags().StringVar(&tag, "tag", "", "Filter by session tag")
	cmd.Flags().StringVar(&sort, "sort", string(defaults.SessionSortDate), "Sort by field (date, turns, tokens, project)")
	cmd.Flags().BoolVar(&reverse, "reverse", false, "Reverse sort order (ascending instead of descending)")
	cmd.Flags().IntVar(&limit, "limit", defaults.SessionListDefaultLimit, "Maximum number of sessions to show (0 = no limit)")
	cmd.Flags().BoolVar(&includeSubagents, "include-subagents", false, "Also list subagent sessions (by default only main sessions are listed; --session still finds a subagent session by id)")
	cmd.Flags().StringSliceVar(&has, "has", nil, "Only sessions where all these facets hold, comma-separated or repeated: "+defaults.SessionWorkflowFacetNames())
	cmd.Flags().IntVar(&minTurns, sessionsListMinTurnsFlag, 0, "Only sessions with at least this many turns")
	cmd.Flags().IntVar(&maxTurns, sessionsListMaxTurnsFlag, 0, "Only sessions with at most this many turns")
	cmd.Flags().BoolVar(&asJSON, defaults.JSONFlagName, false, "Output as JSON array")

	return cmd
}

const (
	sessionsListMinTurnsFlag = "min-turns"
	sessionsListMaxTurnsFlag = "max-turns"
)

// sessionWorkflowFilter holds the parsed --has, --min-turns and --max-turns flags.
type sessionWorkflowFilter struct {
	facets   []defaults.SessionWorkflowFacet
	minTurns *int
	maxTurns *int
}

// parseSessionWorkflowFilter validates the workflow flags. It runs before the
// store opens, so a refused call touches nothing.
func parseSessionWorkflowFilter(cmd *cobra.Command, has []string, minTurns, maxTurns int) (sessionWorkflowFilter, error) {
	var parsed sessionWorkflowFilter
	for _, raw := range has {
		facet, err := defaults.NewSessionWorkflowFacet(raw)
		if err != nil {
			return parsed, clicontract.NewUsageError("invalid --has value: " + err.Error())
		}
		parsed.facets = append(parsed.facets, facet)
	}
	if cmd.Flags().Changed(sessionsListMinTurnsFlag) {
		if minTurns < 0 {
			return parsed, clicontract.NewUsageError(fmt.Sprintf("invalid --min-turns value %d: must be 0 or more", minTurns))
		}
		parsed.minTurns = &minTurns
	}
	if cmd.Flags().Changed(sessionsListMaxTurnsFlag) {
		if maxTurns < 0 {
			return parsed, clicontract.NewUsageError(fmt.Sprintf("invalid --max-turns value %d: must be 0 or more", maxTurns))
		}
		parsed.maxTurns = &maxTurns
	}
	if parsed.minTurns != nil && parsed.maxTurns != nil && minTurns > maxTurns {
		return parsed, clicontract.NewUsageError(fmt.Sprintf("--min-turns %d is above --max-turns %d: no session can match; lower --min-turns or raise --max-turns", minTurns, maxTurns))
	}
	return parsed, nil
}

// listSessionsShared runs the session listing and renders to cmd's output.
// It is exported for use by the context command to show a session
// list when no session is specified (R15 no-session fallback).
func listSessionsShared(cmd *cobra.Command, db *store.Store, f store.SessionListFilter, asJSON bool) error {
	ctx := cmd.Context()
	out := cmd.OutOrStdout()

	rows, err := db.ListSessionsFiltered(ctx, f)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	// Build session ID list for bulk preview fetch (one query instead of N).
	sessionIDs := make([]string, len(rows))
	for i, row := range rows {
		sessionIDs[i] = row.SessionID
	}
	readPreviews := readListPreviews
	if asJSON {
		readPreviews = readRawListPreviews
	}
	previews, pErr := readPreviews(ctx, db, sessionIDs)
	if pErr != nil {
		previews = map[string]string{} // degrade gracefully; entries will show empty preview
	}

	lineages, err := db.SessionLineages(ctx, sessionIDs)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	claimBySession := make(map[string]*string, len(rows))
	for _, row := range rows {
		claimBySession[row.SessionID] = row.OwnerClaimID
	}
	owners, err := db.ArtifactOwners(ctx, claimBySession)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	// Facets are read for the JSON row only: the table has no column for them,
	// and --has is already applied by the query.
	var facets map[string][]defaults.SessionWorkflowFacet
	if asJSON {
		facets, err = db.SessionWorkflowFacets(ctx, sessionIDs)
		if err != nil {
			return fmt.Errorf("list sessions: %w", err)
		}
	}

	// Build entries with first-user-message previews.
	entries := make([]sessionListEntry, 0, len(rows))
	for _, row := range rows {
		lineage := lineages[row.SessionID]
		entries = append(entries, sessionListEntry{
			ID:          row.SessionID,
			Date:        formatSessionDate(row.StartMs),
			Project:     projectDisplayName(row.CanonicalRemote, row.ProjectName),
			ProjectHash: row.ProjectHash,
			Turns:       row.ConversationTurnCount,
			Tokens:      row.TokensTotal,
			Preview:     previews[row.SessionID], // empty string when key absent

			ParentSessionID:  lineage.ParentSessionID,
			ParentUnresolved: lineage.ParentUnresolved,
			RootSessionID:    lineage.RootSessionID,

			Facets: facetsOrEmpty(facets[row.SessionID]),
			Owner:  sessionOwnerIdentity(owners, row.SessionID),
		})
	}

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(entries)
	}

	// Table output.
	if len(entries) == 0 {
		fmt.Fprintln(out, "no sessions found")
		return nil
	}

	printSessionTable(cmd, entries)

	// Footer: count of sessions shown and total when limit was applied.
	if f.Limit > 0 && len(entries) >= f.Limit {
		// We hit the limit — query total count to show "N of M".
		total, err := countTotalSessions(ctx, db, f)
		if err == nil && total > len(entries) {
			fmt.Fprintf(out, "\n%d of %d sessions — use --limit to show more\n", len(entries), total)
		}
	}

	return nil
}

// sessionOwnerIdentity returns the projected identity for one listed
// session, or the unknown identity when the bulk read named none for it.
func sessionOwnerIdentity(owners map[string]*schema.LocalArtifactIdentity, sessionID string) *schema.LocalArtifactIdentity {
	if owner, ok := owners[sessionID]; ok && owner != nil {
		return owner
	}
	return store.UnknownArtifactIdentity()
}

// sessionOwnerLabel renders one projected identity for the text table: the
// local owner reads as "local", a claimed Village account as "@username"
// (or "village" when the snapshot withheld a name), and anything withheld
// as "unknown".
func sessionOwnerLabel(owner *schema.LocalArtifactIdentity) string {
	if owner == nil {
		return "unknown"
	}
	switch owner.Kind {
	case schema.LocalArtifactIdentityKindLocal:
		return "local"
	case schema.LocalArtifactIdentityKindVillage, schema.LocalArtifactIdentityKindForeign:
		if owner.Username != nil && *owner.Username != "" {
			return "@" + *owner.Username
		}
		return "village"
	default:
		return "unknown"
	}
}

// facetsOrEmpty keeps the JSON field an array when no facet holds.
func facetsOrEmpty(facets []defaults.SessionWorkflowFacet) []defaults.SessionWorkflowFacet {
	if facets == nil {
		return []defaults.SessionWorkflowFacet{}
	}
	return facets
}

// buildSessionListFilter parses CLI flag values into a SessionListFilter.
func buildSessionListFilter(project, session, since, until, harness, tag, sort string, reverse bool, limit int) (store.SessionListFilter, error) {
	f := store.SessionListFilter{
		SortDesc: !reverse, // default is DESC (newest first); --reverse flips to ASC
		Limit:    limit,
	}

	// Optional exact session-id filter.
	if session != "" {
		f.SessionID = &session
	}

	// Sort field.
	sortField := defaults.SessionSortField(sort)
	if sort != "" && !sortField.IsValid() {
		return f, fmt.Errorf("invalid --sort value %q: must be one of date, turns, tokens, project", sort)
	}
	f.SortField = sortField

	// Optional string filters.
	if project != "" {
		f.ProjectName = &project
	}
	if tag != "" {
		f.Tag = &tag
	}
	if harness != "" {
		h := defaults.Harness(harness)
		if !h.IsKnown() {
			return f, fmt.Errorf("invalid --harness value %q: must be one of %s",
				harness, joinHarnesses(defaults.Harnesses()))
		}
		hStr := string(h)
		f.ModelHarness = &hStr
	}

	// Parse --since and --until as duration (7d, 24h) or date (YYYY-MM-DD).
	if since != "" {
		ms, err := parseDateOrDuration(since, true)
		if err != nil {
			return f, fmt.Errorf("invalid --since value %q: %w", since, err)
		}
		f.StartFrom = &ms
	}
	if until != "" {
		ms, err := parseDateOrDuration(until, false)
		if err != nil {
			return f, fmt.Errorf("invalid --until value %q: %w", until, err)
		}
		f.StartBefore = &ms
	}

	return f, nil
}

// parseDateOrDuration parses sessions list --since/--until with the shared
// time-filter grammar into Unix milliseconds. A date given to --until
// (fromSide=false) covers that whole day.
func parseDateOrDuration(s string, fromSide bool) (int64, error) {
	t, err := parseTimeFilter(s, time.Now())
	if err != nil {
		return 0, err
	}
	if !fromSide {
		if _, dateOnly := time.Parse("2006-01-02", s); dateOnly == nil {
			t = t.Add(24 * time.Hour)
		}
	}
	return t.UnixMilli(), nil
}

// printSessionTable writes an aligned tabular output of sessions.
// Columns: ID (full), date (10 chars), project (up to 20 chars), owner,
// turns, tokens, preview.
func printSessionTable(cmd *cobra.Command, entries []sessionListEntry) {
	out := cmd.OutOrStdout()

	// Compute max column widths for aligned output.
	idWidth := 2   // minimum "ID" header width
	projWidth := 7 // minimum "Project" header width
	ownerWidth := 5
	for _, e := range entries {
		if len(e.ID) > idWidth {
			idWidth = len(e.ID)
		}
		if n := utf8.RuneCountInString(e.Project); n > projWidth {
			projWidth = n
		}
		if n := utf8.RuneCountInString(sessionOwnerLabel(e.Owner)); n > ownerWidth {
			ownerWidth = n
		}
	}

	// Header.
	fmtStr := fmt.Sprintf("%%-%ds  %%-10s  %%-%ds  %%-%ds  %%5s  %%7s  %%s\n", idWidth, projWidth, ownerWidth)
	fmt.Fprintf(out, fmtStr, "ID", "Date", "Project", "Owner", "Turns", "Tokens", "Preview")
	fmt.Fprintln(out, strings.Repeat("-", idWidth+2+10+2+projWidth+2+ownerWidth+2+5+2+7+2+10))
	rowFmt := fmt.Sprintf("%%-%ds  %%-10s  %%-%ds  %%-%ds  %%5d  %%7s  %%s\n", idWidth, projWidth, ownerWidth)
	for _, e := range entries {
		fmt.Fprintf(out, rowFmt,
			e.ID,
			e.Date,
			e.Project,
			sessionOwnerLabel(e.Owner),
			e.Turns,
			formatTokens(e.Tokens),
			e.Preview,
		)
	}
}

// formatSessionDate formats a Unix millisecond timestamp to a YYYY-MM-DD date string.
func formatSessionDate(ms int64) string {
	if ms == 0 {
		return "unknown"
	}
	return time.Unix(ms/1000, 0).UTC().Format("2006-01-02")
}

// projectDisplayName returns the best human-readable project name, using the
// SAME formatter as every other surface (Home/Map picker, breadcrumbs,
// command palette, TUI — internal/projectlabel.Label): prefers
// "host:owner/repo" derived from canonical_remote, falling back to the
// basename of canonical_cwd when no remote is configured. This used to be a
// third, CLI-only implementation that dropped the host prefix and truncated
// GitLab subgroup paths to two segments — a real user-visible divergence
// from the web picker. The CLI keeps
// its OWN basename (not the full path) as the no-remote fallback, since a
// terminal table column favors brevity — that's the one deliberate,
// documented difference from the picker's full-cwd fallback.
func projectDisplayName(remote *string, cwdPath string) string {
	r := ""
	if remote != nil {
		r = *remote
	}
	return projectlabel.Label(r, projectBasename(cwdPath))
}

// projectBasename extracts the last path component from a project path (canonical_cwd).
// If the path is empty, returns "unknown".
func projectBasename(path string) string {
	if path == "" {
		return "unknown"
	}
	// Trim trailing slashes.
	path = strings.TrimRight(path, "/")
	idx := strings.LastIndex(path, "/")
	if idx < 0 {
		return path
	}
	return path[idx+1:]
}

// formatTokens formats a token count to a human-readable string (e.g. "1.2k", "4.5M").
func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// countTotalSessions returns the total count of sessions matching f (ignoring limit).
// Used for the footer display. Delegates to CountSessionsFiltered which issues a
// SELECT COUNT(*) — O(1) rather than fetching all rows and len()-ing the result.
func countTotalSessions(ctx context.Context, db *store.Store, f store.SessionListFilter) (int, error) {
	unlimited := f
	unlimited.Limit = 0
	return db.CountSessionsFiltered(ctx, unlimited)
}

// joinHarnesses returns a brace-wrapped, comma-separated list of harness identifiers for error messages.
// Example output: {claude-code, gemini-cli, codex, opencode}
func joinHarnesses(harnesses []defaults.Harness) string {
	names := make([]string, len(harnesses))
	for i, h := range harnesses {
		names[i] = string(h)
	}
	return "{" + strings.Join(names, ", ") + "}"
}
