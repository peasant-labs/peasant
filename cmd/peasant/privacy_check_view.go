package main

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/sessionreview"
)

const (
	// privacyDefaultWidth is used when the output is not a terminal.
	privacyDefaultWidth = 80
	// privacyMaxWidth keeps a line readable on a wide terminal.
	privacyMaxWidth = 100
	// privacyLabelWidth is the column the text of a row starts at.
	privacyLabelWidth = 19
	// privacyStackedBelow is the width under which a label stands above its text.
	privacyStackedBelow = 56
	// privacyShownTurns is how many turns one item of the details names.
	privacyShownTurns = 5
)

// privacyView writes privacy checks for a person to read.
type privacyView struct {
	out   io.Writer
	width int
}

// printPrivacyChecks writes one block for each session, and a count when there
// is more than one.
func printPrivacyChecks(out io.Writer, document sessionsReviewDocument, details bool, width int) {
	if width <= 0 {
		width = privacyDefaultWidth
	}
	view := privacyView{out: out, width: min(width, privacyMaxWidth)}
	for i, row := range document.Sessions {
		if i > 0 {
			fmt.Fprintln(out)
		}
		view.session(row, details)
	}
	if summary := document.Summary; summary.Sessions > 1 {
		fmt.Fprintln(out)
		view.wrapped("", fmt.Sprintf("%d sessions checked: %d with nothing found, %d with something to check, %d that can't be published",
			summary.Sessions, summary.Clean, summary.WithFindings, summary.Errors))
	}
}

func (v privacyView) session(row sessionReviewRow, details bool) {
	v.wrapped("", "Privacy check: "+titleShown(row))
	if row.Status == clicontract.ReviewError {
		v.wrapped("", "Can't be published: "+row.Reason)
	}
	v.row("Session", row.SessionID)
	if row.Subagents > 0 {
		v.row("Includes", counted(row.Subagents, "subagent session", "subagent sessions")+", published with it")
	}
	if row.Status == clicontract.ReviewError && row.Hidden.Items == 0 && len(row.Findings)+len(row.Images) == 0 {
		v.row("Not checked", "anything in it")
		return
	}
	v.row("Hidden for you", hiddenShown(row.Hidden))
	decisions := make([]string, 0, len(row.Decisions))
	for _, decision := range row.Decisions {
		decisions = append(decisions, decisionShown(decision))
	}
	if len(decisions) == 0 {
		decisions = []string{"nothing found"}
	}
	if len(row.Decisions) > 0 && !details {
		decisions = append(decisions, "add --details to see each one")
	}
	v.row("Your call", decisions...)
	if row.ImagesKeptLocal > 0 {
		v.row("Stays here", counted(row.ImagesKeptLocal, "image you attached", "images you attached")+", not published")
	}
	v.row("Not checked", notCheckedShown(row.NotChecked), "ask your agent to read it before you publish")
	if details {
		v.details(row)
	}
}

func titleShown(row sessionReviewRow) string {
	switch {
	case row.TitleWithheld:
		return "title not shown, it may hold something private"
	case row.Title == "":
		return "untitled session"
	default:
		return strings.Join(strings.Fields(ansi.Strip(row.Title)), " ")
	}
}

func counted(count int, one, many string) string {
	return groupedCount(count) + " " + plural(count, one, many)
}

// groupedCount writes a count with a comma between thousands.
func groupedCount(count int) string {
	digits := strconv.Itoa(count)
	for at := len(digits) - 3; at > 0; at -= 3 {
		digits = digits[:at] + "," + digits[at:]
	}
	return digits
}

// hiddenWords names each kind of hidden value as a person would.
var hiddenWords = map[privacycheck.HiddenKind]string{
	privacycheck.HiddenKeys:     "keys",
	privacycheck.HiddenPaths:    "paths",
	privacycheck.HiddenEmails:   "emails",
	privacycheck.HiddenPersonal: "personal details",
	privacycheck.HiddenProject:  "project details",
}

func hiddenShown(hidden sessionReviewHidden) string {
	if hidden.Items == 0 {
		return "nothing needed hiding"
	}
	parts := make([]string, len(hidden.Kinds))
	for i, kind := range hidden.Kinds {
		parts[i] = hiddenWords[kind.Code] + " " + groupedCount(kind.Items)
	}
	return counted(hidden.Items, "item", "items") + ": " + strings.Join(parts, ", ")
}

// decisionWords names one and many items of each kind.
var decisionWords = map[privacycheck.DecisionCode][2]string{
	privacycheck.DecisionImageFromTool:  {"image from a tool", "images from tools"},
	privacycheck.DecisionImageInText:    {"image inside the text", "images inside the text"},
	privacycheck.DecisionCredential:     {"possible password or key", "possible passwords or keys"},
	privacycheck.DecisionCredentialFile: {"password or key file shown", "password or key files shown"},
	privacycheck.DecisionEmail:          {"email address of someone else", "email addresses of other people"},
	privacycheck.DecisionLink:           {"link that anyone can open", "links that anyone can open"},
	privacycheck.DecisionPersonal:       {"possible personal detail", "possible personal details"},
	privacycheck.DecisionOther:          {"path or project name left over", "paths or project names left over"},
}

func decisionShown(decision sessionReviewDecision) string {
	words := decisionWords[decision.Code]
	text := counted(decision.Items, words[0], words[1])
	if decision.ApproxBytes > 0 {
		text += ", about " + defaults.HumanByteSize(decision.ApproxBytes)
	}
	return text
}

var uncheckedWords = map[privacycheck.Unchecked]string{
	privacycheck.UncheckedNames:       "names",
	privacycheck.UncheckedPlaces:      "places",
	privacycheck.UncheckedFaces:       "faces",
	privacycheck.UncheckedPrivateTalk: "private talk",
	privacycheck.UncheckedImageText:   "text inside images",
}

func notCheckedShown(unchecked []privacycheck.Unchecked) string {
	words := make([]string, len(unchecked))
	for i, item := range unchecked {
		words[i] = uncheckedWords[item]
	}
	return strings.Join(words, ", ")
}

// details lists every item with its turns, the routine matches last.
func (v privacyView) details(row sessionReviewRow) {
	if len(row.Images)+len(row.Findings) == 0 {
		return
	}
	fmt.Fprintln(v.out)
	fmt.Fprintln(v.out, "Details")
	for _, group := range imageGroups(row.Images) {
		what := counted(group.images, decisionWords[group.Code][0], decisionWords[group.Code][1])
		if group.Tool != "" {
			what = counted(group.images, "image", "images") + " from " + group.Tool
		}
		v.item(row, group.SessionID, fmt.Sprintf("%s: %s, about %s", what, group.MediaType, defaults.HumanByteSize(int64(group.ApproxBytes))), group.reviewPosition)
	}
	routine := 0
	for _, finding := range row.Findings {
		if finding.Advisory {
			routine++
			continue
		}
		v.item(row, finding.SessionID, decisionWords[finding.Code][0]+": "+previewShown(finding), finding.reviewPosition)
	}
	if routine > 0 {
		fmt.Fprintln(v.out)
		v.wrapped("", "Routine matches, such as commit ids. They need no decision.")
		for _, finding := range row.Findings {
			if finding.Advisory {
				v.item(row, finding.SessionID, ruleShown(finding.Rule), finding.reviewPosition)
			}
		}
	}
	for _, position := range positionsOf(row) {
		if position.EntryIndex != sessionreview.NoEntry {
			fmt.Fprintln(v.out)
			fmt.Fprintln(v.out, "Read one turn as it is on this computer:")
			fmt.Fprintf(v.out, "  peasant sessions context --session %s --turn %d\n", position.sessionID, position.EntryIndex)
			return
		}
	}
}

// imageGroup is the images of one type that one tool returned in one session.
type imageGroup struct {
	sessionReviewImage
	images int
}

// imageGroups puts like images together, so a long session stays readable. The
// JSON document names each one.
func imageGroups(images []sessionReviewImage) []imageGroup {
	var groups []imageGroup
	for _, image := range images {
		at := slices.IndexFunc(groups, func(g imageGroup) bool {
			return g.SessionID == image.SessionID &&
				g.Tool == image.Tool &&
				g.MediaType == image.MediaType &&
				g.Code == image.Code
		})
		if at < 0 {
			groups = append(groups, imageGroup{sessionReviewImage: image, images: 1})
			continue
		}
		group := &groups[at]
		group.images++
		group.ApproxBytes += image.ApproxBytes
		unnamed := group.Count - len(group.EntryIndexes) + image.Count - len(image.EntryIndexes)
		for _, index := range image.EntryIndexes {
			if !slices.Contains(group.EntryIndexes, index) {
				group.EntryIndexes = append(slices.Clone(group.EntryIndexes), index)
			}
		}
		group.Count = len(group.EntryIndexes) + unnamed
	}
	return groups
}

// ruleShown is a rule name in words: residue_bearer_token is "bearer token".
func ruleShown(rule string) string {
	return strings.ReplaceAll(strings.TrimPrefix(rule, "residue_"), "_", " ")
}

// previewShown is the masked preview, without the rule name a leftover starts
// with.
func previewShown(finding sessionReviewFinding) string {
	if finding.Kind == sessionreview.KindRedactionResidue {
		return ruleShown(finding.Rule)
	}
	return finding.Preview
}

type locatedPosition struct {
	sessionID string
	reviewPosition
}

func positionsOf(row sessionReviewRow) []locatedPosition {
	positions := make([]locatedPosition, 0, len(row.Images)+len(row.Findings))
	for _, finding := range row.Findings {
		if !finding.Advisory {
			positions = append(positions, locatedPosition{finding.SessionID, finding.reviewPosition})
		}
	}
	for _, image := range row.Images {
		positions = append(positions, locatedPosition{image.SessionID, image.reviewPosition})
	}
	return positions
}

func (v privacyView) item(row sessionReviewRow, sessionID, what string, position reviewPosition) {
	v.wrapped("  ", what)
	where := positionShown(position)
	if sessionID != row.SessionID {
		where += " of subagent " + sessionID
	}
	v.wrapped("    ", where)
}

func positionShown(position reviewPosition) string {
	switch {
	case len(position.EntryIndexes) == 0 && position.Part == sessionreview.PartEarlierHistory:
		return "in the history it started from"
	case len(position.EntryIndexes) == 0:
		return "in the session details"
	}
	shown := position.EntryIndexes[:min(len(position.EntryIndexes), privacyShownTurns)]
	turns := make([]string, len(shown))
	for i, index := range shown {
		turns[i] = strconv.Itoa(index)
	}
	text := plural(len(turns), "turn ", "turns ") + strings.Join(turns, ", ")
	if more := position.Count - len(shown); more > 0 {
		text += " and " + groupedCount(more) + " more"
	}
	return text
}

// row writes a label and its lines of text. On a narrow terminal the label
// stands above them.
func (v privacyView) row(label string, lines ...string) {
	if v.width < privacyStackedBelow {
		fmt.Fprintln(v.out, label)
		for _, line := range lines {
			v.wrapped("  ", line)
		}
		return
	}
	for _, line := range lines {
		for _, part := range strings.Split(ansi.Wordwrap(line, v.width-privacyLabelWidth, ""), "\n") {
			fmt.Fprintf(v.out, "%-*s%s\n", privacyLabelWidth, label, strings.TrimSpace(part))
			label = ""
		}
	}
}

func (v privacyView) wrapped(indent, text string) {
	for _, part := range strings.Split(ansi.Wordwrap(text, v.width-len(indent), ""), "\n") {
		fmt.Fprintf(v.out, "%s%s\n", indent, strings.TrimSpace(part))
	}
}
