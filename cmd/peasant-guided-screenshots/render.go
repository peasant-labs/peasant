//go:build guided_screenshots

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/tui/discoveryprogress"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/harvestprogress"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/pullprogress"
	"github.com/peasant-labs/peasant/internal/tui/settings"
	"github.com/peasant-labs/peasant/internal/tui/settings/scannerfix"
	"github.com/peasant-labs/peasant/internal/tui/theme"
	"github.com/peasant-labs/peasant/internal/tui/upgradeprogress"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

type terminalCapture struct {
	name string
	view string
}

type renderedSheet struct {
	fixture sheetFixture
	ansi    string
	rows    []sheetRow
}

// sheetRow names one composed contact-sheet row (one guided section, one
// selection state/theme pair, or one push state/theme pair) and how many
// lines of the sheet's ANSI content it occupies. validateContentFits uses
// this to name the first row that would be cropped when content overflows
// the fixture's declared canvas, rather than reporting only a raw pixel
// count.
type sheetRow struct {
	label string
	lines int
}

func renderSheets(document captureDocument) ([]renderedSheet, error) {
	workingDirectory, err := os.MkdirTemp("", "peasant-guided-screenshots-")
	if err != nil {
		return nil, fmt.Errorf("create isolated screenshot workspace: %w", err)
	}
	if !keepScreenshotScratch() {
		defer os.RemoveAll(workingDirectory)
	}

	guidedCaptures := make(map[string]terminalCapture, len(document.GuidedCaptures))
	guidedSections := make(map[guidedSection]guidedSectionFixture, len(document.GuidedSections))
	for _, section := range document.GuidedSections {
		guidedSections[section.Key] = section
	}
	for index, capture := range document.GuidedCaptures {
		view, renderErr := renderGuidedCapture(workingDirectory, index, capture)
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, guidedSections[capture.Section].WantContains, nil); err != nil {
			return nil, err
		}
		guidedCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	selectionCaptures := make(map[string]terminalCapture, len(document.SelectionCaptures))
	selectionStates := make(map[selectionState]selectionStateFixture, len(document.SelectionStates))
	for _, state := range document.SelectionStates {
		selectionStates[state.Key] = state
	}
	for index, capture := range document.SelectionCaptures {
		state := selectionStates[capture.State]
		view, renderErr := renderSelectionCapture(workingDirectory, index, document.Selection, capture, state)
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, state.WantContains, state.WantAbsent); err != nil {
			return nil, err
		}
		selectionCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	pushCaptures := make(map[string]terminalCapture, len(document.PushCaptures))
	pushStates := make(map[pushState]pushStateFixture, len(document.PushStates))
	for _, state := range document.PushStates {
		pushStates[state.Key] = state
	}
	for _, capture := range document.PushCaptures {
		view, renderErr := renderPushCapture(document.Push, capture)
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, pushStates[capture.State].WantContains, nil); err != nil {
			return nil, err
		}
		pushCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	ingestProgressCaptures := make(map[string]terminalCapture, len(document.IngestProgressCaptures))
	ingestProgressStates := make(map[ingestProgressState]ingestProgressStateFixture, len(document.IngestProgressStates))
	for _, state := range document.IngestProgressStates {
		ingestProgressStates[state.Key] = state
	}
	for index, capture := range document.IngestProgressCaptures {
		view, renderErr := renderIngestProgressCapture(workingDirectory, index, capture, ingestProgressStates[capture.State])
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, ingestProgressStates[capture.State].WantContains, ingestProgressStates[capture.State].WantAbsent); err != nil {
			return nil, err
		}
		ingestProgressCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	pullProgressCaptures := make(map[string]terminalCapture, len(document.PullProgressCaptures))
	pullProgressStates := make(map[pullProgressState]pullProgressStateFixture, len(document.PullProgressStates))
	for _, state := range document.PullProgressStates {
		pullProgressStates[state.Key] = state
	}
	for _, capture := range document.PullProgressCaptures {
		view, renderErr := renderPullProgressCapture(capture)
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, pullProgressStates[capture.State].WantContains, pullProgressStates[capture.State].WantAbsent); err != nil {
			return nil, err
		}
		pullProgressCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	discoveryCaptures := make(map[string]terminalCapture, len(document.DiscoveryProgressCaptures))
	discoveryStates := make(map[discoveryProgressState]discoveryProgressStateFixture, len(document.DiscoveryProgressStates))
	for _, state := range document.DiscoveryProgressStates {
		discoveryStates[state.Key] = state
	}
	for _, capture := range document.DiscoveryProgressCaptures {
		state := discoveryStates[capture.State]
		view, renderErr := renderDiscoveryProgressCapture(capture, state)
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, state.WantContains, state.WantAbsent); err != nil {
			return nil, err
		}
		discoveryCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	upgradeProgressCaptures := make(map[string]terminalCapture, len(document.UpgradeProgressCaptures))
	upgradeProgressStates := make(map[upgradeProgressState]upgradeProgressStateFixture, len(document.UpgradeProgressStates))
	for _, state := range document.UpgradeProgressStates {
		upgradeProgressStates[state.Key] = state
	}
	for _, capture := range document.UpgradeProgressCaptures {
		state := upgradeProgressStates[capture.State]
		view, renderErr := renderUpgradeProgressCapture(capture)
		if renderErr != nil {
			return nil, renderErr
		}
		if err := validateTerminalCapture(capture.Name, view, capture.Width, capture.Height, state.WantContains, state.WantAbsent); err != nil {
			return nil, err
		}
		upgradeProgressCaptures[capture.Name] = terminalCapture{name: capture.Name, view: view}
	}

	sheets := make([]renderedSheet, 0, len(document.Sheets))
	for _, sheet := range document.Sheets {
		var content string
		var rows []sheetRow
		switch sheet.Kind {
		case sheetKindGuided:
			content, rows, err = composeGuidedSheet(sheet, document.GuidedSections, document.GuidedCaptures, guidedCaptures)
		case sheetKindSelection:
			content, rows, err = composeSelectionSheet(sheet, document.SelectionStates, document.SelectionCaptures, selectionCaptures)
		case sheetKindPush:
			content, rows, err = composePushSheet(sheet, document.PushStates, document.PushCaptures, pushCaptures)
		case sheetKindIngest:
			content, rows, err = composeIngestProgressSheet(sheet, document.IngestProgressStates, document.IngestProgressCaptures, ingestProgressCaptures)
		case sheetKindPullProgress:
			content, rows, err = composePullProgressSheet(sheet, document.PullProgressStates, document.PullProgressCaptures, pullProgressCaptures)
		case sheetKindDiscovery:
			content, rows, err = composeDiscoveryProgressSheet(sheet, document.DiscoveryProgressStates, document.DiscoveryProgressCaptures, discoveryCaptures)
		case sheetKindUpgradeProgress:
			content, rows, err = composeUpgradeProgressSheet(sheet, document.UpgradeProgressStates, document.UpgradeProgressCaptures, upgradeProgressCaptures)
		case sheetKindCompletion:
			content, rows, err = renderCompletionSheet(workingDirectory, sheet, document.Completion)
		case sheetKindSetup:
			content, rows, err = renderSetupSheet(workingDirectory, sheet, document.Setup, document.Selection)
		default:
			err = fmt.Errorf("compose unknown screenshot sheet kind %q", sheet.Kind)
		}
		if err != nil {
			return nil, err
		}
		sheets = append(sheets, renderedSheet{fixture: sheet, ansi: content, rows: rows})
	}
	return sheets, nil
}

// renderDiscoveryProgressCapture mounts the same spinner that kickstart writes
// to stderr. Synthetic callbacks stand in for a scanner: the phase-only case
// deliberately receives no count callback after the previous phase resets.
func renderDiscoveryProgressCapture(capture discoveryProgressCaptureFixture, state discoveryProgressStateFixture) (string, error) {
	spinner := discoveryprogress.New(io.Discard, false)
	spinner.SetPhase("previous")
	spinner.SetProgress(1, 2)
	spinner.SetDiscoveryRequiredRereads(1)
	spinner.SetPhase(state.Phase)
	if state.Total > 0 {
		spinner.SetProgress(state.Done, state.Total)
	}
	if state.RequiredRereads != nil {
		spinner.SetDiscoveryRequiredRereads(*state.RequiredRereads)
	}
	view := spinner.View()
	if lipgloss.Height(view) > capture.Height || lipgloss.Width(view) > capture.Width {
		return "", fmt.Errorf("discovery spinner overflows capture %q", capture.Name)
	}
	// The CLI's spinner is an unstyled single line on the user's terminal. The
	// panel supplies that terminal's theme and remaining viewport without
	// changing the spinner's content or concealing an overflow.
	canvas := kit.NewPanel(captureThemeValue(capture.Theme))
	canvas.SetSize(capture.Width, capture.Height)
	canvas.Rendered(view)
	return canvas.View(), nil
}

type captureIngestProgress struct {
	*ingest.ProgressState
	lane *ingest.WriteLaneProgress
}

func (p *captureIngestProgress) WriteLaneSnapshot() (ingest.WriteLaneProgress, bool) {
	if p.lane == nil {
		return ingest.WriteLaneProgress{}, false
	}
	return *p.lane, true
}

func captureProgress(state ingestProgressStateFixture) *captureIngestProgress {
	progress := &captureIngestProgress{ProgressState: ingest.NewProgressState()}
	if state.Lane != nil {
		progress.lane = &ingest.WriteLaneProgress{Queued: state.Lane.Queued, Busy: time.Duration(state.Lane.BusyMs) * time.Millisecond, Elapsed: time.Duration(state.Lane.ElapsedMs) * time.Millisecond}
	}
	return progress
}

func renderIngestProgressCapture(workingDirectory string, index int, capture ingestProgressCaptureFixture, state ingestProgressStateFixture) (string, error) {
	if capture.State != ingestProgressStateRunning && capture.State != ingestProgressStateCandidates && capture.State != ingestProgressStateUnknownTotal {
		return renderHarvestInlineCapture(capture, state)
	}
	draft, err := newCaptureDraft(workingDirectory, fmt.Sprintf("ingest-progress-%02d", index), true)
	if err != nil {
		return "", err
	}
	clock := fixedCaptureClock{now: timeDateForCapture()}
	progress := captureProgress(state)
	var tick func(time.Time) tea.Msg
	program := kickstart.NewProgram(kickstart.ProgramDeps{
		Theme:             captureThemeValue(capture.Theme),
		Draft:             draft,
		Source:            scannerfix.NewFixtureTreeSource("standard"),
		AlreadyConnected:  true,
		Clock:             &clock,
		Progress:          progress,
		ProgressAnimation: animation.IngestAnimation(),
		Tick: func(_ time.Duration, callback func(time.Time) tea.Msg) tea.Cmd {
			tick = callback
			return func() tea.Msg { return callback(clock.Now()) }
		},
		Ingest: func(context.Context) (*ftue.IngestResult, error) {
			return &ftue.IngestResult{New: 1}, nil
		},
	})
	program.SetSize(capture.Width, capture.Height)
	program = drainProgram(program, program.Init())
	program, command := advanceProgramToIngest(program)
	if program.Phase() != kickstart.PhaseIngest || command == nil || tick == nil {
		return "", fmt.Errorf("render ingest progress capture %q: phase=%s command=%t tick=%t, want active ingest", capture.Name, program.Phase(), command != nil, tick != nil)
	}
	discoveryTotal := 4
	if capture.State == ingestProgressStateUnknownTotal {
		discoveryTotal = 0
	}
	progress.Update(ingest.ProgressEvent{Kind: ingest.KindStart, Stage: ingest.StageDiscover, Total: discoveryTotal})
	if capture.State == ingestProgressStateRunning {
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiscover, Done: 4, Total: 4})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiff, Done: 4, Total: 4})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageFilter, Done: 4, Total: 4})
		if state.Candidates != nil {
			progress.Update(ingest.ProgressEvent{Kind: ingest.KindCandidates, Stage: ingest.StageExtract, Total: *state.Candidates})
		}
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindStart, Stage: ingest.StageExtract, Total: 4, BytesTotal: state.BytesTotal})
	}
	program, _ = program.Update(tick(clock.Now()))
	clock.now = clock.now.Add(2 * time.Second)
	if capture.State == ingestProgressStateRunning {
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindAdvance, Stage: ingest.StageExtract, Delta: 1, Total: 4, BytesDelta: state.BytesDone})
	} else if capture.State != ingestProgressStateUnknownTotal {
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindAdvance, Stage: ingest.StageDiscover, Delta: 1, Total: discoveryTotal})
	}
	if capture.State == ingestProgressStateCandidates {
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiscover, Done: 4, Total: 4})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiff, Done: 9, Total: 9})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageFilter, Done: 9, Total: 9})
		if state.Candidates != nil {
			progress.Update(ingest.ProgressEvent{Kind: ingest.KindCandidates, Stage: ingest.StageExtract, Total: *state.Candidates})
		}
	}
	program, _ = program.Update(tick(clock.Now()))
	return program.View(), nil
}

func renderHarvestInlineCapture(capture ingestProgressCaptureFixture, state ingestProgressStateFixture) (string, error) {
	started := timeDateForCapture()
	progress := captureProgress(state)
	progress.Update(ingest.ProgressEvent{Kind: ingest.KindStart, Stage: ingest.StageDiscover, Total: 4})
	activeStage := ingest.StageDiscover
	if capture.State == ingestProgressStateHarvestInline {
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiscover, Done: 4, Total: 4})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiff, Done: 4, Total: 4})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageFilter, Done: 4, Total: 4})
		if state.Candidates != nil {
			progress.Update(ingest.ProgressEvent{Kind: ingest.KindCandidates, Stage: ingest.StageExtract, Total: *state.Candidates})
		}
		activeStage = ingest.StageExtract
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindStart, Stage: activeStage, Total: 4, BytesTotal: state.BytesTotal})
	}
	model := harvestprogress.New(harvestprogress.Options{Progress: progress, Animation: animation.IngestAnimation(), Theme: captureThemeValue(capture.Theme), StartedAt: started, Detailed: capture.State == ingestProgressStateHarvestCanceled})
	updated, _ := model.Update(tea.WindowSizeMsg{Width: capture.Width, Height: capture.Height})
	reached := started.Add(2 * time.Second)
	if capture.State == ingestProgressStateHarvestInline {
		// Seen from its first item on, long enough for a time left.
		updated, _ = updated.Update(harvestprogress.TickMsg(started))
		reached = started.Add(6 * time.Second)
	}
	model = updated.(harvestprogress.Model)
	progress.Update(ingest.ProgressEvent{Kind: ingest.KindAdvance, Stage: activeStage, Delta: 1, Total: 4, BytesDelta: state.BytesDone})
	updated, _ = model.Update(harvestprogress.TickMsg(reached))
	if capture.State == ingestProgressStateHarvestCanceling || capture.State == ingestProgressStateHarvestCanceled {
		updated, _ = updated.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		progress.Update(ingest.ProgressEvent{Kind: ingest.KindEnd, Stage: ingest.StageDiscover, Done: 2, Total: 4, Err: context.Canceled})
		updated, _ = updated.Update(harvestprogress.TickMsg(started.Add(9 * time.Second)))
	}
	if capture.State == ingestProgressStateHarvestCanceled {
		updated, _ = updated.Update(ingestprogress.FinalMsg{At: started.Add(12 * time.Second), Snapshot: progress.Snapshot(), Outcome: ingestprogress.FinalCanceled})
	}
	view := updated.(harvestprogress.Model).View().Content
	if lipgloss.Height(view) > capture.Height || lipgloss.Width(view) > capture.Width {
		return "", fmt.Errorf("inline harvest overflows the capture terminal")
	}
	// The inline program intentionally occupies only its content rows. The
	// capture canvas represents the remaining terminal viewport, without
	// changing the production view or concealing overflow.
	canvas := kit.NewPanel(captureThemeValue(capture.Theme))
	canvas.SetSize(capture.Width, capture.Height)
	canvas.Rendered(view)
	return canvas.View(), nil
}

// renderPullProgressCapture mounts the REAL bulk-pull progress surface —
// the same pullprogress.Model the collective-pull stderr reporter renders
// on its throttled refreshes — over scrubbed synthetic counts and a fixed
// elapsed run time per state. The running bar advances 1/4; the canceling
// and canceled states retain the reached 2/4 beside their footers, exactly
// as the interrupted run does.
func renderPullProgressCapture(capture pullProgressCaptureFixture) (string, error) {
	model := pullprogress.New(captureThemeValue(capture.Theme))
	switch capture.State {
	case pullProgressStateRunning:
		model.SetTotal(4)
		model.SetDone(1)
		model.SetElapsed(2 * time.Second)
	case pullProgressStateCanceling:
		model.SetTotal(4)
		model.SetDone(2)
		model.SetElapsed(9 * time.Second)
		model.MarkCanceling()
	case pullProgressStateCanceled:
		model.SetTotal(4)
		model.SetDone(2)
		model.SetElapsed(12 * time.Second)
		model.MarkCanceled()
	default:
		return "", fmt.Errorf("render pull progress capture %q: unknown pull progress state %q", capture.Name, capture.State)
	}
	model.SetSize(capture.Width, 0)
	view := model.View()
	if lipgloss.Height(view) > capture.Height || lipgloss.Width(view) > capture.Width {
		return "", fmt.Errorf("pull progress overflows the capture terminal")
	}
	// The production surface is three content rows by design. The capture
	// canvas represents the remaining terminal viewport, without changing
	// the production view or concealing overflow — the same canvas
	// discipline as the inline harvest capture.
	canvas := kit.NewPanel(captureThemeValue(capture.Theme))
	canvas.SetSize(capture.Width, capture.Height)
	canvas.Rendered(view)
	return canvas.View(), nil
}

func renderGuidedCapture(workingDirectory string, index int, capture guidedCaptureFixture) (string, error) {
	draft, err := newCaptureDraft(workingDirectory, fmt.Sprintf("guided-%02d", index), true)
	if err != nil {
		return "", err
	}
	registry := kickstart.BuildRegistry(kickstart.Options{
		Source:                scannerfix.NewFixtureTreeSource("standard"),
		VillageConnected:      true,
		ClaudeSessionsPresent: true,
	})
	var selected settings.Section
	for _, section := range registry.Sections {
		if section.Key == capture.Section.String() {
			selected = section
			break
		}
	}
	if selected.Key == "" {
		return "", fmt.Errorf("render guided capture %q: canonical registry has no section %q", capture.Name, capture.Section)
	}
	flow := settings.NewFlow(captureThemeValue(capture.Theme), settings.Registry{Sections: []settings.Section{selected}}, draft)
	flow.SetSize(capture.Width, capture.Height)
	return flow.View(), nil
}

// captureClock is the time every capture is taken at, so dates in it never
// change.
func captureClock() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) }

func renderSelectionCapture(
	workingDirectory string,
	index int,
	selection selectionFixture,
	capture selectionCaptureFixture,
	state selectionStateFixture,
) (string, error) {
	// Every selection state reviews the mode-all conversion except the
	// remote-less project, whose point is a from-empty project selection: its
	// draft starts in selected mode with nothing chosen, so the spacebar press
	// is what checks the path-labeled project.
	draft, err := newCaptureDraft(workingDirectory, fmt.Sprintf("selection-%02d", index), state.Key == selectionStateRemoteLess)
	if err != nil {
		return "", err
	}
	th := captureThemeValue(capture.Theme)
	listings, err := listingsWithHarnessTranscripts(workingDirectory, index, selection)
	if err != nil {
		return "", err
	}
	source := kickstart.NewScannerTreeSource(
		listings,
		kickstart.WithPathIdentityResolver(capturePathResolver{}),
		kickstart.WithRepositoryIdentityResolver(newCaptureRepositoryResolver(selection.Repositories)),
		kickstart.WithIngestedSessionIDs(selection.Ingested),
		// The cohort above is roots-only, as production's is, so the parent
		// row's child count can only come from the discovered relation. This
		// is what makes the capture evidence that a person sees the badge,
		// rather than evidence that the renderer can draw one.
		kickstart.WithSubagentRelation(captureSubagentRelation(selection)),
		// The cohort above is roots-only, as production's is, so the parent
		// row's child count can only come from the discovered relation. This
		// is what makes the capture evidence that a person sees the badge,
		// rather than evidence that the renderer can draw one.
		// The cohort above is roots-only, as production's is, so the parent
		// row's child count can only come from the discovered relation. This
		// is what makes the capture evidence that a person sees the badge,
		// rather than evidence that the renderer can draw one.
	)
	captureOptions := kickstart.TerminalCaptureOptions()
	if state.Key == selectionStateBudgetPreview {
		captureOptions.SourceCapBytes = 200
	}
	sourceTurns := kickstart.NewSourceTurns(&ingest.OSFileSystem{}, listings, kickstart.WithSourceTurnsCaptureOptions(captureOptions))
	program := kickstart.NewProgram(kickstart.ProgramDeps{
		Theme:  th,
		Draft:  draft,
		Source: source,
		Preview: kickstart.NewListingPreview(
			th,
			listings,
			// The store first, then the transcript the harness wrote. This is
			// the order the mounted command wires, so a session with no store
			// row previews from its own source file.
			storedThenHarnessTurns(selection.Transcripts, sourceTurns),
			kickstart.WithSessionPreviewNotice(sourceTurns.Notice),
			kickstart.WithSessionPreviewEndNotice(sourceTurns.EndNotice),
			kickstart.WithListingPreviewContextSource(source),
			kickstart.WithDiscoveryInventory(state.DiscoveryInventory),
			kickstart.WithPreviewClock(captureClock),
		),
	})
	program.SetSize(capture.Width, capture.Height)
	program, command := program.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	program = drainProgram(program, command)
	if program.Phase() != kickstart.PhaseFlow {
		return "", fmt.Errorf("render selection capture %q: declining the optional login left phase=%s, want flow", capture.Name, program.Phase())
	}
	if state.Query != "" {
		program = sendProgramMessage(program, tea.KeyPressMsg{Code: '/', Text: "/"})
		for _, value := range state.Query {
			program = sendProgramMessage(program, tea.KeyPressMsg{Code: value, Text: string(value)})
		}
		program = sendProgramMessage(program, tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	if state.Key == selectionStateRemoteLess {
		// The remote-less project is the first root (a resolved path sorts
		// before the fixture's synthetic submodule cohort). Spacebar on its row
		// is the state under review: the checked, path-labeled project whose
		// sessions render directly beneath it, with no branch row. Expanding
		// the row makes those flattened session rows part of the capture, and
		// the validation markers then prove the toggle applied.
		program = advanceToMarkers(program, []string{selectionRemoteLessLabel})
		program = sendProgramMessage(program, tea.KeyPressMsg{Code: ' '})
		program = sendProgramMessage(program, tea.KeyPressMsg{Code: 'l', Text: "l"})
	}
	// Preview states navigate by their own required markers, so a fixture that
	// adds or reorders a project root cannot silently leave a capture on the
	// wrong row.
	if state.Key == selectionStateProjectPreview || state.Key == selectionStateBranchPreview ||
		state.Key == selectionStateSessionPreview || state.Key == selectionStateSourcePreview ||
		state.Key == selectionStateBudgetPreview || state.Key == selectionStatePiPreview {
		program = advanceToMarkers(program, state.WantContains)
	}
	return program.View(), nil
}

type fixedCaptureClock struct{ now time.Time }

func (c fixedCaptureClock) Now() time.Time { return c.now }

func timeDateForCapture() time.Time {
	return time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
}

func advanceProgramToIngest(program kickstart.Program) (kickstart.Program, tea.Cmd) {
	for step := 0; step < 32; step++ {
		if strings.Contains(ansi.Strip(program.View()), "review your changes") {
			program, command := program.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			if program.ConfirmingNoProjects() {
				program, _ = program.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
				program, command = program.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			}
			return program, command
		}
		program = sendProgramMessage(program, tea.KeyPressMsg{Code: tea.KeyTab})
	}
	return program, nil
}

// advanceToMarkers steps the tree cursor one visible row at a time until the
// screen shows every marker the state requires. Deriving the number of steps
// keeps the capture on the intended row when the tree adds or reorders a row.
// The capture validator still fails when no row shows the markers.
func advanceToMarkers(program kickstart.Program, markers []string) kickstart.Program {
	const maxSteps = 12
	for i := 0; i < maxSteps; i++ {
		if captureShowsMarkers(program.View(), markers) {
			return program
		}
		program = sendProgramMessage(program, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	return program
}

func captureShowsMarkers(view string, markers []string) bool {
	plain := ansi.Strip(view)
	for _, marker := range markers {
		if !strings.Contains(plain, marker) {
			return false
		}
	}
	return true
}

// listingsWithHarnessTranscripts writes the fixture's harness transcripts into
// the isolated capture workspace and points their listings at them. The files
// exist only for the capture run and hold scrubbed fixture text.
func listingsWithHarnessTranscripts(workingDirectory string, index int, selection selectionFixture) ([]ftue.SessionListing, error) {
	listings := append([]ftue.SessionListing(nil), selection.Listings...)
	if len(selection.SourceTranscripts) == 0 {
		return listings, nil
	}
	dir := filepath.Join(workingDirectory, fmt.Sprintf("harness-%02d", index))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create harness transcript workspace: %w", err)
	}
	for i := range listings {
		lines, ok := selection.SourceTranscripts[listings[i].SessionID]
		if !ok {
			continue
		}
		if padding, padded := selection.SourceTranscriptPadding[listings[i].SessionID]; padded {
			payload := strings.Repeat("x", padding.ContentBytes)
			for line := 0; line < padding.LineCount; line++ {
				lines = append(lines, fmt.Sprintf(
					`{"type":"assistant","uuid":"padding-%d","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`,
					line, payload))
			}
		}
		path := filepath.Join(dir, listings[i].SessionID+".jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			return nil, fmt.Errorf("write harness transcript %q: %w", path, err)
		}
		listings[i].Source.Path = path
	}
	return listings, nil
}

// storedThenHarnessTurns reads the store first and falls back to the harness
// transcript, which is the order the mounted command wires.
func storedThenHarnessTurns(transcripts map[string][]selectionTurnFixture, harness *kickstart.SourceTurns) kickstart.SessionTurnsFunc {
	stored := selectionTurns(transcripts)
	return func(sessionID string) ([]ingest.Turn, error) {
		turns, err := stored(sessionID)
		if err != nil {
			return nil, err
		}
		if len(turns) > 0 {
			return turns, nil
		}
		return harness.Turns(sessionID)
	}
}

// renderPushCapture drives the REAL push wizard - the same model the push
// command mounts - into one screen and returns its rendered view.
func renderPushCapture(fixture pushFixture, capture pushCaptureFixture) (string, error) {
	turns, err := pushPublishedTurns(fixture)
	if err != nil {
		return "", fmt.Errorf("render push capture %q: %w", capture.Name, err)
	}
	// A representative private run and license, so the consent screen shows the
	// lines the real wizard renders; CC BY matches the wizard render goldens.
	audience := func([]string) (push.Audience, error) {
		return push.Audience{Visibility: config.VisibilityPrivate, License: push.LicenseChoice{License: config.LicenseCCBY}}, nil
	}
	model := push.NewPushWizard(captureThemeValue(capture.Theme), pushWizardSessions(fixture), turns, audience).
		WithUnreadParts(pushUnreadParts(fixture))
	current := sendPushMessage(model, tea.WindowSizeMsg{Width: capture.Width, Height: capture.Height})
	switch capture.State {
	case pushStateStart:
	case pushStateSelection:
		current = acceptPushStart(current)
	case pushStateSessionPreview:
		// One row down from the opening project row is its session, which is
		// what makes the pane draw a transcript.
		current = sendPushMessage(acceptPushStart(current), tea.KeyPressMsg{Code: tea.KeyDown})
	case pushStateNeedsIngest:
		current = sendPushMessage(acceptPushStart(current), tea.KeyPressMsg{Code: tea.KeyDown})
		current = sendPushMessage(current, tea.KeyPressMsg{Code: tea.KeyDown})
	case pushStateConsent:
		current = sendPushMessage(acceptPushStart(current), tea.KeyPressMsg{Code: tea.KeyEnter})
	case pushStateConsentDetails:
		current = sendPushMessage(acceptPushStart(current), tea.KeyPressMsg{Code: tea.KeyEnter})
		current = sendPushMessage(current, tea.KeyPressMsg{Code: 'd', Text: "d"})
	case pushStateReceipt:
		current = sendPushMessage(acceptPushStart(current), tea.KeyPressMsg{Code: tea.KeyEnter})
		current = sendPushMessage(current, tea.KeyPressMsg{Code: tea.KeyEnter})
	case pushStateHelp:
		current = sendPushMessage(acceptPushStart(current), tea.KeyPressMsg{Code: '?', Text: "?"})
	default:
		return "", fmt.Errorf("render push capture %q: unknown push state %q", capture.Name, capture.State)
	}
	return current.View().Content, nil
}

// acceptPushStart answers the opening prompt with yes, which opens the
// selection tree. The prompt opens on "yes".
func acceptPushStart(model push.PushWizardModel) push.PushWizardModel {
	return sendPushMessage(model, tea.KeyPressMsg{Code: tea.KeyEnter})
}

// sendPushMessage advances the wizard and settles the work the message started.
//
// It settles FOLLOW-UP work too, which is what gets a preview onto the capture.
// Answering the opening prompt produces a result message, and handling that
// message is what issues the preview load; a drain that stopped at the first
// level dropped the load and every selection capture read "loading preview".
func sendPushMessage(model push.PushWizardModel, message tea.Msg) push.PushWizardModel {
	updated, command := model.Update(message)
	return drainPushWizard(updated.(push.PushWizardModel), command, pushDrainDepth)
}

// pushDrainDepth bounds the follow-up drain so a repeating animation tick
// cannot loop the capture.
const pushDrainDepth = 3

func drainPushWizard(model push.PushWizardModel, command tea.Cmd, depth int) push.PushWizardModel {
	if command == nil || depth <= 0 {
		return model
	}
	for _, message := range collectMessages(command) {
		updated, follow := model.Update(message)
		model = updated.(push.PushWizardModel)
		model = drainPushWizard(model, follow, depth-1)
	}
	return model
}

// pushWizardSessions turns the fixture inventory into the candidate list the
// wizard mounts over.
func pushWizardSessions(fixture pushFixture) []push.PushWizardSession {
	sessions := make([]push.PushWizardSession, 0, len(fixture.Sessions))
	for _, row := range fixture.Sessions {
		candidate := push.PushWizardSession{
			Row: ingest.PushSessionRow{
				SessionID:    row.SessionID,
				ModelHarness: row.Harness,
				ProjectName:  row.Project,
				StartMs:      row.StartMs,
			},
			Meta:   pushCaptureMetadata(row.Redaction),
			Action: push.PushWithRedaction,
		}
		if row.Withheld {
			candidate.Action = push.PushExclude
			candidate.Locked = true
		}
		if row.NeedsIngest {
			candidate.Action = push.PushExclude
			candidate.NeedsIngest = true
			candidate.Meta = nil
		}
		sessions = append(sessions, candidate)
	}
	return sessions
}

// pushPublishedTurns is the preview read the captured wizard mounts with: the
// fixture's recorded entries, through the REAL push redactor at the level a
// push runs at. The sheet therefore shows the transcript a publish would send,
// including the placeholders redaction leaves behind.
func pushPublishedTurns(fixture pushFixture) (push.PublishedTurnsFunc, error) {
	redactor, err := redact.NewRedactor(config.RecommendedRedactionLevel, nil, redact.XDGPaths{})
	if err != nil {
		return nil, fmt.Errorf("build the push preview redactor: %w", err)
	}
	unread := make(map[string]int, len(fixture.Sessions))
	for _, session := range fixture.Sessions {
		unread[session.SessionID] = session.UnreadParts
	}
	stored := make(map[string][]schema.SessionEntry, len(fixture.Transcripts))
	for sessionID, rows := range fixture.Transcripts {
		entries := make([]schema.SessionEntry, 0, len(rows))
		for index, row := range rows {
			content := row.Content
			entries = append(entries, schema.SessionEntry{
				SessionID:      schema.SessionID(sessionID),
				EntryIndex:     index,
				EntryType:      schema.EntryType(row.EntryType),
				Role:           schema.Role(row.Role),
				ContentPreview: &content,
			})
		}
		for part := range unread[sessionID] {
			entry, err := pushUnreadEntry(sessionID, len(rows)+part)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
		stored[sessionID] = entries
	}
	return push.NewPublishedTurns(func(sessionID string) (push.StoredContent, error) {
		// The captured screens stand for complete recordings, so none of them
		// carries the partial-preview line.
		return push.StoredContent{Entries: stored[sessionID]}, nil
	}, redactor), nil
}

// pushUnreadEntry is the row a harvest stores for one source part peasant can't
// read, built by the production code.
func pushUnreadEntry(sessionID string, index int) (schema.SessionEntry, error) {
	record, err := ingest.NewRetainedUnknown(ingest.HarnessClaudeCode, "record", "future-event", ingest.UnknownSourcePosition{
		Line:   index + 1,
		Public: &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: int64(index), Position: int64(index)},
	}, json.RawMessage(`{"type":"future-event"}`))
	if err != nil {
		return schema.SessionEntry{}, fmt.Errorf("build an unread part for push session %q: %w", sessionID, err)
	}
	return ingest.RetainedUnknownEntry(ingest.SessionID(sessionID), index, record)
}

// pushUnreadParts counts the unread parts the fixture gives the sessions.
func pushUnreadParts(fixture pushFixture) push.UnreadPartsFunc {
	return func(sessionIDs []string) (int, error) {
		total := 0
		for _, session := range fixture.Sessions {
			if slices.Contains(sessionIDs, session.SessionID) {
				total += session.UnreadParts
			}
		}
		return total, nil
	}
}

// pushCaptureMetadata builds the stored-copy record one redaction state
// produces, so the captured rows read as the wizard reads them.
func pushCaptureMetadata(state pushRedactionState) *schema.UnifiedMetadata {
	switch state {
	case pushRedactionCurrent:
		return &schema.UnifiedMetadata{
			ContentHash: "content-hash",
			Redaction:   schema.RedactionInfo{Applied: true, ContentHashAtRedact: "content-hash"},
		}
	case pushRedactionStale:
		return &schema.UnifiedMetadata{
			ContentHash: "content-hash-new",
			Redaction:   schema.RedactionInfo{Applied: true, ContentHashAtRedact: "content-hash-old"},
		}
	default:
		return &schema.UnifiedMetadata{ContentHash: "content-hash"}
	}
}

func selectionTurns(transcripts map[string][]selectionTurnFixture) kickstart.SessionTurnsFunc {
	return func(sessionID string) ([]ingest.Turn, error) {
		rows := transcripts[sessionID]
		turns := make([]ingest.Turn, 0, len(rows))
		for index, row := range rows {
			turns = append(turns, ingest.Turn{
				Index:     index,
				Role:      row.Role,
				EntryType: row.EntryType,
				Content:   row.Content,
			})
		}
		return turns, nil
	}
}

type capturePathResolver struct{}

func (capturePathResolver) Resolve(dir string) (ingest.ClonePath, error) {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", fmt.Errorf("capture path %q is not a clean absolute path", dir)
	}
	return ingest.ClonePath(dir), nil
}

type captureRepositoryResolver map[ingest.ClonePath]ingest.RepositoryIdentity

func newCaptureRepositoryResolver(fixtures []selectionRepositoryFixture) captureRepositoryResolver {
	resolver := make(captureRepositoryResolver, len(fixtures))
	for _, fixture := range fixtures {
		resolver[ingest.ClonePath(fixture.ClonePath)] = ingest.RepositoryIdentity{
			CohortKey:    ingest.RepositoryCohortKey(fixture.CohortKey),
			GitDirectory: ingest.RepositoryPath(fixture.GitDirectory),
		}
	}
	return resolver
}

func (r captureRepositoryResolver) ResolveRepositoryIdentity(_ context.Context, clonePath ingest.ClonePath) (ingest.RepositoryIdentity, error) {
	identity, ok := r[clonePath]
	if !ok {
		return ingest.RepositoryIdentity{}, fmt.Errorf("capture fixture has no repository identity for %q", clonePath)
	}
	return identity, nil
}

var _ ingest.PathIdentityResolver = capturePathResolver{}
var _ ingest.RepositoryIdentityResolver = captureRepositoryResolver{}

func newCaptureDraft(workingDirectory, name string, selected bool) (*settings.Draft, error) {
	configPath := filepath.Join(workingDirectory, name, "config.yaml")
	loaded := config.BaseConfig()
	if selected {
		loaded.Selection.Mode = config.SelectionModeSelected
	}
	if err := config.SaveAtomic(configPath, loaded); err != nil {
		return nil, fmt.Errorf("seed screenshot config %q: %w", configPath, err)
	}
	draft, err := settings.NewDraft(configPath, loaded)
	if err != nil {
		return nil, fmt.Errorf("open screenshot draft %q: %w", configPath, err)
	}
	return draft, nil
}

func captureThemeValue(name captureTheme) theme.Theme {
	if name == captureThemeLight {
		return theme.New(theme.ModeLight)
	}
	return theme.New(theme.ModeDark)
}

func validateTerminalCapture(name, view string, width, height int, wantContains, wantAbsent []string) error {
	lines := strings.Split(view, "\n")
	if len(lines) != height {
		return fmt.Errorf("render terminal capture %q: height=%d, want exactly %d rows", name, len(lines), height)
	}
	for index, line := range lines {
		if lineWidth := lipgloss.Width(line); lineWidth != width {
			return fmt.Errorf("render terminal capture %q: row %d width=%d, want exactly %d cells", name, index, lineWidth, width)
		}
	}
	plain := ansi.Strip(view)
	for _, marker := range wantContains {
		if !strings.Contains(plain, marker) {
			return fmt.Errorf("render terminal capture %q: mounted view omits required marker %q", name, marker)
		}
	}
	for _, marker := range wantAbsent {
		if strings.Contains(plain, marker) {
			return fmt.Errorf("render terminal capture %q: mounted view carries forbidden marker %q, which must stay hidden", name, marker)
		}
	}
	return nil
}

func composeGuidedSheet(
	sheet sheetFixture,
	sections []guidedSectionFixture,
	cases []guidedCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(sections))
	meta := make([]sheetRow, 0, len(sections))
	for _, section := range sections {
		left, err := guidedCaptureFor(cases, captures, section.Key, sheet.Theme, 80, 24)
		if err != nil {
			return "", nil, err
		}
		right, err := guidedCaptureFor(cases, captures, section.Key, sheet.Theme, 120, 40)
		if err != nil {
			return "", nil, err
		}
		row := joinCapturePair(left, right)
		rows = append(rows, row)
		meta = append(meta, sheetRow{
			label: fmt.Sprintf("guided section %q (%s)", section.Key, sheet.Theme),
			lines: strings.Count(row, "\n") + 1,
		})
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

func composeSelectionSheet(
	sheet sheetFixture,
	states []selectionStateFixture,
	cases []selectionCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(states))
	meta := make([]sheetRow, 0, len(states))
	for _, state := range states {
		themes := []captureTheme{captureThemeDark}
		if state.Key.requiresBothThemes() {
			themes = append(themes, captureThemeLight)
		}
		for _, captureTheme := range themes {
			left, err := selectionCaptureFor(cases, captures, state.Key, captureTheme, 80, 24)
			if err != nil {
				return "", nil, err
			}
			right, err := selectionCaptureFor(cases, captures, state.Key, captureTheme, 120, 40)
			if err != nil {
				return "", nil, err
			}
			row := joinCapturePair(left, right)
			rows = append(rows, row)
			meta = append(meta, sheetRow{
				label: fmt.Sprintf("selection state %q (%s)", state.Key, captureTheme),
				lines: strings.Count(row, "\n") + 1,
			})
		}
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

func composePushSheet(
	sheet sheetFixture,
	states []pushStateFixture,
	cases []pushCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(states)*2)
	meta := make([]sheetRow, 0, len(states)*2)
	for _, state := range states {
		for _, name := range []captureTheme{captureThemeDark, captureThemeLight} {
			left, err := pushCaptureFor(cases, captures, state.Key, name, 80, 24)
			if err != nil {
				return "", nil, err
			}
			right, err := pushCaptureFor(cases, captures, state.Key, name, 120, 40)
			if err != nil {
				return "", nil, err
			}
			row := joinCapturePair(left, right)
			rows = append(rows, row)
			meta = append(meta, sheetRow{
				label: fmt.Sprintf("push state %q (%s)", state.Key, name),
				lines: strings.Count(row, "\n") + 1,
			})
		}
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

func composeIngestProgressSheet(
	sheet sheetFixture,
	states []ingestProgressStateFixture,
	cases []ingestProgressCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(states)*2)
	meta := make([]sheetRow, 0, len(states)*2)
	for _, state := range states {
		for _, name := range []captureTheme{captureThemeDark, captureThemeLight} {
			left, err := ingestProgressCaptureFor(cases, captures, state.Key, name, 80, 24)
			if err != nil {
				return "", nil, err
			}
			right, err := ingestProgressCaptureFor(cases, captures, state.Key, name, 120, 40)
			if err != nil {
				return "", nil, err
			}
			row := joinCapturePair(left, right)
			rows = append(rows, row)
			meta = append(meta, sheetRow{
				label: fmt.Sprintf("ingest progress state %q (%s)", state.Key, name),
				lines: strings.Count(row, "\n") + 1,
			})
		}
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

func ingestProgressCaptureFor(
	cases []ingestProgressCaptureFixture,
	captures map[string]terminalCapture,
	state ingestProgressState,
	captureTheme captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.State == state && capture.Theme == captureTheme && capture.Width == width && capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose ingest progress sheet: no capture for %s/%s/%dx%d", state, captureTheme, width, height)
}

func composePullProgressSheet(
	sheet sheetFixture,
	states []pullProgressStateFixture,
	cases []pullProgressCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(states)*2)
	meta := make([]sheetRow, 0, len(states)*2)
	for _, state := range states {
		themes := []captureTheme{captureThemeDark}
		if state.Key.requiresBothThemes() {
			themes = append(themes, captureThemeLight)
		}
		for _, name := range themes {
			left, err := pullProgressCaptureFor(cases, captures, state.Key, name, 80, 24)
			if err != nil {
				return "", nil, err
			}
			right, err := pullProgressCaptureFor(cases, captures, state.Key, name, 120, 40)
			if err != nil {
				return "", nil, err
			}
			row := joinCapturePair(left, right)
			rows = append(rows, row)
			meta = append(meta, sheetRow{
				label: fmt.Sprintf("pull progress state %q (%s)", state.Key, name),
				lines: strings.Count(row, "\n") + 1,
			})
		}
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

// upgradeProgressPlanForState builds the synthetic plan each captured
// upgrade-progress state mounts. The plan titles and costs mirror the upgrade
// catalog's shapes; no real store or migration is read.
func upgradeProgressPlanForState(state upgradeProgressState) (store.UpgradePlan, error) {
	switch state {
	case upgradeProgressStatePlanQuick, upgradeProgressStatePlanLong, upgradeProgressStateRunningPlain,
		upgradeProgressStateRunningCount, upgradeProgressStateDone, upgradeProgressStateStopped,
		upgradeProgressStateRefused, upgradeProgressStateFailed, upgradeProgressStateFailedEarly,
		upgradeProgressStateStoppedEarly, upgradeProgressStateBetween, upgradeProgressStateFailedBetween,
		upgradeProgressStateFailedAfter:
	default:
		return store.UpgradePlan{}, fmt.Errorf("unknown upgrade progress state %q", state)
	}
	if state == upgradeProgressStatePlanQuick {
		return store.UpgradePlan{From: 71, To: 74, StoreBytes: 46170898432, Steps: []store.UpgradeStep{
			{Version: 72, Kind: store.UpgradeStepSchema, Title: "add the model reference table", Cost: store.UpgradeCostQuick},
			{Version: 73, Kind: store.UpgradeStepSchema, Title: "widen the stored harness set", Cost: store.UpgradeCostScalesWithRows},
			{Version: 74, Kind: store.UpgradeStepSchema, Title: "count conversation turns and fill the count", Cost: store.UpgradeCostScalesWithRows, Counts: store.UpgradeUnitSessions},
		}}, nil
	}
	return store.UpgradePlan{From: 69, To: 76, StoreBytes: 46170898432, Steps: []store.UpgradeStep{
		{Version: 70, Kind: store.UpgradeStepSchema, Title: "add derived lookups", Cost: store.UpgradeCostQuick},
		{Version: 71, Kind: store.UpgradeStepSchema, Title: "add the dispatch index", Cost: store.UpgradeCostQuick},
		{Version: 72, Kind: store.UpgradeStepSchema, Title: "add the model reference table", Cost: store.UpgradeCostQuick},
		{Version: 73, Kind: store.UpgradeStepSchema, Title: "widen the stored harness set", Cost: store.UpgradeCostScalesWithRows},
		{Version: 74, Kind: store.UpgradeStepSchema, Title: "count conversation turns and fill the count", Cost: store.UpgradeCostScalesWithRows, Counts: store.UpgradeUnitSessions},
		{Version: 75, Kind: store.UpgradeStepSchema, Title: "widen entry types and rebuild search", Cost: store.UpgradeCostScalesWithText},
		{Version: 76, Kind: store.UpgradeStepSchema, Title: "repair the search triggers", Cost: store.UpgradeCostQuick},
	}}, nil
}

// renderUpgradeProgressCapture mounts the REAL explicit-upgrade progress
// model — the same child the command runs before its own program starts — over
// the synthetic plan and events for the state. The final block is shown on the
// capture canvas, which represents the terminal around the inline surface.
func renderUpgradeProgressCapture(capture upgradeProgressCaptureFixture) (string, error) {
	plan, err := upgradeProgressPlanForState(capture.State)
	if err != nil {
		return "", err
	}
	model := upgradeprogress.New(upgradeprogress.Options{
		Theme: captureThemeValue(capture.Theme), Plan: plan,
		LogPath: "~/.local/state/peasant/logs/upgrade--1798155248097079000.log",
	})
	send := func(kind store.UpgradeEventKind, step int, elapsed time.Duration, done, of, walBytes int64) {
		model, _ = model.Update(upgradeprogress.EventMsg{Event: store.UpgradeEvent{
			Kind: kind, Step: plan.Steps[step-1], Index: step, Total: len(plan.Steps),
			Done: done, Of: of, Unit: plan.Steps[step-1].Counts, WALBytes: walBytes, Elapsed: elapsed,
		}})
	}
	finish := func(steps ...int) store.UpgradeReport {
		report := store.UpgradeReport{From: plan.From, To: plan.To}
		for _, step := range steps {
			report.Steps = append(report.Steps, store.UpgradeStepResult{Step: plan.Steps[step-1], Duration: time.Second})
		}
		return report
	}
	switch capture.State {
	case upgradeProgressStatePlanQuick, upgradeProgressStatePlanLong:
	case upgradeProgressStateRunningPlain:
		for step := 1; step <= 5; step++ {
			send(store.UpgradeEventStepStarted, step, 0, 0, 0, 0)
			send(store.UpgradeEventStepFinished, step, time.Duration(step)*time.Second, 0, 0, 0)
		}
		send(store.UpgradeEventStepStarted, 6, 0, 0, 0, 0)
		send(store.UpgradeEventStepProgress, 6, 41*time.Second, 0, 0, 13107200)
	case upgradeProgressStateRunningCount:
		for step := 1; step <= 4; step++ {
			send(store.UpgradeEventStepStarted, step, 0, 0, 0, 0)
			send(store.UpgradeEventStepFinished, step, time.Duration(step)*time.Second, 0, 0, 0)
		}
		send(store.UpgradeEventStepStarted, 5, 0, 0, 0, 0)
		send(store.UpgradeEventStepProgress, 5, 179*time.Second, 12000, 20616, 0)
		send(store.UpgradeEventStepProgress, 5, 182*time.Second, 13000, 20616, 0)
		send(store.UpgradeEventStepProgress, 5, 185*time.Second, 13902, 20616, 0)
	case upgradeProgressStateDone:
		for step := 1; step <= 7; step++ {
			send(store.UpgradeEventStepStarted, step, 0, 0, 0, 0)
			send(store.UpgradeEventStepFinished, step, time.Duration(step)*time.Second, 0, 0, 0)
		}
		report := finish(1, 2, 3, 4, 5, 6, 7)
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: report, Outcome: upgradeprogress.OutcomeDone})
	case upgradeProgressStateStopped, upgradeProgressStateFailed:
		for step := 1; step <= 5; step++ {
			send(store.UpgradeEventStepStarted, step, 0, 0, 0, 0)
			send(store.UpgradeEventStepFinished, step, time.Duration(step)*time.Second, 0, 0, 0)
		}
		send(store.UpgradeEventStepStarted, 6, 0, 0, 0, 0)
		send(store.UpgradeEventStepProgress, 6, 41*time.Second, 0, 0, 13107200)
		outcome := upgradeprogress.OutcomeStoppedByUser
		if capture.State == upgradeProgressStateFailed {
			outcome = upgradeprogress.OutcomeFailedStep
		}
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: finish(1, 2, 3, 4, 5), Outcome: outcome})
	case upgradeProgressStateRefused:
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: store.UpgradeReport{From: plan.From, To: plan.To}, Outcome: upgradeprogress.OutcomeRefusedLowDisk})
	case upgradeProgressStateFailedEarly:
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: finish(), Outcome: upgradeprogress.OutcomeFailedStep, Err: errors.New("could not open the database")})
	case upgradeProgressStateStoppedEarly:
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: finish(), Outcome: upgradeprogress.OutcomeStoppedByUser, Err: context.Canceled})
	case upgradeProgressStateBetween:
		for step := 1; step <= 5; step++ {
			send(store.UpgradeEventStepStarted, step, 0, 0, 0, 0)
			send(store.UpgradeEventStepFinished, step, time.Duration(step)*time.Second, 0, 0, 0)
		}
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: finish(1, 2, 3, 4, 5), Outcome: upgradeprogress.OutcomeStoppedByUser, Err: context.Canceled})
	case upgradeProgressStateFailedBetween:
		send(store.UpgradeEventStepStarted, 1, 0, 0, 0, 0)
		send(store.UpgradeEventStepFinished, 1, time.Second, 0, 0, 0)
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: finish(1), Outcome: upgradeprogress.OutcomeFailedStep, Err: errors.New("failed before the next step")})
	case upgradeProgressStateFailedAfter:
		for step := 1; step <= 7; step++ {
			send(store.UpgradeEventStepStarted, step, 0, 0, 0, 0)
			send(store.UpgradeEventStepFinished, step, time.Duration(step)*time.Second, 0, 0, 0)
		}
		err := errors.New("store: upgrade /synthetic/store.db: apply the opaque identifier data migration: database is locked; every schema step committed; run `peasant migrate --schema-only` again")
		model, _ = model.Update(upgradeprogress.FinalMsg{Report: finish(1, 2, 3, 4, 5, 6, 7), Outcome: upgradeprogress.OutcomeFailedStep, Err: err})
	}
	model.SetSize(capture.Width, capture.Height)
	view := model.View()
	if lipgloss.Height(view) > capture.Height || lipgloss.Width(view) > capture.Width {
		return "", fmt.Errorf("upgrade progress overflows capture %q", capture.Name)
	}
	canvas := kit.NewPanel(captureThemeValue(capture.Theme))
	canvas.SetSize(capture.Width, capture.Height)
	canvas.Rendered(view)
	return canvas.View(), nil
}

func composeUpgradeProgressSheet(
	sheet sheetFixture,
	states []upgradeProgressStateFixture,
	cases []upgradeProgressCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(states)*2)
	meta := make([]sheetRow, 0, len(states)*2)
	for _, state := range states {
		themes := []captureTheme{captureThemeDark}
		if state.Key.requiresBothThemes() {
			themes = append(themes, captureThemeLight)
		}
		for _, name := range themes {
			left, err := upgradeProgressCaptureFor(cases, captures, state.Key, name, 80, 24)
			if err != nil {
				return "", nil, err
			}
			right, err := upgradeProgressCaptureFor(cases, captures, state.Key, name, 120, 40)
			if err != nil {
				return "", nil, err
			}
			row := joinCapturePair(left, right)
			rows = append(rows, row)
			meta = append(meta, sheetRow{
				label: fmt.Sprintf("upgrade progress state %q (%s)", state.Key, name),
				lines: strings.Count(row, "\n") + 1,
			})
		}
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

func upgradeProgressCaptureFor(
	cases []upgradeProgressCaptureFixture,
	captures map[string]terminalCapture,
	state upgradeProgressState,
	name captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.State == state &&
			capture.Theme == name &&
			capture.Width == width &&
			capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose upgrade progress sheet: no capture for %s/%s/%dx%d", state, name, width, height)
}

func composeDiscoveryProgressSheet(
	sheet sheetFixture,
	states []discoveryProgressStateFixture,
	cases []discoveryProgressCaptureFixture,
	captures map[string]terminalCapture,
) (string, []sheetRow, error) {
	rows := make([]string, 0, len(states)*2)
	meta := make([]sheetRow, 0, len(states)*2)
	for _, state := range states {
		for _, name := range []captureTheme{captureThemeDark, captureThemeLight} {
			left, err := discoveryProgressCaptureFor(cases, captures, state.Key, name, 80, 24)
			if err != nil {
				return "", nil, err
			}
			right, err := discoveryProgressCaptureFor(cases, captures, state.Key, name, 120, 40)
			if err != nil {
				return "", nil, err
			}
			row := joinCapturePair(left, right)
			rows = append(rows, row)
			meta = append(meta, sheetRow{
				label: fmt.Sprintf("discovery progress state %q (%s)", state.Key, name),
				lines: strings.Count(row, "\n") + 1,
			})
		}
	}
	return renderContactSheet(sheet.Title, rows), meta, nil
}

func discoveryProgressCaptureFor(
	cases []discoveryProgressCaptureFixture,
	captures map[string]terminalCapture,
	state discoveryProgressState,
	name captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.State == state &&
			capture.Theme == name &&
			capture.Width == width &&
			capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose discovery progress sheet: no capture for %s/%s/%dx%d", state, name, width, height)
}

func pullProgressCaptureFor(
	cases []pullProgressCaptureFixture,
	captures map[string]terminalCapture,
	state pullProgressState,
	captureTheme captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.State == state && capture.Theme == captureTheme && capture.Width == width && capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose pull progress sheet: no capture for %s/%s/%dx%d", state, captureTheme, width, height)
}

func pushCaptureFor(
	cases []pushCaptureFixture,
	captures map[string]terminalCapture,
	state pushState,
	captureTheme captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.State == state && capture.Theme == captureTheme && capture.Width == width && capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose push sheet: no capture for %s/%s/%dx%d", state, captureTheme, width, height)
}

func guidedCaptureFor(
	cases []guidedCaptureFixture,
	captures map[string]terminalCapture,
	section guidedSection,
	captureTheme captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.Section == section && capture.Theme == captureTheme && capture.Width == width && capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose guided sheet: no capture for %s/%s/%dx%d", section, captureTheme, width, height)
}

func selectionCaptureFor(
	cases []selectionCaptureFixture,
	captures map[string]terminalCapture,
	state selectionState,
	captureTheme captureTheme,
	width, height int,
) (terminalCapture, error) {
	for _, capture := range cases {
		if capture.State == state && capture.Theme == captureTheme && capture.Width == width && capture.Height == height {
			return captures[capture.Name], nil
		}
	}
	return terminalCapture{}, fmt.Errorf("compose selection sheet: no capture for %s/%s/%dx%d", state, captureTheme, width, height)
}

func joinCapturePair(left, right terminalCapture) string {
	labelStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#bdb7aa")).Bold(true)
	leftBlock := labelStyle.Render(left.name) + "\n" + left.view
	rightBlock := labelStyle.Render(right.name) + "\n" + right.view
	return lipgloss.JoinHorizontal(lipgloss.Top, leftBlock, strings.Repeat(" ", 4), rightBlock)
}

func renderContactSheet(title string, rows []string) string {
	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#f8f5ed")).Bold(true)
	return titleStyle.Render(title) + "\n\n" + strings.Join(rows, "\n\n")
}

func sendProgramMessage(program kickstart.Program, message tea.Msg) kickstart.Program {
	next, command := program.Update(message)
	return drainProgram(next, command)
}

func drainProgram(program kickstart.Program, command tea.Cmd) kickstart.Program {
	commands := []tea.Cmd{command}
	for len(commands) > 0 {
		command = commands[0]
		commands = commands[1:]
		for _, message := range collectMessages(command) {
			var follow tea.Cmd
			program, follow = program.Update(message)
			if follow != nil {
				commands = append(commands, follow)
			}
		}
	}
	return program
}

func collectMessages(command tea.Cmd) []tea.Msg {
	if command == nil {
		return nil
	}
	message := command()
	if batch, ok := message.(tea.BatchMsg); ok {
		var messages []tea.Msg
		for _, child := range batch {
			messages = append(messages, collectMessages(child)...)
		}
		return messages
	}
	if message == nil {
		return nil
	}
	return []tea.Msg{message}
}

// captureSubagentRelation folds the fixture's discovered subagent entries into
// the relation the picker consumes. Nothing here becomes a listed row.
func captureSubagentRelation(selection selectionFixture) kickstart.SubagentRelation {
	relation := make(kickstart.SubagentRelation, len(selection.SubagentDiscovery))
	for _, entry := range selection.SubagentDiscovery {
		relation[entry.SessionID] = entry.SubagentIDs
	}
	return relation
}
