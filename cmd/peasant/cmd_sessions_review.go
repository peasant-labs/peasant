package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/gitops"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// sessionsReviewFindingsError is a review that ran to the end and found
// residue. main maps it to defaults.ExitFindings.
type sessionsReviewFindingsError struct{ sessions int }

func (e *sessionsReviewFindingsError) Error() string {
	return fmt.Sprintf("sessions review: %d session(s) have findings", e.sessions)
}

// maxReviewPositions bounds how many turns one item of the document names. Its
// count says how many there are.
const maxReviewPositions = 20

// reviewPosition is where an item is. EntryIndex is the first turn that holds
// it, and sessionreview.NoEntry when it is in no turn. Count is the number of
// turns or places that hold it, and EntryIndexes names the first of them.
type reviewPosition struct {
	Part         sessionreview.Part `json:"part"`
	EntryIndex   int                `json:"entryIndex"`
	EntryIndexes []int              `json:"entryIndexes"`
	Count        int                `json:"count"`
}

func positionOf(places []sessionreview.Place) reviewPosition {
	position := reviewPosition{EntryIndex: sessionreview.NoEntry, EntryIndexes: []int{}, Count: len(places)}
	if len(places) == 0 {
		return position
	}
	position.Part, position.EntryIndex = places[0].Part, places[0].EntryIndex
	for _, place := range places {
		if place.EntryIndex != sessionreview.NoEntry && len(position.EntryIndexes) < maxReviewPositions {
			position.EntryIndexes = append(position.EntryIndexes, place.EntryIndex)
		}
	}
	return position
}

// sessionReviewFinding is one value found in the session, once, however many
// turns hold it. SessionID names the session it is in, which is a subagent
// session of the row's session when it differs from the row's. An advisory
// finding is reported and never makes the row's status findings.
type sessionReviewFinding struct {
	Kind      sessionreview.FindingKind `json:"kind"`
	Code      privacycheck.DecisionCode `json:"code"`
	SessionID string                    `json:"sessionId,omitempty"`
	Role      schema.Role               `json:"role"`
	Rule      string                    `json:"rule"`
	Preview   string                    `json:"preview"`
	Advisory  bool                      `json:"advisory"`
	reviewPosition
}

// sessionReviewImage is one image that is published with the session. It
// carries an entry index as a finding does, so --sessions-from refuses a list
// of them.
type sessionReviewImage struct {
	Code        privacycheck.DecisionCode `json:"code"`
	SessionID   string                    `json:"sessionId"`
	Tool        string                    `json:"tool"`
	ToolCallID  string                    `json:"toolCallId"`
	MediaType   string                    `json:"mediaType"`
	ApproxBytes int                       `json:"approxBytes"`
	reviewPosition
}

// sessionReviewHidden counts what redaction hid. Items counts distinct values.
type sessionReviewHidden struct {
	Items int                       `json:"items"`
	Kinds []sessionReviewHiddenKind `json:"kinds"`
}

type sessionReviewHiddenKind struct {
	Code     privacycheck.HiddenKind `json:"code"`
	Category redact.CategoryString   `json:"category"`
	Items    int                     `json:"items"`
}

// sessionReviewDecision counts the distinct items of one kind a person decides
// about.
type sessionReviewDecision struct {
	Code        privacycheck.DecisionCode `json:"code"`
	Items       int                       `json:"items"`
	ApproxBytes int64                     `json:"approxBytes,omitempty"`
}

// sessionReviewRow is one requested session. It covers its whole subagent tree,
// because `village push` sends that tree with it.
type sessionReviewRow struct {
	SessionID     string                   `json:"sessionId"`
	Title         string                   `json:"title"`
	TitleWithheld bool                     `json:"titleWithheld"`
	Status        clicontract.ReviewStatus `json:"status"`
	Publishable   bool                     `json:"publishable"`
	Reason        string                   `json:"reason"`
	ReasonCode    privacycheck.ReasonCode  `json:"reasonCode"`
	Subagents     int                      `json:"subagents"`
	SubagentIDs   []string                 `json:"subagentIds"`
	Hidden        sessionReviewHidden      `json:"hidden"`
	Decisions     []sessionReviewDecision  `json:"decisions"`
	Findings      []sessionReviewFinding   `json:"findings"`
	Images        []sessionReviewImage     `json:"images"`
	// ImagesKeptLocal counts the images attached to messages. Publishing leaves
	// them on this computer.
	ImagesKeptLocal int                      `json:"imagesKeptLocal"`
	NotChecked      []privacycheck.Unchecked `json:"notChecked"`
	// Next is the command to run next. It holds ids only, never transcript text.
	Next string `json:"next"`
}

// sessionsReviewSummary counts the rows by status. Findings counts every
// finding, Advisory the advisory ones among them.
type sessionsReviewSummary struct {
	Sessions     int `json:"sessions"`
	Clean        int `json:"clean"`
	WithFindings int `json:"withFindings"`
	Errors       int `json:"errors"`
	Findings     int `json:"findings"`
	Advisory     int `json:"advisory"`
	Images       int `json:"images"`
}

// sessionsReviewDocument is the sessions review --json document.
type sessionsReviewDocument struct {
	Level          string                `json:"level"`
	RuleSetVersion string                `json:"ruleSetVersion"`
	Summary        sessionsReviewSummary `json:"summary"`
	Sessions       []sessionReviewRow    `json:"sessions"`
	clicontract.Meta
}

// sessionsReviewDeps is what the command reads from outside the store.
type sessionsReviewDeps struct {
	// gitEmail returns the git identity, or "" when there is none.
	gitEmail func(context.Context) string
	// width is the width of the terminal, or 0 when w is not one.
	width func(w io.Writer) int
}

func buildSessionsReviewCommand() *cobra.Command {
	return buildSessionsReviewCommandWith(sessionsReviewDeps{
		gitEmail: gitops.NewExecGitRepository(".").UserEmail,
		width:    collectivePullTerminalWidth,
	})
}

func buildSessionsReviewCommandWith(deps sessionsReviewDeps) *cobra.Command {
	var (
		sessions    []string
		ownerEmails []string
		level       string
		jsonOutput  bool
		details     bool
	)
	cmd := &cobra.Command{
		Use:   "review",
		Short: "Check what publishing a session would show, before you publish it",
		Long: `Check what publishing would send for each named session, and show three things:
what Peasant hides for you, what needs your decision, and what nobody checked.

The check builds the same data a publish sends, tool results and details
included, and reads that. Nothing is written and nothing is sent. A session's
subagent sessions are checked with it, because they are published with it.

Your decision is needed for images that tools returned, possible passwords and
keys, password or key files a tool showed, other people's email addresses, links
that anyone holding them can open, and other possible leftovers. The check shows
a masked preview, never the text itself. The same value in many turns is one
item. Images you attached to a message are not published.

Names, places, faces, private talk and text inside images are not checked. Read
the session, or ask your agent to, before you publish it.

Some matches are routine: they also hit ordinary git, go and build output, so
they are advisory and need no decision. --details lists them with every other
item and its turns. They come from these rules: residue_base64_long,
residue_hex_long, residue_go_import_path, residue_git_branch_output,
residue_git_remote_ssh and residue_git_remote_https. Every other finding makes a
session's status findings. An image alone does not.

Exit status: 0 every session is clean, 4 at least one has findings and none
failed, 1 at least one cannot be published or could not be checked.`,
		Example: `  peasant sessions review --session <id>
  peasant sessions review --session <id> --details
  peasant sessions list --json | peasant sessions review --sessions-from - --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			requested, warnings, err := resolveReviewSelection(cmd, sessions, jsonOutput)
			if err != nil {
				return err
			}
			built, err := buildRedactor(cmd, level, sessionsReviewRefusal, func(path string) (*config.Config, error) {
				return loadRunConfig(cmd, path, true)
			})
			if err != nil {
				return err
			}
			db, err := openReviewStore(cmd, built.Config)
			if err != nil {
				return err
			}
			defer db.Close()

			ctx := cmd.Context()
			owners := slices.Clone(ownerEmails)
			if email := deps.gitEmail(ctx); email != "" {
				owners = append(owners, email)
			}
			checker, err := privacycheck.New(ctx, db, privacycheck.Options{
				Redactor: built.Redactor, Fields: built.Config.Push.Fields, OwnerEmails: owners, Files: push.NewLoadedFilePolicy(built.Config),
				Subagents: func(ctx context.Context, id string) ([]string, error) {
					// The tree comes from the expansion `village push` applies, so a
					// clean session never carries an unread one into a publish.
					tree, err := expandSubagents(ctx, db, []string{id}, false)
					if err != nil {
						return nil, err
					}
					return tree.ids()[1:], nil
				},
			})
			if err != nil {
				return err
			}
			rows := make([]sessionReviewRow, 0, len(requested))
			for _, id := range requested {
				check, err := checker.Check(ctx, id)
				if err != nil {
					return err
				}
				rows = append(rows, reviewRowOf(id, check))
			}
			document := sessionsReviewDocument{
				Level:          built.Level.String(),
				RuleSetVersion: redact.Version(),
				Summary:        summarizeReview(rows),
				Sessions:       rows,
				Meta:           warnings.Meta("", ""),
			}
			if jsonOutput {
				if err := clicontract.WriteJSON(cmd.OutOrStdout(), document); err != nil {
					return err
				}
			} else {
				printPrivacyChecks(cmd.OutOrStdout(), document, details, deps.width(cmd.OutOrStdout()))
			}
			return reviewOutcome(cmd, document.Summary)
		},
	}
	cmd.Flags().StringArrayVar(&sessions, "session", nil, "Session to review (repeatable)")
	clicontract.RegisterSessionsFrom(cmd)
	cmd.Flags().StringVar(&level, "level", "", fmt.Sprintf("Override redaction level (%s)", config.RedactionLevelMenu()))
	cmd.Flags().StringArrayVar(&ownerEmails, "owner-email", nil, "An address that counts as yours, beside your git identity (repeatable)")
	cmd.Flags().BoolVar(&details, "details", false, "List every item with its turns, routine matches included")
	cmd.Flags().BoolVar(&jsonOutput, defaults.JSONFlagName, false, "Output one JSON document")
	return cmd
}

// sessionsReviewRefusal is the level refusal text of this command.
var sessionsReviewRefusal = redactionRefusalText{
	Operation: "peasant sessions review",
	Step:      "before any stored transcript was read",
	Impact:    config.NothingReviewed,
	Nothing:   config.NothingReviewed,
}

// resolveReviewSelection returns the requested sessions, once each, and the
// collector holding the warnings of the input list. Selecting nothing is a
// usage error: a review never widens to every session.
func resolveReviewSelection(cmd *cobra.Command, sessions []string, jsonOutput bool) ([]string, *clicontract.Collector, error) {
	list, set, err := clicontract.ResolveSessionsFrom(cmd)
	if err != nil {
		return nil, nil, err
	}
	warnings := clicontract.NewCollector(cmd.ErrOrStderr(), jsonOutput)
	for _, warning := range list.Warnings() {
		warnings.Warn(warning)
	}
	if set {
		return list.IDs, warnings, nil
	}
	var requested []string
	for _, raw := range sessions {
		if id := strings.TrimSpace(raw); id != "" && !slices.Contains(requested, id) {
			requested = append(requested, id)
		}
	}
	if len(requested) == 0 {
		return nil, nil, clicontract.NewUsageError(fmt.Sprintf(
			"%s: no session selected\n"+
				"What went wrong: neither --session nor --%s named a session.\n"+
				"Why: a review reads whole transcripts, and it never widens to every session.\n"+
				"Fix: pass --session <id>, or --%s <file|-> with a list, for example from `peasant sessions list --json`.",
			cmd.CommandPath(), clicontract.SessionsFromFlag, clicontract.SessionsFromFlag))
	}
	return requested, warnings, nil
}

// openReviewStore opens the store read-only. The configuration comes from
// buildRedactor; its output path is the managed-generation root.
func openReviewStore(cmd *cobra.Command, cfg *config.Config) (*store.Store, error) {
	return openSessionStore(cmd, cfg, true)
}

// openSessionStore opens the configured store, for reading only or to write.
func openSessionStore(cmd *cobra.Command, cfg *config.Config, readOnly bool) (*store.Store, error) {
	ownedRoot := ""
	if cfg.Output.BasePath != "" {
		resolved, err := ingest.NewResolvedPath(cfg.Output.BasePath)
		if err != nil {
			return nil, fmt.Errorf("resolve output path: %w", err)
		}
		ownedRoot = string(resolved)
	}
	db, err := openRunStore(cmd, readOnly, ownedRoot, ingest.WriteConfig{}, storeUpgradeProgressAuto)
	if err != nil {
		return nil, fmt.Errorf("open analytics store: %w", err)
	}
	return db, nil
}

// reviewRowOf is the document's row for one check. An error anywhere in the
// tree wins over findings, as it does in the exit status.
func reviewRowOf(id string, check privacycheck.Check) sessionReviewRow {
	root := check.Sessions[0]
	row := sessionReviewRow{
		SessionID: id, Title: root.Title, TitleWithheld: root.TitleWithheld,
		Publishable: check.Publishable(), Subagents: len(check.Sessions) - 1, SubagentIDs: []string{},
		Hidden:    sessionReviewHidden{Items: check.HiddenItems(), Kinds: []sessionReviewHiddenKind{}},
		Decisions: []sessionReviewDecision{}, Findings: []sessionReviewFinding{}, Images: []sessionReviewImage{},
		ImagesKeptLocal: check.AttachedImages, NotChecked: check.NotChecked,
	}
	for _, hidden := range check.Hidden {
		row.Hidden.Kinds = append(row.Hidden.Kinds, sessionReviewHiddenKind{Code: hidden.Kind, Category: hidden.Kind.Category().String(), Items: hidden.Items})
	}
	for _, decision := range check.Decisions {
		row.Decisions = append(row.Decisions, sessionReviewDecision{Code: decision.Code, Items: decision.Items, ApproxBytes: decision.Bytes})
	}
	row.Status = clicontract.ReviewClean
	for i, session := range check.Sessions {
		if i > 0 {
			row.SubagentIDs = append(row.SubagentIDs, session.ID)
		}
		if sessionreview.Blocking(session.Findings) {
			row.Status = clicontract.ReviewFindings
		}
		for _, finding := range session.Findings {
			row.Findings = append(row.Findings, sessionReviewFinding{
				Kind: finding.Kind, Code: privacycheck.DecisionOf(finding), SessionID: session.ID,
				Role: finding.Places[0].Role, Rule: finding.Rule, Preview: finding.Preview,
				Advisory: finding.Advisory, reviewPosition: positionOf(finding.Places),
			})
		}
		for _, image := range session.Images {
			row.Images = append(row.Images, sessionReviewImage{
				Code: privacycheck.ImageDecision(image), SessionID: session.ID, Tool: image.Tool, ToolCallID: image.ToolCallID,
				MediaType: image.MediaType, ApproxBytes: image.Bytes, reviewPosition: positionOf(image.Places),
			})
		}
	}
	row.Next = "peasant export sessions --session " + id + " --stdout"
	if len(check.Reasons) > 0 {
		row.Status, row.ReasonCode = clicontract.ReviewError, check.Reasons[0].Code
		row.Reason, row.Next = reasonsText(id, check.Reasons), nextAfter(id, check.Reasons[0].Code)
	}
	return row
}

func reasonsText(id string, reasons []privacycheck.Reason) string {
	texts := make([]string, len(reasons))
	for i, reason := range reasons {
		texts[i] = reason.Text()
		if reason.SessionID != id {
			texts[i] = "subagent session " + reason.SessionID + ": " + texts[i]
		}
	}
	return strings.Join(texts, "; ")
}

// nextAfter is the command that helps with a session that cannot be published,
// or "" when none does.
func nextAfter(id string, code privacycheck.ReasonCode) string {
	switch code {
	case privacycheck.ReasonNotStored, privacycheck.ReasonInvalidID:
		return "peasant sessions list --json"
	case privacycheck.ReasonNeedsIngest, privacycheck.ReasonLatestAttemptKept, privacycheck.ReasonUnreadable:
		return "peasant harvest index --force"
	case privacycheck.ReasonSubagents, privacycheck.ReasonBuildFailed:
		return "peasant village push --dry-run --session " + id
	default:
		return ""
	}
}

func summarizeReview(rows []sessionReviewRow) sessionsReviewSummary {
	summary := sessionsReviewSummary{Sessions: len(rows)}
	for _, row := range rows {
		summary.Findings += len(row.Findings)
		summary.Images += len(row.Images)
		for _, finding := range row.Findings {
			if finding.Advisory {
				summary.Advisory++
			}
		}
		switch row.Status {
		case clicontract.ReviewClean:
			summary.Clean++
		case clicontract.ReviewFindings:
			summary.WithFindings++
		case clicontract.ReviewError:
			summary.Errors++
		}
	}
	return summary
}

// reviewOutcome is the exit status: an error wins over findings.
func reviewOutcome(cmd *cobra.Command, summary sessionsReviewSummary) error {
	if summary.Errors > 0 {
		return fmt.Errorf("sessions review: %d session(s) could not be reviewed or cannot be published", summary.Errors)
	}
	if summary.WithFindings > 0 {
		// Findings are the result, already printed. The status carries them.
		cmd.SilenceErrors = true
		return &sessionsReviewFindingsError{sessions: summary.WithFindings}
	}
	return nil
}
