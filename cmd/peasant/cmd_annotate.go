package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/annotations"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

// humanCLIAnnotatorName is the annotator name used for human annotations created via the CLI.
const humanCLIAnnotatorName = "human-cli"

// BuildAnnotateCommand constructs the annotate command with list, create,
// list-project, and create-project subcommands.
// Alias: "react" (closer to end-user mental model for thumbs-up/down workflows).
// Follows the BuildSessionsCommand pattern (cmd/peasant/cmd_sessions.go).
func BuildAnnotateCommand() *cobra.Command {
	annotateCmd := &cobra.Command{
		Use:     "annotate",
		Aliases: []string{"react"},
		Short:   "Manage session and project annotations",
	}

	listCmd := &cobra.Command{
		Use:   "list <session-id>",
		Short: "List annotations for a session",
		Long: `List annotations for a session

Output is local and is not redacted, as with sessions context.`,
		Args: cobra.ExactArgs(1),
		RunE: runAnnotateList,
	}
	listCmd.Flags().Bool(defaults.JSONFlagName, false, "Output as one JSON document")

	createCmd := &cobra.Command{
		Use:   "create <session-id> <type-id> <value>",
		Short: "Create a human annotation for a session",
		Args:  cobra.ExactArgs(3),
		RunE:  runAnnotateCreate,
	}

	listProjectCmd := &cobra.Command{
		Use:   "list-project <project-hash>",
		Short: "List annotations for a project",
		Args:  cobra.ExactArgs(1),
		RunE:  runAnnotateListProject,
	}

	createProjectCmd := &cobra.Command{
		Use:   "create-project <project-hash> <type-id> <value>",
		Short: "Create a human annotation for a project",
		Args:  cobra.ExactArgs(3),
		RunE:  runAnnotateCreateProject,
	}

	annotateCmd.AddCommand(listCmd, createCmd, listProjectCmd, createProjectCmd, buildAnnotateImportCommand(), buildAnnotatePruneCommand())
	BuildAnnotateResearchCommands(annotateCmd)
	return annotateCmd
}

// buildAnnotatePruneCommand creates the `annotate prune <annotator-name>` subcommand.
// Deletes all annotations by the named annotator, optionally scoped to specific sessions.
func buildAnnotatePruneCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prune <annotator-name>",
		Short: "Delete annotations by a specific annotator",
		Long: `Delete annotations created by the named annotator from the local database.

By default all annotations by the annotator are deleted. Use --session or
--session-from-file to scope the deletion to specific sessions. An explicitly
provided session file must contain at least one nonblank session ID.

With --dry-run the command prints how many annotations would be deleted
without modifying the database.`,
		Args: cobra.ExactArgs(1),
		RunE: runAnnotatePrune,
	}

	cmd.Flags().String("session", "", "Session ID to scope deletion to a single session")
	cmd.Flags().String("session-from-file", "", "Path to a newline-delimited file of session IDs to scope deletion")
	cmd.Flags().Bool("dry-run", false, "Print how many annotations would be deleted without making changes")

	return cmd
}

// runAnnotatePrune implements the handler for `annotate prune`.
func runAnnotatePrune(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	annotatorName := args[0]

	sessionIDs, err := resolveOptionalSessionIDs(cmd)
	if err != nil {
		return err
	}

	dryRun, err := cmd.Flags().GetBool("dry-run")
	if err != nil {
		return fmt.Errorf("annotate prune: read --dry-run flag: %w", err)
	}

	db, cleanup, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	if dryRun {
		count, err := db.CountAnnotationsByAnnotator(ctx, annotatorName, sessionIDs)
		if err != nil {
			return fmt.Errorf("annotate prune: count annotations: %w", err)
		}
		if len(sessionIDs) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "would delete %d annotation(s) by %q (scoped to %d session(s))\n",
				count, annotatorName, len(sessionIDs))
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "would delete %d annotation(s) by %q\n", count, annotatorName)
		}
		return nil
	}

	count, err := db.DeleteAnnotationsByAnnotator(ctx, annotatorName, sessionIDs)
	if err != nil {
		return fmt.Errorf("annotate prune: %w", err)
	}
	if len(sessionIDs) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "deleted %d annotation(s) by %q (scoped to %d session(s))\n",
			count, annotatorName, len(sessionIDs))
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "deleted %d annotation(s) by %q\n", count, annotatorName)
	}
	return nil
}

// listedAnnotation is one annotation of a session in `annotate list --json`.
type listedAnnotation struct {
	ID         string               `json:"id"`
	TypeID     string               `json:"typeId"`
	Value      string               `json:"value"`
	Reason     *string              `json:"reason"`
	Confidence *float64             `json:"confidence"`
	Annotator  string               `json:"annotator"`
	Kind       schema.AnnotatorKind `json:"kind"`
	CreatedAt  string               `json:"createdAt"`
	// Message is null for an annotation on the whole session.
	Message *annotatedMessage `json:"message"`
}

// annotatedMessage is where an annotation is, or was when Deleted is set: the
// entries [Index, EndIndex) and the stored text of the first one.
type annotatedMessage struct {
	Index    int    `json:"index"`
	EndIndex int    `json:"endIndex"`
	Text     string `json:"text"`
	Deleted  bool   `json:"deleted"`
}

type annotateListOutput struct {
	clicontract.Meta
	SessionID       string             `json:"sessionId"`
	AnnotationCount int                `json:"annotationCount"`
	Annotations     []listedAnnotation `json:"annotations"`
}

// annotatedMessageMaxRunes is how much of a message the table shows.
const annotatedMessageMaxRunes = 60

// String is the message as the table shows it.
func (m *annotatedMessage) String() string {
	if m == nil {
		return "whole session"
	}
	at := strconv.Itoa(m.Index)
	if m.EndIndex-m.Index > 1 {
		at = fmt.Sprintf("%d to %d", m.Index, m.EndIndex-1)
	}
	if m.Deleted {
		at = "deleted (was " + at + ")"
	}
	words := oneLine(m.Text)
	if utf8.RuneCountInString(words) > annotatedMessageMaxRunes {
		words = store.TruncateToRunes(words, annotatedMessageMaxRunes) + "…"
	}
	if words == "" {
		return at
	}
	return at + ": " + words
}

// runAnnotateList lists the non-superseded annotations on a session and on its
// messages, newest first. One whose message is gone is listed too.
func runAnnotateList(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	sessionID := args[0]
	asJSON, err := cmd.Flags().GetBool(defaults.JSONFlagName)
	if err != nil {
		return err
	}

	db, cleanup, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	rows, err := db.GetAnnotationsForSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("list annotations: %w", err)
	}
	onMessages, err := db.ListMessageAnnotations(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("list annotations: %w", err)
	}
	annotations := make([]listedAnnotation, 0, len(rows)+len(onMessages))
	for _, row := range rows {
		annotations = append(annotations, listAnnotation(row, nil))
	}
	for _, on := range onMessages {
		annotations = append(annotations, listAnnotation(on.AnnotationRow, &annotatedMessage{Index: on.Index, EndIndex: on.EndIndex, Text: on.Words, Deleted: on.Gone}))
	}
	slices.SortStableFunc(annotations, func(a, b listedAnnotation) int { return strings.Compare(b.CreatedAt, a.CreatedAt) })

	if asJSON {
		out := annotateListOutput{Meta: clicontract.NewMeta(), SessionID: sessionID, AnnotationCount: len(annotations), Annotations: annotations}
		if len(annotations) == 0 {
			out.EmptyCode, out.EmptyReason = clicontract.EmptyNoMatchingEntries, "no annotations found"
		}
		return clicontract.WriteJSON(cmd.OutOrStdout(), out)
	}
	if len(annotations) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "no annotations found")
		return nil
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TYPE_ID\tVALUE\tANNOTATOR\tKIND\tCREATED\tMESSAGE")
	for _, a := range annotations {
		confidence := ""
		if a.Confidence != nil {
			confidence = fmt.Sprintf(" (%.2f)", *a.Confidence)
		}
		fmt.Fprintf(w, "%s\t%s%s\t%s\t%s\t%s\t%s\n", a.TypeID, oneLine(a.Value), confidence, oneLine(a.Annotator), a.Kind, a.CreatedAt, a.Message)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "\n%d annotation(s)\n", len(annotations))
	return nil
}

func listAnnotation(row store.AnnotationRow, on *annotatedMessage) listedAnnotation {
	return listedAnnotation{
		ID: row.ID, TypeID: row.TypeID, Value: row.Value, Reason: row.Reason, Confidence: row.Confidence,
		Annotator: row.AnnotatorName, Kind: row.AnnotatorKind, CreatedAt: time.UnixMilli(row.CreatedAt).UTC().Format(time.RFC3339), Message: on,
	}
}

// runAnnotateCreate validates and creates a human annotation targeting a session.
func runAnnotateCreate(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	sessionID := args[0]
	typeID := args[1]
	value := args[2]

	db, cleanup, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	registry := annotations.NewTypeReader(db)

	// Single DB lookup: get type summary (validates existence) and resolve UUID.
	typeSummary, err := registry.GetType(ctx, typeID)
	if err != nil {
		return fmt.Errorf("annotate create: %w", err)
	}

	// Validate value against the type domain.
	if err := schema.ValidateAnnotationValue(typeSummary.ValueDomain, value); err != nil {
		return fmt.Errorf("annotate create: %w", err)
	}

	annotatorID, err := ensureHumanCLIAnnotator(ctx, db)
	if err != nil {
		return err
	}

	id, err := db.CreateAnnotation(ctx, store.CreateAnnotationParams{
		SessionID:        &sessionID,
		AnnotatorID:      annotatorID,
		AnnotationTypeID: typeSummary.ID,
		Value:            value,
	})
	if err != nil {
		return fmt.Errorf("annotate create: %w", err)
	}
	claimNewAnnotations(ctx, cmd, db, id)

	fmt.Fprintf(cmd.OutOrStdout(), "created annotation %s: %s = %q on session %s\n", id, typeID, value, sessionID)
	return nil
}

// runAnnotateListProject queries and displays all non-superseded annotations for a project.
func runAnnotateListProject(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	projectHash := args[0]

	db, cleanup, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	rows, err := db.GetAnnotationsForProject(ctx, projectHash)
	if err != nil {
		return fmt.Errorf("list project annotations: %w", err)
	}

	if len(rows) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "no annotations found")
		return nil
	}

	printAnnotationTable(cmd, rows)
	return nil
}

// runAnnotateCreateProject validates and creates a human annotation targeting a project.
func runAnnotateCreateProject(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	projectHash := args[0]
	typeID := args[1]
	value := args[2]

	db, cleanup, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer cleanup()

	registry := annotations.NewTypeReader(db)

	// Single DB lookup: get type summary (validates existence) and resolve UUID.
	typeSummary, err := registry.GetType(ctx, typeID)
	if err != nil {
		return fmt.Errorf("annotate create-project: %w", err)
	}

	// Validate value against the type domain.
	if err := schema.ValidateAnnotationValue(typeSummary.ValueDomain, value); err != nil {
		return fmt.Errorf("annotate create-project: %w", err)
	}

	annotatorID, err := ensureHumanCLIAnnotator(ctx, db)
	if err != nil {
		return err
	}

	id, err := db.CreateAnnotation(ctx, store.CreateAnnotationParams{
		ProjectHash:      &projectHash,
		AnnotatorID:      annotatorID,
		AnnotationTypeID: typeSummary.ID,
		Value:            value,
	})
	if err != nil {
		return fmt.Errorf("annotate create-project: %w", err)
	}
	claimNewAnnotations(ctx, cmd, db, id)

	fmt.Fprintf(cmd.OutOrStdout(), "created annotation %s: %s = %q on project %s\n", id, typeID, value, projectHash)
	return nil
}

// ensureHumanCLIAnnotator returns the DB ID for the "human-cli" annotator,
// creating it if it does not yet exist.
func ensureHumanCLIAnnotator(ctx context.Context, db *store.Store) (string, error) {
	annotator, err := db.GetAnnotator(ctx, humanCLIAnnotatorName)
	if err != nil {
		return "", fmt.Errorf("lookup annotator: %w", err)
	}
	if annotator != nil {
		return annotator.ID, nil
	}

	// Create the human-cli annotator on first use.
	id, err := db.CreateAnnotator(ctx, store.CreateAnnotatorParams{
		Kind:        schema.AnnotatorHuman,
		Name:        humanCLIAnnotatorName,
		DisplayName: "Human (CLI)",
		Description: "Human annotations created via the peasant annotate CLI.",
	})
	if err != nil {
		return "", fmt.Errorf("create annotator: %w", err)
	}
	return id, nil
}

// printAnnotationTable prints annotation rows as a tab-separated table.
func printAnnotationTable(cmd *cobra.Command, rows []store.AnnotationRow) {
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TYPE_ID\tVALUE\tANNOTATOR\tKIND\tCREATED")
	for _, r := range rows {
		created := time.UnixMilli(r.CreatedAt).UTC().Format(time.RFC3339)
		confidence := ""
		if r.Confidence != nil {
			confidence = fmt.Sprintf(" (%.2f)", *r.Confidence)
		}
		fmt.Fprintf(w, "%s\t%s%s\t%s\t%s\t%s\n",
			r.TypeID,
			r.Value, confidence,
			r.AnnotatorName,
			r.AnnotatorKind.String(),
			created,
		)
	}
	w.Flush()

	fmt.Fprintf(cmd.OutOrStdout(), "\n%d annotation(s)\n", len(rows))
}
