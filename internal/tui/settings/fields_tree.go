package settings

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// treeField is the tri-state selection tree field. It wraps the kit.Tree (the
// one asynchronous field-data component), derives a [TreeSelection] from the
// live node forest after every edit, and writes it back through its accessor.
// A Conflict node blocks Validate (and therefore Commit) fail-closed; it is
// never persisted.
//
// A [WithFacet] option adds a side gutter that groups the forest by one Meta
// key and narrows the rendered rows to the chosen value. The gutter is a VIEW:
// the field keeps the whole loaded forest and always derives the selection from
// it, so filtering the rows never drops a selection made under another value.
type treeField struct {
	baseField
	th      theme.Theme
	acc     Accessor[TreeSelection]
	src     kit.TreeSource
	tree    kit.Tree
	focused bool
	width   int
	height  int
	// searchRows reserves the field-local search bar above the tree. Normal
	// regions always render one; a one-row emergency region gives that sole row
	// to the tree so the field still exposes a selectable surface.
	searchRows int
	mounted    bool
	// forestReady is true only after the mounted Tree accepts a successful load
	// result. Loading, stale, foreign, and failed messages must never turn the
	// current forest into a persisted selection.
	forestReady bool

	// facetKey is the Meta key the side gutter groups by (empty: no facet).
	facetKey string
	// facetLabel titles the gutter.
	facetLabel string
	// facetDisplay renders one facet value for the gutter; nil shows the raw
	// value.
	facetDisplay func(value string) string
	// facetState indexes the gutter's cycle: 0 shows every value, 1..n narrows
	// to that value, and the last state hides the gutter (and its filter).
	facetState int

	// previewSource is the seam the body shown beside the tree is loaded
	// through: a structured kit.BodySource for a body with shape a string
	// would flatten (a session transcript's role-tagged turns). split is the
	// two-pane surface hosting the tree and that body.
	previewSource kit.BodySource
	// previewBody builds the layout function the pane renders that body with. It
	// is a factory over the theme rather than a ready-made renderer because a
	// field only learns its theme at mount.
	previewBody  func(theme.Theme) kit.BodyRenderer
	split        kit.PreviewSplit
	previewRatio float64

	// restoreSelection enables the kickstart selection editor's one-time saved
	// baseline application. Other generic Tree users keep the source-provided
	// states they already own.
	restoreSelection bool
	// initializeSelection marks the saved baseline as tracked and applies the
	// working draft whenever a fresh forest loads.
	initializeSelection bool
	// selectAllHelp labels the select-all cycle key. It is a single static
	// label - the cycle's three targets (select all / unselect all / reset to
	// previous selection) are explained in the help overlay, not swapped in and
	// out of the footer. The key and action ID remain canonical.
	selectAllHelp string
	// compactFooter trims this field's step footer to the primary navigation keys
	// (help, next, prev) and relabels the advance key so a first-time user can see
	// how to progress. The full key set stays reachable through help.
	compactFooter bool
	// collapseSessionlessRoots folds a freshly-loaded project root to the project
	// line when none of its sessions are already imported or tracked, so a first
	// run reads as a short list of projects rather than every session expanded.
	collapseSessionlessRoots bool

	// full is the whole forest the source last loaded; view is the (possibly
	// narrowed) forest the tree currently renders, sharing full's leaf pointers.
	full []*kit.TreeNode
	view []*kit.TreeNode

	// baselineApplied records the first successful selected-mode source load when
	// selection initialization is enabled. Draft initialization uses Working as
	// the current checkbox state; restoration-only callers use Baseline on the
	// first load and Working thereafter, so refresh cannot overwrite edits already
	// made on screen. Legacy mode all waits for its conversion boundary and does
	// not set this flag.
	baselineApplied bool
	// selectionActioned distinguishes a user selection mutation from the
	// conversion value prepared in Draft.Working before this field mounted. The
	// prepared value remains commit-ready without making load-only convergence
	// look like a transcript edit.
	selectionActioned bool
	unmatched         UnmatchedBaseline
	reconcileErr      error
}

// TreeOption configures a tree field at construction.
type TreeOption func(*treeField)

// WithFacet groups the tree by the values of one Meta key and renders them as a
// side gutter with per-value counts, narrowing the visible rows to the chosen
// value. It is generic: label titles the gutter and metaKey names the Meta a
// [kit.TreeSource] attached (e.g. [MetaHarness]). The gutter is shown by
// default; the filter key cycles it through "every value", each value in turn,
// and hidden.
func WithFacet(metaKey, label string) TreeOption {
	return func(f *treeField) {
		f.facetKey = metaKey
		f.facetLabel = label
	}
}

// WithFacetDisplay renders each facet value for the gutter, so a raw Meta value
// (a harness slug) can read as its display name. A nil function, or no option
// at all, shows the raw value.
func WithFacetDisplay(display func(value string) string) TreeOption {
	return func(f *treeField) { f.facetDisplay = display }
}

// WithPreviewBodySource shows the body of the highlighted row beside the
// tree, loaded on demand from src, which is asked for a kit.PreviewBody that
// lays ITSELF out at the pane's current width on every draw - the kickstart
// selection tree previews a whole session transcript through it, since a
// sequence of role-tagged turns is not a flat string. The load is
// asynchronous (navigation is never blocked), a stale result for a since-de-
// highlighted row is dropped, and a failed read renders an actionable
// in-pane message rather than a panic - all owned by the kit preview split
// this option mounts.
func WithPreviewBodySource(src kit.BodySource) TreeOption {
	return func(f *treeField) { f.previewSource = src }
}

// WithPreviewBody lays the preview body out with a renderer built from the
// mounted theme, instead of the pane's default word wrap. build is called once
// at mount, so a caller whose renderer needs the palette (rendering markdown in
// the app's colors) gets it without the field having to carry a theme before it
// has one.
func WithPreviewBody(build func(theme.Theme) kit.BodyRenderer) TreeOption {
	return func(f *treeField) { f.previewBody = build }
}

// WithSelectionRestoration applies the saved selected-mode configuration after
// the first successful source load and before deriving the working value. For a
// field without WithDraftSelectionState, the first load uses Draft.Baseline and
// later loads use Draft.Working. It is opt-in because generic Tree sources may
// own meaningful initial node states; kickstart uses it for its selection editor.
func WithSelectionRestoration() TreeOption {
	return func(f *treeField) { f.restoreSelection = true }
}

// WithSelectAllHelp gives this tree a scope-specific static label for the
// canonical select-all cycle key. It changes no key binding.
func WithSelectAllHelp(label string) TreeOption {
	return func(f *treeField) { f.selectAllHelp = label }
}

// WithCompactFooter trims this field's step footer to the primary navigation
// keys - help, next, and (when it exists) previous - and relabels the advance
// key so first-time users see how to move on without opening help. The rest of
// the tree's keys stay dispatchable and remain listed in the help overlay.
func WithCompactFooter() TreeOption {
	return func(f *treeField) { f.compactFooter = true }
}

// WithCollapseSessionlessRoots folds a freshly-loaded project root down to the
// project line when it has no already-imported or tracked sessions, so a first
// run opens as a short list of projects instead of every session expanded. A
// root that does carry imported or tracked work keeps the default expansion.
func WithCollapseSessionlessRoots() TreeOption {
	return func(f *treeField) { f.collapseSessionlessRoots = true }
}

// WithPreviewRatio sets the fraction of the tree/preview region assigned to the
// tree pane. PreviewSplit clamps the value to its safe range.
func WithPreviewRatio(ratio float64) TreeOption {
	return func(f *treeField) { f.previewRatio = ratio }
}

// WithDraftSelectionState makes the Draft baseline the saved tracked source and
// the Draft working value the current checkbox source on every fresh load. It is
// opt-in so a generic Tree can still load authoritative source states.
func WithDraftSelectionState() TreeOption {
	return func(f *treeField) { f.initializeSelection = true }
}

// Tree builds the selection-tree field bound to acc, loading its forest from
// src (a kit.TreeSource - in tests, scannerfix.FixtureTreeSource).
func Tree(key, label string, acc Accessor[TreeSelection], src kit.TreeSource, opts ...TreeOption) Field {
	f := &treeField{baseField: baseField{key: key, label: label}, acc: acc, src: src}
	for _, opt := range opts {
		opt(f)
	}
	return f
}

func (f *treeField) Kind() FieldKind { return KindTree }

func (f *treeField) mount(t theme.Theme) {
	f.th = t
	f.tree = kit.NewTree(t, f.src)
	// The split drives the SAME tree by pointer, so the field, the facet, and
	// the preview never work on diverging copies of the forest.
	if f.previewSource != nil {
		f.split = kit.NewPreviewSplitWithBodies(t, kit.NewTreeLeftPane(&f.tree), f.previewSource)
		if f.previewRatio > 0 {
			f.split = f.split.WithRatio(f.previewRatio)
		}
	}
	f.mounted = true
}

// hasPreview reports whether a preview pane is mounted beside the tree.
func (f *treeField) hasPreview() bool { return f.previewSource != nil }

// initCmd starts the tree's scan and spinner. It is batched into Flow.Init.
func (f *treeField) initCmd() tea.Cmd {
	if !f.mounted {
		return nil
	}
	f.forestReady = false
	var loadCmd tea.Cmd
	f.tree, loadCmd = f.tree.Load()
	return tea.Batch(loadCmd, f.tree.Init())
}

func (f *treeField) focus() tea.Cmd { f.focused = true; return f.tree.Focus() }
func (f *treeField) blur()          { f.focused = false; f.tree.Blur() }

func (f *treeField) setSize(w, h int) {
	f.width, f.height = w, h
	f.searchRows = treeSearchRows(h)
	f.applySize()
}

// applySize hands the tree the region left after the facet gutter. It is called
// on every render because the gutter's width depends on the loaded forest,
// which arrives after the first size.
func (f *treeField) applySize() {
	inner := f.width - f.gutterWidth()
	height := f.contentHeight()
	if f.hasPreview() {
		// The split owns the divide between the tree and the preview body, and
		// sizes the tree itself.
		f.split.SetSize(inner, height)
		return
	}
	f.tree.SetSize(inner, height)
}

func treeSearchRows(height int) int {
	if height > 1 {
		return 1
	}
	return 0
}

func (f *treeField) contentHeight() int {
	height := f.height - f.searchRows
	if height < 1 {
		return 1
	}
	return height
}

// availableActions reports what the field dispatches right now, plus the filter
// key when a facet is configured, so the footer and help overlay advertise
// exactly that.
//
// With a preview mounted the answer comes from the split, and it CHANGES with
// pane focus: the tree's navigate/expand/select set while the tree is active,
// the viewport's scroll set while the preview is. The split's own tab/shift+tab
// toggle is deliberately excluded - the flow owns those keys for stepping
// between fields, and a split is one field.
func (f *treeField) availableActions() []keymap.ActionID {
	var actions []keymap.ActionID
	if f.hasPreview() {
		actions = f.split.PaneActions()
	} else {
		actions = f.tree.AvailableActions()
	}
	if f.facetAvailable() {
		actions = append(actions, keymap.ActionFilter)
	}
	return actions
}

func (f *treeField) actionKeymap() keymap.Keymap {
	km := keymap.Default()
	if f.selectAllHelp != "" {
		if binding, ok := km[keymap.ActionSelectAll]; ok {
			help := binding.Help()
			binding.SetHelp(help.Key, f.selectAllHelp)
			km[keymap.ActionSelectAll] = binding
		}
	}
	if f.compactFooter {
		if binding, ok := km[keymap.ActionNextField]; ok {
			help := binding.Help()
			binding.SetHelp(help.Key, treeAdvanceHelp)
			km[keymap.ActionNextField] = binding
		}
	}
	return km
}

// treeAdvanceHelp is the compact-footer label for the advance key, chosen so a
// first-time user reads it as "move on to the next step" rather than the generic
// "next field".
const treeAdvanceHelp = "next step"

// primaryFooterActions reports the small set of keys a compact-footer tree wants
// the step footer to show; the flow intersects it with what is dispatchable, and
// the help overlay still lists the full set. A tree without the compact footer
// returns nil, leaving the flow to footer its complete action set.
func (f *treeField) primaryFooterActions() []keymap.ActionID {
	if !f.compactFooter {
		return nil
	}
	// While the filter is being typed, or the preview pane holds focus, the
	// relevant keys are that mode's own (apply/clear the filter, scroll the
	// preview). Pruning to the step-navigation keys there would hide them, so the
	// compact footer applies only to ordinary tree navigation.
	if f.tree.FilterState().Editing() {
		return nil
	}
	if f.hasPreview() && f.split.ActivePane() != kit.PaneLeft {
		return nil
	}
	return []keymap.ActionID{keymap.ActionNextField, keymap.ActionPrevField, keymap.ActionSelectAll, keymap.ActionHelp}
}

// facetAvailable keeps facet dispatch and its advertised key in lockstep. A
// facet has no effect before a successful non-empty load, while search text is
// being edited, or while the preview pane owns input.
func (f *treeField) facetAvailable() bool {
	if f.facetKey == "" || !f.forestReady || len(f.facetValues()) == 0 || f.tree.FilterState().Editing() {
		return false
	}
	return !f.hasPreview() || f.split.ActivePane() == kit.PaneLeft
}

// capturesPrintableInput is the Flow field-input contract: while the tree pane
// is editing its global query, printable q, b, ?, and similar characters are text
// before they are global shortcuts. Preview focus remains non-textual.
func (f *treeField) capturesPrintableInput() bool {
	if !f.focused || !f.tree.FilterState().Editing() {
		return false
	}
	return !f.hasPreview() || f.split.ActivePane() == kit.PaneLeft
}

func (f *treeField) sync(d *Draft) {}

// handle accepts focused key input and delegates non-key messages through the
// same owner-checking async capability. Presentations can route non-key work
// directly through asyncField; callers using the general Field seam remain
// isolated because foreign work is rejected before component update.
func (f *treeField) handle(d *Draft, msg tea.Msg) tea.Cmd {
	if _, ok := msg.(tea.KeyPressMsg); ok {
		return f.handleMessage(d, msg, true)
	}
	return f.handleAsync(d, msg)
}

// handleAsync accepts only result/tick messages owned by this field's Tree or
// PreviewSplit. A foreign owner is rejected before either component sees it,
// and Draft changes are derived only when this Tree accepts its own load result.
func (f *treeField) handleAsync(d *Draft, msg tea.Msg) tea.Cmd {
	owned := f.tree.OwnsAsync(msg)
	if f.hasPreview() {
		owned = f.split.OwnsAsync(msg)
	}
	if !owned {
		return nil
	}
	return f.handleMessage(d, msg, false)
}

var _ asyncField = (*treeField)(nil)

// handleMessage advances the owned component. When allowFacet is true it also
// handles the synchronous harness-view key before ordinary Tree dispatch.
func (f *treeField) handleMessage(d *Draft, msg tea.Msg, allowFacet bool) tea.Cmd {
	var cmd tea.Cmd
	wasLoading := f.tree.Loading()
	treeOwned := f.tree.OwnsAsync(msg)
	intent := f.captureSelectionIntent(msg)
	var before selectableState
	// select-all is a whole-forest action: it can touch every project in one
	// press, so a single node anywhere in a heterogeneous real forest that
	// fails the STRICT per-node identity checks inside
	// snapshotSelectableState (e.g. a session whose harness is not on the
	// known-harness allowlist) would otherwise revert the entire action,
	// including sibling projects that were perfectly fine. isExactProjectFirstForest
	// only gates on harness-nonempty + a resolvable clone path, which is not
	// as strict as the snapshot it gates, so this mismatch is real, not
	// theoretical. Route select-all through the same robust, tolerant
	// full-derive path used for non-exact forests instead of the strict
	// incremental snapshot/reconcile-with-revert-on-error path.
	exactAction := (f.restoreSelection || f.initializeSelection) && f.baselineApplied && intent.action != keymap.ActionUnknown && intent.action != keymap.ActionSelectAll && isExactProjectFirstForest(f.tree.Roots())
	if exactAction {
		var err error
		before, err = f.snapshotSelectableState(intent)
		if err != nil {
			f.reconcileErr = f.actionableReconcileError(intent, err)
			return nil
		}
	}
	facetHandled := allowFacet && f.handleFacetKey(msg)
	if !facetHandled {
		if f.hasPreview() {
			// The split routes the message to the tree it holds by pointer, then
			// loads the body of whatever row the cursor ends on.
			f.split, cmd = f.split.Update(msg)
		} else {
			f.tree, cmd = f.tree.Update(msg)
		}
	} else if f.hasPreview() {
		// A facet can move the cursor onto a different row without routing through
		// PreviewSplit.Update, so explicitly refresh the body it now names.
		cmd = f.split.Load()
	}
	acceptedTreeLoad := treeOwned && wasLoading && !f.tree.Loading()
	if acceptedTreeLoad {
		if f.tree.Err() == nil {
			f.captureForest(d)
			f.forestReady = true
		} else {
			f.forestReady = false
		}
	}

	// A spinner tick, an in-flight load, or a failed load must not replace the
	// draft with an empty derived selection. Restoration waits for the first
	// successful result.
	if f.tree.Loading() || f.tree.Err() != nil {
		return cmd
	}

	restoreState := f.restoreSelection || (f.initializeSelection && isExactProjectFirstForest(f.selectionRoots()))
	loadSucceeded := acceptedTreeLoad && f.tree.Err() == nil
	if restoreState && loadSucceeded {
		selection := d.Working().Selection
		firstSuccessfulLoad := !f.baselineApplied
		if f.restoreSelection && !f.initializeSelection && firstSuccessfulLoad {
			selection = d.Baseline().Selection
		}
		if selection.Mode != config.SelectionModeSelected {
			// Legacy mode all is converted by the kickstart conversion boundary.
			// Until then, keep it intact and never compile it as a selected-mode
			// matcher merely because a tree finished loading.
			return cmd
		} else {
			f.unmatched = PrepopulateSelection(f.selectionRoots(), selection)
			// A saved selected-mode value that still carries the display-only
			// unknown-branch placeholder is normalized at load, so the value a
			// save persists is placeholder-free even when the user edits no
			// selection row before committing.
			if sanitized, placeholdersResolved := sanitizeTreeSelectionPlaceholders(
				TreeSelection{Mode: selection.Mode, Harnesses: selection.Harnesses, Known: selection.KnownProjects}, f.selectionRoots(),
			); placeholdersResolved {
				f.setWorkingSelection(d, sanitized, false)
			}
			if firstSuccessfulLoad {
				f.baselineApplied = true
			}
			f.reconcileErr = nil
		}
		return cmd
	}
	if restoreState && !f.baselineApplied {
		if d.Working().Selection.Mode == config.SelectionModeAll && intent.action != keymap.ActionUnknown {
			// The config screen can still open a legacy all-mode draft directly.
			// Its first real tree action converts the currently available physical
			// forest to an exact selected baseline before later touched-scope edits.
			f.applySelectionIntent(intent)
			f.writeCheckedSelection(d, true, UnmatchedBaseline{})
			derived := f.acc.Get(d.Working())
			f.unmatched = PrepopulateSelection(f.selectionRoots(), derived.ToSelectionConfig(d.Working().Selection.AutoIngestNewBranches))
			f.baselineApplied = true
			f.reconcileErr = nil
		}
		return cmd
	}
	if restoreState && isExactProjectFirstForest(f.selectionRoots()) && intent.action == keymap.ActionUnknown {
		// Draft.Working is authoritative for the kickstart selection editor.
		// Navigation, preview, facet, spinner, and expansion messages change only
		// the view and must never round-trip the complete forest into the draft.
		return cmd
	}
	if exactAction {
		after, err := f.snapshotSelectableState(intent)
		if err != nil {
			f.restoreSelectableState(before)
			f.reconcileErr = f.actionableReconcileError(intent, err)
			return cmd
		}
		scopes, err := changedSelectionScopes(intent, before, after, f.selectionRoots())
		if err != nil {
			f.restoreSelectableState(before)
			f.reconcileErr = f.actionableReconcileError(intent, err)
			return cmd
		}
		// A saved selection can still carry the display-only unknown-branch
		// placeholder from an earlier version. Resolve it into explicit session
		// scopes before the touched scopes are applied, so an edit anywhere in
		// the tree cannot carry the placeholder into the value a save persists.
		current := f.acc.Get(d.Working())
		sanitized, placeholdersResolved := sanitizeTreeSelectionPlaceholders(current, f.selectionRoots())
		if placeholdersResolved {
			current = sanitized
		}
		if len(scopes) == 0 {
			if placeholdersResolved {
				f.setWorkingSelection(d, current, true)
			}
			return cmd
		}
		next, changed, err := reconcileListedSelection(f.selectionRoots(), current, f.unmatched, scopes, d.Working().Selection.AutoIngestNewBranches)
		if err != nil {
			f.restoreSelectableState(before)
			f.reconcileErr = f.actionableReconcileError(intent, err)
			return cmd
		}
		if changed || placeholdersResolved {
			f.setWorkingSelection(d, next, true)
		}
		// Reapply the canonical matcher after the reducer succeeds. This updates
		// the private branch/session provenance markers from the value that would
		// actually be saved, never from a merely recognized key action.
		f.unmatched = PrepopulateSelection(f.selectionRoots(), next.ToSelectionConfig(d.Working().Selection.AutoIngestNewBranches))
		f.reconcileErr = nil
		return cmd
	}
	f.applySelectionIntent(intent)
	// The selection is re-derived after a facet change too, so what a commit
	// would persist is always read from the whole forest - never left behind at
	// whatever the last narrowed view happened to hold.
	if restoreState {
		f.writeCheckedSelection(d, intent.action != keymap.ActionUnknown, f.unmatched)
	} else if f.forestReady && len(f.full) > 0 && (allowFacet || acceptedTreeLoad) && !(acceptedTreeLoad && f.initializeSelection) {
		f.writeCheckedSelection(d, intent.action != keymap.ActionUnknown, UnmatchedBaseline{})
	}
	return cmd
}

type selectableNodeKey struct {
	projectIdentity string
	harness         string
	clonePath       string
	branch          string
	sessionID       string
}

type selectableNodeState struct {
	node                   *kit.TreeNode
	state                  kit.TriState
	explicitBranchValue    string
	explicitBranchPresent  bool
	explicitSessionValue   string
	explicitSessionPresent bool
}

type selectableState map[selectableNodeKey]selectableNodeState

// snapshotSelectableState captures only the semantic subtree the recognized
// action can mutate. Display labels, cursor state, expansion, and facet state
// are deliberately outside this transient rollback snapshot.
func (f *treeField) snapshotSelectableState(intent treeSelectionIntent) (selectableState, error) {
	state := selectableState{}
	roots := f.tree.Roots()
	switch intent.action {
	case keymap.ActionToggle:
		if intent.scope == nil {
			return nil, fmt.Errorf("toggle has no current tree node")
		}
		root := rootContaining(roots, intent.scope)
		if root == nil {
			return nil, fmt.Errorf("toggle node %q is not contained by a visible project root", intent.scope.ID)
		}
		branch := branchContaining(root, intent.scope)
		if intent.scope == root {
			return snapshotProjectState(state, root)
		}
		if directProjectSession(root, intent.scope) {
			// A flattened project's direct child is a session row: it has no
			// branch ancestor and its semantic branch is empty.
			return snapshotSessionState(state, root, nil, intent.scope)
		}
		if branch == nil {
			return nil, fmt.Errorf("toggle node %q has no branch ancestor", intent.scope.ID)
		}
		if intent.scope == branch {
			return snapshotBranchState(state, root, branch)
		}
		return snapshotSessionState(state, root, branch, intent.scope)
	case keymap.ActionSelectUnderProject:
		if intent.scope == nil {
			return nil, fmt.Errorf("select-under-project has no visible project root")
		}
		return snapshotProjectState(state, intent.scope)
	case keymap.ActionSelectAll:
		if len(roots) == 0 {
			return nil, fmt.Errorf("select-all has no visible project roots")
		}
		for _, root := range roots {
			if _, err := snapshotProjectState(state, root); err != nil {
				return nil, err
			}
		}
		return state, nil
	default:
		return nil, fmt.Errorf("action %q is not a selectable tree action", intent.action)
	}
}

func snapshotProjectState(state selectableState, root *kit.TreeNode) (selectableState, error) {
	if _, err := exactProjectRootIdentity(root); err != nil {
		return nil, err
	}
	if len(root.Children) == 0 {
		return nil, fmt.Errorf("project node %q has no exact branch or session descendants", root.ID)
	}
	for _, child := range root.Children {
		if harnessOf(child) != "" {
			// A flattened project's direct session child.
			if err := snapshotSessionTree(state, root, nil, "", child); err != nil {
				return nil, err
			}
			continue
		}
		if _, err := snapshotBranchState(state, root, child); err != nil {
			return nil, err
		}
	}
	return state, nil
}

func snapshotBranchState(state selectableState, root, branch *kit.TreeNode) (selectableState, error) {
	if _, err := exactProjectRootIdentity(root); err != nil {
		return nil, err
	}
	branchName, err := exactBranchName(branch)
	if err != nil {
		return nil, err
	}
	if len(branch.Children) == 0 {
		return nil, fmt.Errorf("branch node %q has no exact session descendants", branch.ID)
	}
	for _, session := range branch.Children {
		if err := snapshotSessionTree(state, root, branch, branchName, session); err != nil {
			return nil, err
		}
	}
	return state, nil
}

func snapshotSessionState(state selectableState, root, branch, session *kit.TreeNode) (selectableState, error) {
	if _, err := exactProjectRootIdentity(root); err != nil {
		return nil, err
	}
	branchName := ""
	if branch != nil {
		name, err := exactBranchName(branch)
		if err != nil {
			return nil, err
		}
		branchName = name
	}
	if err := snapshotSessionTree(state, root, branch, branchName, session); err != nil {
		return nil, err
	}
	return state, nil
}

func snapshotSessionTree(state selectableState, root, branchNode *kit.TreeNode, branch string, session *kit.TreeNode) error {
	identity, harness, clonePath, err := exactSessionNodeIdentity(root, session)
	if err != nil {
		return err
	}
	if err := addSelectableState(state, selectableNodeKey{projectIdentity: identity, harness: harness, clonePath: clonePath}, root); err != nil {
		return err
	}
	if branchNode != nil {
		if err := addSelectableState(state, selectableNodeKey{projectIdentity: identity, harness: harness, clonePath: clonePath, branch: branch}, branchNode); err != nil {
			return err
		}
	}
	if err := snapshotOneSession(state, identity, harness, clonePath, branch, session); err != nil {
		return err
	}
	for _, child := range session.Children {
		if err := snapshotSessionTree(state, root, branchNode, branch, child); err != nil {
			return err
		}
	}
	return nil
}

func snapshotOneSession(state selectableState, identity, harness, clonePath, branch string, session *kit.TreeNode) error {
	if sessionHarness := harnessOf(session); sessionHarness == "" || sessionHarness != harness {
		return fmt.Errorf("session %q carries harness %q, want project harness %q", session.ID, sessionHarness, harness)
	}
	if sessionIdentity := metaOf(session, MetaProjectIdentity); sessionIdentity != "" && sessionIdentity != identity {
		return fmt.Errorf("session %q carries project identity %q, want %q", session.ID, sessionIdentity, identity)
	}
	if sessionPath := metaOf(session, MetaClonePath); sessionPath != "" && sessionPath != clonePath {
		return fmt.Errorf("session %q carries clone path %q, want %q", session.ID, sessionPath, clonePath)
	}
	if session.ID == "" || strings.TrimSpace(session.ID) != session.ID {
		return fmt.Errorf("session node %q has no normalized session identity", session.ID)
	}
	return addSelectableState(state, selectableNodeKey{
		projectIdentity: identity,
		harness:         harness,
		clonePath:       clonePath,
		branch:          branch,
		sessionID:       session.ID,
	}, session)
}

func addSelectableState(state selectableState, key selectableNodeKey, node *kit.TreeNode) error {
	if prior, duplicate := state[key]; duplicate && prior.node != node {
		return fmt.Errorf("duplicate selectable identity %+v is carried by nodes %q and %q", key, prior.node.ID, node.ID)
	}
	branchValue, branchPresent := markerValue(node, metaExplicitBranchSelection)
	sessionValue, sessionPresent := markerValue(node, metaExplicitSessionSelection)
	state[key] = selectableNodeState{
		node:                   node,
		state:                  node.State,
		explicitBranchValue:    branchValue,
		explicitBranchPresent:  branchPresent,
		explicitSessionValue:   sessionValue,
		explicitSessionPresent: sessionPresent,
	}
	return nil
}

func markerValue(node *kit.TreeNode, key string) (string, bool) {
	if node.Meta == nil {
		return "", false
	}
	value, present := node.Meta[key]
	return value, present
}

func exactProjectRootIdentity(root *kit.TreeNode) (string, error) {
	identity := metaOf(root, MetaProjectIdentity)
	switch {
	case identity == "":
		return "", fmt.Errorf("project node %q has no stable project identity", root.ID)
	case root.ID != identity:
		return "", fmt.Errorf("project node ID %q does not match identity %q", root.ID, identity)
	}
	return identity, nil
}

func exactSessionNodeIdentity(root, session *kit.TreeNode) (string, string, string, error) {
	identity, err := exactProjectRootIdentity(root)
	if err != nil {
		return "", "", "", err
	}
	harness := harnessOf(session)
	if harness == "" || !ingest.Harness(harness).IsKnown() {
		return "", "", "", fmt.Errorf("session %q under project %q carries unknown harness %q", session.ID, identity, harness)
	}
	if sessionIdentity := metaOf(session, MetaProjectIdentity); sessionIdentity != "" && sessionIdentity != identity {
		return "", "", "", fmt.Errorf("session %q carries project identity %q, want %q", session.ID, sessionIdentity, identity)
	}
	clonePath := metaOf(session, MetaClonePath)
	if clonePath == "" {
		return "", "", "", fmt.Errorf("session %q under project %q has no exact physical clone path", session.ID, identity)
	}
	if strings.TrimSpace(clonePath) != clonePath || !filepath.IsAbs(clonePath) || filepath.Clean(clonePath) != clonePath {
		return "", "", "", fmt.Errorf("session %q under project %q carries non-exact clone path %q", session.ID, identity, clonePath)
	}
	return identity, harness, clonePath, nil
}

func exactBranchName(branch *kit.TreeNode) (string, error) {
	name := metaOf(branch, MetaBranch)
	if name == "" {
		return "", fmt.Errorf("branch node %q has no exact branch identity", branch.ID)
	}
	if strings.TrimSpace(name) != name {
		return "", fmt.Errorf("branch node %q carries non-normalized branch %q", branch.ID, name)
	}
	// The branchless display placeholder is accepted so the rollback snapshot
	// can cover the rows a press will touch, but it is not a matchable branch
	// identity. changedSelectionScopes maps it to the empty semantic branch and
	// expands a branch toggle into explicit session scopes, so the placeholder
	// itself never reaches reconcileSelectionScope or the config.
	return name, nil
}

func branchContaining(root, target *kit.TreeNode) *kit.TreeNode {
	for _, branch := range root.Children {
		if nodeContains(branch, target) {
			return branch
		}
	}
	return nil
}

// directProjectSession reports whether node is a session row attached directly
// to the project root (a flattened project), rather than a session under a
// branch node.
func directProjectSession(root, node *kit.TreeNode) bool {
	if root == nil || node == nil || harnessOf(node) == "" {
		return false
	}
	for _, child := range root.Children {
		if child == node {
			return true
		}
	}
	return false
}

func changedSelectionScopes(intent treeSelectionIntent, before, after selectableState, fullRoots []*kit.TreeNode) ([]selectionScope, error) {
	if len(before) != len(after) {
		return nil, fmt.Errorf("selectable identity set changed size from %d to %d during %s", len(before), len(after), intent.action)
	}
	changed := map[selectableNodeKey]bool{}
	for key, old := range before {
		current, ok := after[key]
		if !ok {
			return nil, fmt.Errorf("selectable identity %+v disappeared during %s", key, intent.action)
		}
		if old.state != kit.Conflict && current.state != kit.Conflict && old.state != current.state {
			changed[key] = true
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}

	rootByIdentity := map[string]*kit.TreeNode{}
	for _, root := range fullRoots {
		identity := metaOf(root, MetaProjectIdentity)
		if identity == "" {
			continue
		}
		if _, duplicate := rootByIdentity[identity]; duplicate {
			return nil, fmt.Errorf("full forest repeats project identity %q", identity)
		}
		rootByIdentity[identity] = root
	}

	makeScope := func(key selectableNodeKey, kind selectionScopeKind, selected bool) (selectionScope, error) {
		root := rootByIdentity[key.projectIdentity]
		if root == nil {
			return selectionScope{}, fmt.Errorf("changed project identity %q is absent from the complete forest", key.projectIdentity)
		}
		return selectionScope{
			kind:            kind,
			root:            root,
			projectIdentity: key.projectIdentity,
			harness:         key.harness,
			clonePath:       ingest.ClonePath(key.clonePath),
			branch:          semanticBranchName(key.branch),
			sessionID:       key.sessionID,
			selected:        selected,
		}, nil
	}

	switch intent.action {
	case keymap.ActionToggle:
		var targetKeys []selectableNodeKey
		for key, old := range before {
			if old.node == intent.scope {
				targetKeys = append(targetKeys, key)
			}
		}
		if len(targetKeys) == 0 {
			return nil, fmt.Errorf("toggle target %q has no selectable semantic identity", intent.scope.ID)
		}
		sortSelectableNodeKeys(targetKeys)
		var scopes []selectionScope
		for _, targetKey := range targetKeys {
			if isBranchlessPlaceholder(targetKey.branch) {
				// The placeholder has no persistable branch identity: expand the
				// branch toggle into one explicit session scope per changed
				// session, so a select persists session IDs and a clear persists
				// session exclusions. Each session's post-action state decides
				// its own direction, so a Conflict bystander is never swept in.
				for _, sessionKey := range changedBranchlessSessions(targetKey, changed) {
					scope, err := makeScope(sessionKey, selectionScopeSession, after[sessionKey].state == kit.Checked)
					if err != nil {
						return nil, err
					}
					scopes = append(scopes, scope)
				}
				continue
			}
			kind := selectionScopeProject
			if targetKey.sessionID != "" {
				kind = selectionScopeSession
				if _, err := ingest.NewSessionID(targetKey.sessionID); err != nil {
					return nil, fmt.Errorf("session node %q cannot form an exact session exclusion: %w", targetKey.sessionID, err)
				}
			} else if targetKey.branch != "" {
				kind = selectionScopeBranch
			}
			scope, err := makeScope(targetKey, kind, intent.checked)
			if err != nil {
				return nil, err
			}
			scopes = append(scopes, scope)
		}
		return scopes, nil
	case keymap.ActionSelectUnderProject:
		var keys []selectableNodeKey
		for key := range before {
			if key.branch == "" && key.sessionID == "" {
				keys = append(keys, key)
			}
		}
		if len(keys) == 0 {
			return nil, fmt.Errorf("select-under-project has no exact project scope")
		}
		sortSelectableNodeKeys(keys)
		scopes := make([]selectionScope, 0, len(keys))
		for _, key := range keys {
			scope, err := makeScope(key, selectionScopeProject, true)
			if err != nil {
				return nil, err
			}
			scopes = append(scopes, scope)
		}
		return scopes, nil
	case keymap.ActionSelectAll:
		// The select-all cycle's third ring step restores a baseline that may be
		// PARTIAL within a project (some sessions were checked, some were not),
		// so unlike its first two steps a single project's changed sessions do
		// not necessarily move in one direction together. changedSessionsByProject
		// groups this action's changed sessions per project; a project whose
		// changed sessions all moved the same way still collapses to one project
		// scope (preserving the existing select-all/unselect-all shape), while a
		// project left in a mixed state falls back to one session scope per
		// changed session so the reconciler applies each individually.
		projectKeyOf := func(key selectableNodeKey) selectableNodeKey {
			return selectableNodeKey{projectIdentity: key.projectIdentity, harness: key.harness, clonePath: key.clonePath}
		}
		changedSessionsByProject := map[selectableNodeKey][]selectableNodeKey{}
		for key := range changed {
			if key.sessionID == "" {
				continue
			}
			projectKey := projectKeyOf(key)
			changedSessionsByProject[projectKey] = append(changedSessionsByProject[projectKey], key)
		}
		// allSessionsByProject holds every selectable session under a touched
		// project - changed or not - because uniformity has to be judged against
		// the project's WHOLE post-action state, not just the sessions that moved
		// this press. A restore step can leave some sessions exactly where they
		// already were while moving others, and only looking at the changed subset
		// would misread that as "uniform" and collapse it into a whole-project
		// scope that clobbers the sessions that were never touched.
		allSessionsByProject := map[selectableNodeKey][]selectableNodeKey{}
		for key := range after {
			if key.sessionID == "" {
				continue
			}
			projectKey := projectKeyOf(key)
			allSessionsByProject[projectKey] = append(allSessionsByProject[projectKey], key)
		}
		projectKeys := make([]selectableNodeKey, 0, len(changedSessionsByProject))
		for key := range changedSessionsByProject {
			projectKeys = append(projectKeys, key)
		}
		sortSelectableNodeKeys(projectKeys)
		var scopes []selectionScope
		for _, projectKey := range projectKeys {
			allKeys := append([]selectableNodeKey(nil), allSessionsByProject[projectKey]...)
			sortSelectableNodeKeys(allKeys)
			selected, uniform, err := uniformSelectAllTarget(allKeys, after)
			if err != nil {
				return nil, err
			}
			if uniform {
				scope, err := makeScope(projectKey, selectionScopeProject, selected)
				if err != nil {
					return nil, err
				}
				scopes = append(scopes, scope)
				continue
			}
			changedKeys := changedSessionsByProject[projectKey]
			sortSelectableNodeKeys(changedKeys)
			for _, sessionKey := range changedKeys {
				scope, err := makeScope(sessionKey, selectionScopeSession, after[sessionKey].state == kit.Checked)
				if err != nil {
					return nil, err
				}
				scopes = append(scopes, scope)
			}
		}
		return scopes, nil
	default:
		return nil, fmt.Errorf("action %q cannot produce selection scopes", intent.action)
	}
}

func sortSelectableNodeKeys(keys []selectableNodeKey) {
	sort.Slice(keys, func(i, j int) bool {
		left, right := keys[i], keys[j]
		if left.projectIdentity != right.projectIdentity {
			return left.projectIdentity < right.projectIdentity
		}
		if left.harness != right.harness {
			return left.harness < right.harness
		}
		if left.clonePath != right.clonePath {
			return left.clonePath < right.clonePath
		}
		if left.branch != right.branch {
			return left.branch < right.branch
		}
		return left.sessionID < right.sessionID
	})
}

// changedBranchlessSessions returns the changed session identities under one
// placeholder branch node, sorted so the generated session scopes are
// deterministic.
func changedBranchlessSessions(target selectableNodeKey, changed map[selectableNodeKey]bool) []selectableNodeKey {
	var keys []selectableNodeKey
	for key := range changed {
		if key.sessionID == "" || !isBranchlessPlaceholder(key.branch) {
			continue
		}
		if key.projectIdentity != target.projectIdentity ||
			key.harness != target.harness ||
			key.clonePath != target.clonePath ||
			key.branch != target.branch {
			continue
		}
		keys = append(keys, key)
	}
	sortSelectableNodeKeys(keys)
	return keys
}

// uniformSelectAllTarget reports the single Checked/Unchecked direction every
// key in sessionKeys moved to, and true, when they all agree; otherwise it
// reports uniform=false so the caller falls back to per-session scopes - the
// select-all cycle's reset-to-baseline step can legitimately leave a project
// PARTIAL (some sessions restored checked, others unchecked).
func uniformSelectAllTarget(sessionKeys []selectableNodeKey, after selectableState) (selected, uniform bool, err error) {
	if len(sessionKeys) == 0 {
		return false, false, fmt.Errorf("select-all changed a project without changing a selectable session")
	}
	for i, key := range sessionKeys {
		state := after[key].state
		if state != kit.Checked && state != kit.Unchecked {
			return false, false, fmt.Errorf("changed session %q ended in non-binary state %s", key.sessionID, state)
		}
		value := state == kit.Checked
		if i == 0 {
			selected = value
			uniform = true
			continue
		}
		if value != selected {
			uniform = false
		}
	}
	return selected, uniform, nil
}

func (f *treeField) restoreSelectableState(before selectableState) {
	for _, old := range before {
		old.node.State = old.state
		restoreMarker(old.node, metaExplicitBranchSelection, old.explicitBranchValue, old.explicitBranchPresent)
		restoreMarker(old.node, metaExplicitSessionSelection, old.explicitSessionValue, old.explicitSessionPresent)
	}
	for _, root := range f.full {
		rollup(root)
	}
}

func restoreMarker(node *kit.TreeNode, key, value string, present bool) {
	if present {
		if node.Meta == nil {
			node.Meta = map[string]string{}
		}
		node.Meta[key] = value
		return
	}
	if node.Meta != nil {
		delete(node.Meta, key)
	}
}

func (f *treeField) actionableReconcileError(intent treeSelectionIntent, cause error) error {
	return fmt.Errorf(
		"transcript selection change was rolled back.\n"+
			"what: Peasant could not apply the %q action to selection %q.\n"+
			"why: the exact project, branch, or session scope could not be reconciled safely: %v.\n"+
			"where: settings.treeField.handle and reconcileTouchedSelection (field %q).\n"+
			"when: while applying the tree action before updating the settings draft.\n"+
			"meaning: the tree state and private markers were restored, and the saved draft was not changed.\n"+
			"fix: refresh the selection and retry; if the same scope fails again, rerun kickstart after updating Peasant.",
		intent.action, f.label, cause, f.key,
	)
}

type treeSelectionIntent struct {
	action  keymap.ActionID
	scope   *kit.TreeNode
	checked bool
}

// captureSelectionIntent records the user-selected grain before the kit tree
// mutates node state. A session action remains an explicit session rule. A
// branch, project, or select-all action deliberately promotes that scope to a
// project rule and clears restored session-only provenance beneath it.
func (f *treeField) captureSelectionIntent(msg tea.Msg) treeSelectionIntent {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok || f.tree.Loading() {
		return treeSelectionIntent{}
	}
	action, matched := keymap.Match(keymap.Default(), keyMsg, availList(f.availableActions()))
	if !matched {
		return treeSelectionIntent{}
	}
	intent := treeSelectionIntent{action: action}
	switch action {
	case keymap.ActionToggle:
		if node, found := f.tree.CurrentNode(); found {
			intent.scope = node
			intent.checked = node.State != kit.Checked
		}
	case keymap.ActionSelectAll:
		// applySelectionIntent uses the same current tree view the kit action
		// mutates, so a narrowed facet does not change hidden session provenance.
	case keymap.ActionSelectUnderProject:
		if node, found := f.tree.CurrentNode(); found {
			intent.scope = rootContaining(f.tree.Roots(), node)
		}
	default:
		return treeSelectionIntent{}
	}
	return intent
}

func (f *treeField) applySelectionIntent(intent treeSelectionIntent) {
	switch intent.action {
	case keymap.ActionToggle:
		if intent.scope == nil {
			return
		}
		if harnessOf(intent.scope) != "" {
			setExplicitSessionIntent(intent.scope, intent.checked)
			return
		}
		setExplicitSessionIntent(intent.scope, false)
	case keymap.ActionSelectAll:
		for _, root := range f.tree.Roots() {
			setExplicitSessionIntent(root, false)
		}
	case keymap.ActionSelectUnderProject:
		setExplicitSessionIntent(intent.scope, false)
	}
}

func rootContaining(roots []*kit.TreeNode, target *kit.TreeNode) *kit.TreeNode {
	for _, root := range roots {
		if nodeContains(root, target) {
			return root
		}
	}
	return nil
}

func nodeContains(root, target *kit.TreeNode) bool {
	if root == target {
		return true
	}
	for _, child := range root.Children {
		if nodeContains(child, target) {
			return true
		}
	}
	return false
}

// handleFacetKey answers the filter key when a facet is configured, reporting
// whether it consumed the message.
func (f *treeField) handleFacetKey(msg tea.Msg) bool {
	if !f.facetAvailable() {
		return false
	}
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return false
	}
	action, matched := keymap.Match(keymap.Default(), keyMsg, availList{keymap.ActionFilter})
	if !matched || action != keymap.ActionFilter {
		return false
	}
	f.facetState = (f.facetState + 1) % (len(f.facetValues()) + 2)
	f.applyFacet()
	return true
}

// captureForest records a successfully-loaded forest as the full one and
// re-applies the current facet to it. Its caller has already observed the live
// Tree transition out of loading with no error, so nil roots mean a successful
// empty scan rather than an absent result.
func (f *treeField) captureForest(d *Draft) {
	roots := f.tree.Roots()
	// A config that existed when the Draft opened has a real saved selection to
	// annotate as tracked. WithDraftSelectionState always makes this field the
	// sole owner of applying the current working selection, including a first-run
	// Draft whose default is mode:all and a registry rebuilt after user edits.
	baseline := f.acc.Get(d.Baseline())
	working := f.acc.Get(d.Working())
	if f.initializeSelection && d.expectedExists {
		ApplyTrackedSelection(roots, baseline.ToSelectionConfig(d.Baseline().Selection.AutoIngestNewBranches))
	}
	if f.initializeSelection {
		ApplyExistingSelection(roots, working.ToSelectionConfig(d.Working().Selection.AutoIngestNewBranches))
	}
	f.full = roots
	f.view = roots
	f.tree = f.tree.WithRoots(roots)
	if f.collapseSessionlessRoots {
		f.tree = f.tree.CollapseInitial(sessionlessRoots(roots))
	}
	f.applyFacet()
}

// sessionlessRoots returns the project roots that carry no already-imported or
// previously-tracked session, so the caller can fold them by default. Both the
// imported and tracked marks are set before this runs (a session node from the
// scanner, a tracked node from ApplyTrackedSelection), so the decision reads the
// rows exactly as the user will see them.
func sessionlessRoots(roots []*kit.TreeNode) []*kit.TreeNode {
	var out []*kit.TreeNode
	for _, root := range roots {
		if !rootHasImportedOrTrackedSession(root) {
			out = append(out, root)
		}
	}
	return out
}

func rootHasImportedOrTrackedSession(root *kit.TreeNode) bool {
	found := false
	walkNodes(root, func(node *kit.TreeNode) {
		if node.Meta == nil {
			return
		}
		if node.Meta[MetaIngested] == MetaIngestedValue || node.Meta[MetaTracked] == MetaTrackedValue {
			found = true
		}
	})
	return found
}

// selectionRoots returns the forest a selection is derived from: always the
// WHOLE loaded forest, never the narrowed view, so a filtered-out session keeps
// whatever the user chose for it. Interior states are rolled up first because a
// toggle made through a narrowed view only rolled up that view's own interior
// copies.
func (f *treeField) selectionRoots() []*kit.TreeNode {
	if len(f.full) == 0 {
		return f.tree.Roots()
	}
	for _, r := range f.full {
		rollup(r)
	}
	return f.full
}

// applyFacet re-points the tree at the view the current facet state selects,
// leaving the cursor alone when the view did not change.
func (f *treeField) applyFacet() {
	next := f.full
	value, projected := f.activeFacetValue()
	if projected {
		next = pruneForest(f.full, f.facetKey, value)
	}
	if sameNodes(next, f.tree.Roots()) {
		f.view = next
		return
	}
	f.view = next
	if projected {
		f.tree = f.tree.WithProjectedRoots(next)
	} else {
		f.tree = f.tree.WithUnprojectedRoots(next)
	}
	f.applySize()
}

// activeFacetValue reports the value the facet currently narrows to, or false
// when it shows every value (or is hidden, or not configured).
func (f *treeField) activeFacetValue() (string, bool) {
	values := f.facetValues()
	if f.facetKey == "" || f.facetState <= 0 || f.facetState > len(values) {
		return "", false
	}
	return values[f.facetState-1], true
}

// facetHidden reports whether the gutter is in its hidden state - the last step
// of the cycle, which also clears the filter.
func (f *treeField) facetHidden() bool {
	return f.facetKey != "" && f.facetState == len(f.facetValues())+1
}

// facetValues returns the distinct values of the facet key across the whole
// loaded forest, sorted so the gutter is stable across runs.
func (f *treeField) facetValues() []string {
	if f.facetKey == "" {
		return nil
	}
	seen := map[string]bool{}
	var values []string
	for _, r := range f.full {
		walkNodes(r, func(n *kit.TreeNode) {
			v := metaOf(n, f.facetKey)
			if v == "" || seen[v] {
				return
			}
			seen[v] = true
			values = append(values, v)
		})
	}
	sort.Strings(values)
	return values
}

// facetCount reports how many nodes of the whole forest carry the given facet
// value; an empty value counts every node that carries the key at all.
func (f *treeField) facetCount(value string) int {
	n := 0
	for _, r := range f.full {
		walkNodes(r, func(node *kit.TreeNode) {
			v := metaOf(node, f.facetKey)
			if v == "" {
				return
			}
			if value == "" || v == value {
				n++
			}
		})
	}
	return n
}

func (f *treeField) render(_ *Draft, _ theme.Styles, width int) string {
	if width != f.width {
		f.width = width
	}
	f.searchRows = treeSearchRows(f.height)
	f.applySize()
	var chrome []string
	if f.searchRows == 1 {
		chrome = []string{f.searchBar(width)}
	}
	body := f.treeView()
	gutter := f.gutterLines(f.contentHeight())
	if len(gutter) == 0 {
		return joinLines(append(chrome, strings.Split(body, "\n")...))
	}
	return joinLines(append(chrome, strings.Split(joinColumns(gutter, body), "\n")...))
}

// searchBar is the selection field's only explanatory chrome. Its text remains
// stable across lifecycle states; the current query is always visible, and an
// editing tree pane gets the existing selected style plus a cursor glyph. Kept
// queries use the header style. Preview focus removes the editing cursor, while
// a non-empty active query remains header-styled so its filter stays visible.
func (f *treeField) searchBar(width int) string {
	styles := f.th.Styles()
	state := f.tree.FilterState()
	line := "search: " + state.Query
	style := styles.Muted
	if state.Active() {
		style = styles.Header
	}
	if state.Editing() && f.searchHasFocus() {
		line += "▏"
		style = styles.Selected
	}
	return kit.FitLineTail(style, line, width)
}

func (f *treeField) searchHasFocus() bool {
	return f.focused && (!f.hasPreview() || f.split.ActivePane() == kit.PaneLeft)
}

// treeView renders the tree, beside its preview body when one is mounted.
func (f *treeField) treeView() string {
	if f.hasPreview() {
		return f.split.View()
	}
	return f.tree.View()
}

// facetGutterMinCells is the narrowest gutter worth drawing, and the padding it
// keeps between a value and its count.
const (
	facetGutterMinCells = 12
	facetGutterPadding  = 3
)

// gutterWidth reports the cells the facet gutter occupies, or 0 when there is
// no facet, it is hidden, nothing has loaded yet, or the region is too narrow
// to leave the tree a usable width.
func (f *treeField) gutterWidth() int {
	if f.facetKey == "" || f.facetHidden() {
		return 0
	}
	values := f.facetValues()
	if len(values) == 0 {
		return 0
	}
	want := lipgloss.Width(f.facetLabel)
	for _, row := range f.gutterRowTexts(values) {
		if w := lipgloss.Width(row); w > want {
			want = w
		}
	}
	want += facetGutterPadding
	if want < facetGutterMinCells {
		want = facetGutterMinCells
	}
	if f.width-want < kit.TreeMinSize.Width {
		// Too narrow to carry both: the tree keeps the whole region and the
		// gutter collapses rather than squeezing the rows it exists to explain.
		return 0
	}
	return want
}

// gutterRowTexts renders the plain (unstyled, unpadded) text of every gutter
// row: the "every value" row first, then one row per value, each with its
// count.
func (f *treeField) gutterRowTexts(values []string) []string {
	rows := []string{f.gutterRowText("all", f.facetCount(""))}
	for _, v := range values {
		rows = append(rows, f.gutterRowText(f.displayValue(v), f.facetCount(v)))
	}
	return rows
}

func (f *treeField) gutterRowText(label string, count int) string {
	return label + " " + strconv.Itoa(count)
}

// displayValue renders one facet value for the gutter.
func (f *treeField) displayValue(value string) string {
	if f.facetDisplay == nil {
		return value
	}
	if shown := f.facetDisplay(value); shown != "" {
		return shown
	}
	return value
}

// gutterLines renders the facet gutter as exactly f.height lines of exactly
// gutterWidth cells: the label, then the "all" row and one row per value, with
// the active row marked. It returns nil when no gutter is drawn.
func (f *treeField) gutterLines(height int) []string {
	gw := f.gutterWidth()
	if gw == 0 {
		return nil
	}
	styles := f.th.Styles()
	values := f.facetValues()
	lines := []string{kit.FitLine(styles.Header, f.facetLabel, gw)}
	for i, text := range f.gutterRowTexts(values) {
		style := styles.Muted
		marker := "  "
		if i == f.facetState {
			style = styles.Selected
			marker = "> "
		}
		lines = append(lines, kit.FitLine(style, marker+text, gw))
	}
	for len(lines) < height {
		lines = append(lines, kit.FitLine(styles.Base, "", gw))
	}
	return lines[:height]
}

// reset restores the draft's baseline selection value. The live tree forest is
// left as-is (its display is rebuilt from the source on the next scan); what a
// commit persists is the accessor value, which reset returns to baseline.
func (f *treeField) reset(d *Draft) {
	f.acc.Set(d.Working(), f.acc.Get(d.Baseline()))
	f.selectionActioned = false
}

// writeCheckedSelection stores the checked node ids through the neutral
// selection field and mirrors the derived mapping into the presentation
// accessor, so a caller that binds the tree to a typed selection sees the same
// value. The selection field is the one derive call on this path.
func (f *treeField) writeCheckedSelection(d *Draft, userAction bool, residual UnmatchedBaseline) bool {
	if d == nil || d.Working() == nil {
		return false
	}
	before := f.acc.Get(d.Working())
	derived, err := writeSelectionIDs(d.Working(), f.selectionRoots(), residual)
	if err != nil {
		f.reconcileErr = err
		return false
	}
	f.acc.Set(d.Working(), derived)
	changed := !selectionsEqual(before, derived)
	if changed && f.initializeSelection && userAction {
		f.selectionActioned = true
	}
	return changed
}

func (f *treeField) setWorkingSelection(d *Draft, selection TreeSelection, userAction bool) bool {
	current := f.acc.Get(d.Working())
	if selectionsEqual(current, selection) {
		return false
	}
	f.acc.Set(d.Working(), selection)
	if f.initializeSelection && userAction {
		f.selectionActioned = true
	}
	return true
}

func (f *treeField) Dirty(d *Draft) bool {
	if f.initializeSelection && !f.selectionActioned {
		return false
	}
	w := f.acc.Get(d.Working())
	b := f.acc.Get(d.Baseline())
	return !selectionsEqual(w, b)
}

// Validate blocks commit until a successful scan has reached this mounted
// field, then blocks when the forest contains a display-only Conflict node and
// otherwise checks the derived selection. It inspects the WHOLE forest, so a
// conflict hidden by the current facet still blocks.
func (f *treeField) Validate(d *Draft) error {
	if f.reconcileErr != nil {
		return f.reconcileErr
	}
	if !f.forestReady {
		if err := f.tree.Err(); err != nil {
			return fmt.Errorf(
				"transcript selection scan failed.\n"+
					"what: the selection tree could not load the current transcript forest.\n"+
					"why: the configured selection source returned: %v.\n"+
					"where: settings.treeField.Validate (field %q).\n"+
					"when: validating the final review before the atomic config commit.\n"+
					"means: the existing buffered selection is preserved and no configuration is written.\n"+
					"fix: resolve the reported scan problem, then restart this settings flow and wait for a successful scan.",
				err, f.key)
		}
		return fmt.Errorf(
			"transcript selection is not ready.\n"+
				"what: the selection tree has not received a successful transcript scan result.\n"+
				"why: the scan is still loading or its result has not reached the mounted field.\n"+
				"where: settings.treeField.Validate (field %q).\n"+
				"when: validating the final review before the atomic config commit.\n"+
				"means: the existing buffered selection is preserved and no configuration is written.\n"+
				"fix: wait for scanning to finish; if it does not, leave without saving and retry.",
			f.key)
	}
	if HasConflict(f.selectionRoots()) {
		return fmt.Errorf(
			"unresolved transcript selection conflict.\n"+
				"what: the transcript selection still contains an entry whose backing project or worktree no longer exists.\n"+
				"why: a saved selection points at something the current scan cannot reconcile, so its true state is ambiguous.\n"+
				"where: settings.treeField.Validate (field %q).\n"+
				"when: validating the final review before the atomic config commit.\n"+
				"means: the settings flow will not persist an ambiguous selection.\n"+
				"fix: resolve the highlighted conflicting entry (re-check or clear it) and confirm again.",
			f.key)
	}
	return f.acc.Get(d.Working()).Validate()
}

// pruneForest returns a view of roots holding only the nodes that carry value
// for key, plus the ancestors that still have one. A matching node is the
// ORIGINAL pointer, so a selection made through the view mutates the real node;
// an ancestor is a shallow copy carrying only its retained children, so
// narrowing the view never rewrites the full forest's shape.
func pruneForest(roots []*kit.TreeNode, key, value string) []*kit.TreeNode {
	var out []*kit.TreeNode
	for _, r := range roots {
		if kept := pruneNode(r, key, value); kept != nil {
			out = append(out, kept)
		}
	}
	return out
}

func pruneNode(n *kit.TreeNode, key, value string) *kit.TreeNode {
	if v := metaOf(n, key); v != "" {
		if v == value {
			return n
		}
		return nil
	}
	var kept []*kit.TreeNode
	for _, c := range n.Children {
		if pc := pruneNode(c, key, value); pc != nil {
			kept = append(kept, pc)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kit.ProjectTreeNode(n, kept)
}

// metaOf returns the value n carries for key, or "".
func metaOf(n *kit.TreeNode, key string) string {
	if n.Meta == nil {
		return ""
	}
	return n.Meta[key]
}

// walkNodes visits n and every descendant in pre-order.
func walkNodes(n *kit.TreeNode, fn func(*kit.TreeNode)) {
	fn(n)
	for _, c := range n.Children {
		walkNodes(c, fn)
	}
}

// sameNodes reports whether two forests are the same nodes in the same order,
// by pointer identity - the test for "the tree is already rendering this view".
func sameNodes(a, b []*kit.TreeNode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// joinColumns lays a fixed-width left column beside a body, line for line. Each
// output row is one left cell followed by the body's matching line, so the two
// stay aligned even when the body renders fewer lines than the column has.
func joinColumns(left []string, body string) string {
	bodyLines := strings.Split(body, "\n")
	rows := make([]string, 0, len(left))
	for i, cell := range left {
		line := ""
		if i < len(bodyLines) {
			line = bodyLines[i]
		}
		rows = append(rows, cell+line)
	}
	// A body taller than the column keeps its remaining lines, indented past the
	// column so nothing is silently dropped.
	for i := len(left); i < len(bodyLines); i++ {
		rows = append(rows, bodyLines[i])
	}
	return joinLines(rows)
}

// selectionsEqual compares two derived selections by value (mode plus the
// per-harness allowlist), tolerant of nil-vs-empty maps.
func selectionsEqual(a, b TreeSelection) bool {
	if a.Mode != b.Mode {
		return false
	}
	if len(a.Harnesses) != len(b.Harnesses) {
		return false
	}
	for h, ac := range a.Harnesses {
		bc, ok := b.Harnesses[h]
		if !ok {
			return false
		}
		if !sameSet(ac.Sessions, bc.Sessions) {
			return false
		}
		if !sameSet(ac.Exclusions.Sessions, bc.Exclusions.Sessions) || len(ac.Exclusions.Branches) != len(bc.Exclusions.Branches) {
			return false
		}
		for _, exclusion := range ac.Exclusions.Branches {
			found := false
			for _, other := range bc.Exclusions.Branches {
				if exclusion.ClonePath == other.ClonePath && sameSet(exclusion.Branches, other.Branches) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		if len(ac.Projects) != len(bc.Projects) {
			return false
		}
		for _, ap := range ac.Projects {
			found := false
			for _, bp := range bc.Projects {
				if ap.GitRemote == bp.GitRemote && ap.Name == bp.Name &&
					sameSet(ap.ClonePaths, bp.ClonePaths) && sameSet(ap.Branches, bp.Branches) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}
