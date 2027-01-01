package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// autoPublishRulesPath is the rules file of the config directory the command
// runs with: a hook bound to --config-dir reads that directory's rules.
func autoPublishRulesPath(cmd *cobra.Command) string {
	return autopublish.Path(defaults.ResolveConfigDirPathWith(configDirOverride(cmd)))
}

// autoPublishPrivate says who can read what a rule without a collective
// publishes.
const autoPublishPrivate = "a new transcript is private to you, and an update keeps its readers"

// autoPublishPlan is what the auto-publish rules decide for one push.
//
// The rules are matched per session, against the repository the session was
// recorded in, because a repository-scoped push selects sessions by project
// identity: every clone of a remote is in the scope of every other clone's
// push. When any session of the push is bound by a rule, the whole push
// publishes collectives-only (private, no license): a session no rule covers
// is then published private and shared with no one, which is never wider than
// what it would otherwise get.
type autoPublishPlan struct {
	// pinned are the sessions the push may send once hooks.yaml holds a rule:
	// the ones matched here and not held. A session the push would pick up
	// later was not matched, so it waits for the next push. Nil when
	// hooks.yaml holds no rule.
	pinned map[string]bool
	// collectives are the collectives each session a rule publishes is shared
	// with, by session. Every bound session has an entry; an empty one means
	// the rule names no collective, so a new transcript is private and an
	// update keeps its readers.
	collectives map[string][]schema.VillageUUID
	// rules are the identifiers of the rules that publish in this push.
	rules []string
	// held are the bound sessions this push leaves out, with the reason.
	held map[string]string
	// unbound counts the sessions of a bound push that no rule covers.
	unbound int
	// startedBefore counts the sessions a hook's run leaves out because they
	// started before automatic publishing did, or at an unknown time.
	startedBefore int
	// unknownFolder are the sessions a hook's run leaves out because the folder
	// they were recorded in is not known: a hook sends what was recorded in a
	// repository the developer chose, and nobody can say these were. A push run
	// by hand sends them.
	unknownFolder map[string]bool
	// republished are the sessions a rule covers that the person named after
	// deleting their transcripts. No rule decides about them in this push, so
	// they have no entry in collectives.
	republished map[string]bool
	// publicHeld records the sessions updateHold held because their
	// transcript is public, so a plan names that reason as a value. Nil
	// records nothing.
	publicHeld *sync.Map
}

// heldPublic reports whether updateHold held the session because its
// transcript is public.
func (p autoPublishPlan) heldPublic(id string) bool {
	if p.publicHeld == nil {
		return false
	}
	_, ok := p.publicHeld.Load(id)
	return ok
}

// shares reports whether any bound session is shared with a collective.
func (p autoPublishPlan) shares() bool {
	for _, collectives := range p.collectives {
		if len(collectives) > 0 {
			return true
		}
	}
	return false
}

// sharedWith is every collective this push shares a session with, each once and
// in one order.
func (p autoPublishPlan) sharedWith() []schema.VillageUUID {
	var all []schema.VillageUUID
	for _, collectives := range p.collectives {
		all = append(all, collectives...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// savedCollectiveNames names collectives from what this computer already knows
// of them, one entry each, in the given order. It asks nobody: the consent page
// comes before anything is sent. A name it doesn't know is empty.
func savedCollectiveNames(ctx context.Context, db *store.Store, configDir string, ids []schema.VillageUUID) []string {
	names := make([]string, len(ids))
	if len(ids) == 0 {
		return names
	}
	snapshot, err := auth.CaptureCredentials(ctx, configDir)
	if err != nil {
		return names
	}
	saved, err := db.ReadCollectiveObservations(ctx, snapshot)
	if err != nil {
		return names
	}
	for _, collective := range saved.Collectives {
		if at := slices.Index(ids, collective.ID); at >= 0 {
			names[at] = collective.Name
		}
	}
	return names
}

// bound reports whether a rule binds any session of this push.
func (p autoPublishPlan) bound() bool { return len(p.collectives) > 0 || len(p.held) > 0 }

// startedSinceFlag is the flag a hook installed without a rule passes: the time
// it was installed.
var startedSinceFlag = strings.TrimPrefix(githooks.StartedSinceFlag, "--")

// uploadHook is the managed hook this push comes from, or nil for one run by
// hand. A hook names itself with its flags. A run that carries exactly the flags
// of a hook that names no start asks the repository's hook files, and that hook
// starts now.
func uploadHook(ctx context.Context, cmd *cobra.Command, scope *push.RepositoryScope, requireRule bool, event schema.AutoPublishEvent, startedSince string) (*autopublish.Hook, error) {
	if startedSince != "" {
		if requireRule || scope == nil || !cmd.Flags().Changed("non-interactive") {
			return nil, fmt.Errorf("village push: --%s is what an installed hook passes: it needs --repository and --non-interactive, and a rule keeps its own start; nothing was uploaded", startedSinceFlag)
		}
		since, err := time.Parse(time.RFC3339, startedSince)
		if err != nil {
			return nil, fmt.Errorf("village push: --%s %q is not a time such as 2026-01-31T09:00:00Z, so it is not known which sessions to send; nothing was uploaded; run 'peasant village hooks status'", startedSinceFlag, startedSince)
		}
		return &autopublish.Hook{Since: since}, nil
	}
	if requireRule {
		return &autopublish.Hook{RequireRule: true, Event: event}, nil
	}
	if scope == nil || !hasHookFlags(cmd) {
		return nil, nil
	}
	since, err := githooks.New(githooks.NewExecGit()).StartHooks(ctx, scope.Root, time.Now())
	if err != nil {
		return nil, fmt.Errorf("village push: when this hook started could not be saved, so it is not known which sessions it may send: %w; nothing was uploaded", err)
	}
	if since.IsZero() {
		return nil, nil
	}
	return &autopublish.Hook{Since: since}, nil
}

// hookFlags are the flags every generated hook's upload carries, and
// hookPathFlags the ones it carries when the install named those paths.
var (
	hookFlags     = []string{"non-interactive", "quiet", "timeout", "repository"}
	hookPathFlags = []string{"config", "config-dir", "data-dir", "state-dir"}
)

// hasHookFlags reports whether the push carries the flags of a generated
// hook's upload: all of them, and no other.
func hasHookFlags(cmd *cobra.Command) bool {
	carried, others := 0, 0
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		if slices.Contains(hookFlags, flag.Name) {
			carried++
		} else if !slices.Contains(hookPathFlags, flag.Name) {
			others++
		}
	})
	return carried == len(hookFlags) && others == 0
}

// planAutoPublish matches every session this push would send against the
// rules in hooks.yaml. A rules file that cannot be read refuses the push: a
// rule decides who can read a transcript, so it is never guessed at.
//
// hook is the managed hook the run comes from, or nil for a push run by hand.
// A hook sends the sessions started after it or its rule, and updates to the
// ones this account already published; a push run by hand sends what it always
// did.
func planAutoPublish(ctx context.Context, cmd *cobra.Command, db *store.Store, cfg *config.Config, runCfg push.PipelineConfig, creds *auth.Credentials, hook *autopublish.Hook) (autoPublishPlan, error) {
	path := autoPublishRulesPath(cmd)
	load := autopublish.Load
	if hook != nil {
		load = autopublish.LoadForHook
	}
	rules, err := load(path)
	if err != nil {
		return autoPublishPlan{}, fmt.Errorf("village push: %w; nothing was uploaded", err)
	}
	if len(rules) == 0 && hook == nil {
		return autoPublishPlan{}, nil
	}
	if len(rules) == 0 && hook.RequireRule {
		return autoPublishPlan{pinned: map[string]bool{}}, nil
	}
	candidates, err := push.QueryPushCandidates(ctx, db, push.PushCandidateQuery{
		Force: runCfg.Force, SourceProvider: runCfg.SourceProvider, Method: cfg.Push.Method, Sources: cfg.Push.Sources,
	})
	if err != nil {
		return autoPublishPlan{}, fmt.Errorf("village push: read the sessions to match against the auto-publish rules in %s: %w; nothing was uploaded", path, err)
	}
	candidates, _ = push.NarrowCandidates(candidates, runCfg)

	// Only a remote rule reads remotes, and each read is a git process
	// inside the hook's budget.
	remotes := slices.ContainsFunc(rules, func(rule autopublish.Rule) bool { return rule.Kind == schema.AutoPublishRuleRemote })
	// The cache key is the pair a repository is derived from: two sessions
	// that recorded no directory, or the same gone directory, still name
	// different repositories when their recorded remotes differ, and
	// SessionRepository falls back to that remote.
	type repositoryKey struct {
		path   string
		remote string
	}
	git := &ingest.ExecGitResolver{}
	repositories := map[repositoryKey]autopublish.Repository{}
	ids := make([]string, len(candidates))
	for i, row := range candidates {
		ids[i] = row.SessionID
	}
	folders, err := db.SessionDirectories(ctx, ids)
	if err != nil {
		return autoPublishPlan{}, fmt.Errorf("village push: read where the sessions were recorded: %w; nothing was uploaded", err)
	}
	repositoryOf := func(row ingest.PushSessionRow) autopublish.Repository {
		key := repositoryKey{path: folders[row.SessionID], remote: row.GitRemote}
		if repo, ok := repositories[key]; ok {
			return repo
		}
		repo := autopublish.SessionRepository(ctx, git, key.path, key.remote, remotes)
		repositories[key] = repo
		return repo
	}

	decide := func(row ingest.PushSessionRow) (autopublish.Decision, bool) {
		return autopublish.Decide(rules, repositoryOf(row)), true
	}
	if hook != nil {
		starts, err := db.SessionStarts(ctx, ids)
		if err != nil {
			return autoPublishPlan{}, fmt.Errorf("village push: read when the sessions started: %w; nothing was uploaded", err)
		}
		published, err := db.SessionPublications(ctx, creds.VillageURL, creds.UserID, ids)
		if err != nil {
			return autoPublishPlan{}, fmt.Errorf("village push: read which sessions this account published: %w; nothing was uploaded", err)
		}
		decide = func(row ingest.PushSessionRow) (autopublish.Decision, bool) {
			_, known := published[row.SessionID]
			return hook.Decide(rules, autopublish.Session{Repository: repositoryOf(row), StartMs: starts[row.SessionID], Published: known})
		}
	}

	plan := autoPublishPlan{pinned: map[string]bool{}, collectives: map[string][]schema.VillageUUID{}, held: map[string]string{}, unknownFolder: map[string]bool{}}
	for _, row := range candidates {
		if hook != nil && folders[row.SessionID] == "" {
			plan.unknownFolder[row.SessionID] = true
			continue
		}
		decision, sends := decide(row)
		outcome := decision.Outcome()
		if !sends && (outcome == autopublish.NotYet || (outcome == autopublish.Unbound && !hook.RequireRule)) {
			plan.startedBefore++
			continue
		}
		switch outcome {
		case autopublish.Unbound:
			plan.unbound++
			if sends {
				plan.pinned[row.SessionID] = true
			}
		case autopublish.Paused:
			plan.held[row.SessionID] = fmt.Sprintf("auto-publish rule %s covers it and names no hook event, so it is paused and publishes nothing; restore its events in hooks.yaml, or publish by hand from /share", strings.Join(decision.Paused, ", "))
		default:
			plan.pinned[row.SessionID] = true
			plan.collectives[row.SessionID] = decision.Collectives
			for _, id := range decision.Rules {
				if !slices.Contains(plan.rules, id) {
					plan.rules = append(plan.rules, id)
				}
			}
		}
	}
	if !plan.bound() {
		plan.unbound = 0
		return plan, nil
	}
	return plan, nil
}

// updateHold asks Village at the point the pipeline will send an update. An
// unchanged session is skipped before this read, and a first upload needs none.
// A rule that names no collective is asked too: nobody reviews its updates, so
// it must not send new content to a transcript the public can read.
func (p autoPublishPlan) updateHold(db *store.Store, creds *auth.Credentials, client *village.VillageClient) func(context.Context, string) string {
	return func(ctx context.Context, id string) string {
		if _, bound := p.collectives[id]; !bound {
			return ""
		}
		receipts, err := db.SessionPublications(ctx, creds.VillageURL, creds.UserID, []string{id})
		if err != nil {
			return fmt.Sprintf("its publication receipt could not be read (%v); retry when the local store answers", err)
		}
		record, ok := receipts[id]
		if !ok {
			return "its prior publication has no local receipt; retry after its receipt is restored"
		}
		visibility, err := client.TranscriptVisibility(ctx, record.Receipt.TranscriptID)
		if err != nil {
			return fmt.Sprintf("who can read its transcript %s could not be read from peasant online (%v), and an auto-publish rule never publishes publicly, so it was not updated; retry when peasant online answers", record.Receipt.TranscriptURL, err)
		}
		if visibility == schema.VillageTranscriptVisibilityPublic {
			if p.publicHeld != nil {
				p.publicHeld.Store(id, true)
			}
			return fmt.Sprintf("its transcript %s is public on peasant online, and an auto-publish rule publishes privately, never publicly; make the transcript private on peasant online, and the next push updates it as the rule says", record.Receipt.TranscriptURL)
		}
		return ""
	}
}

// refuseAudienceFlagsUnderRules refuses --visibility and --license on a push a
// rule binds. The rule is the audience the developer set up; a flag that
// publishes another way is refused rather than silently overridden in either
// direction.
func refuseAudienceFlagsUnderRules(cmd *cobra.Command) error {
	for _, flag := range []string{"visibility", "license"} {
		if cmd.Flags().Changed(flag) {
			return fmt.Errorf(
				"village push: --%s was given, but an auto-publish rule binds sessions of this push, so they publish private and are shared only with their rule's collectives; nothing was uploaded; drop --%s, push another repository apart with --repository, or remove the rule from %s",
				flag, flag, autoPublishRulesPath(cmd))
		}
	}
	return nil
}

// leaveOutRepublished takes the sessions the person publishes again after
// deleting their transcripts out of the rules' hands: a rule is a choice about
// the sessions they had not taken back.
func (p autoPublishPlan) leaveOutRepublished(republished map[string]bool) autoPublishPlan {
	for id := range republished {
		if _, bound := p.collectives[id]; !bound {
			continue
		}
		if p.republished == nil {
			p.republished = map[string]bool{}
		}
		p.republished[id] = true
		delete(p.collectives, id)
	}
	if !p.bound() {
		// No rule publishes in this push any more, so nothing follows from one.
		p.unbound = 0
	}
	return p
}

// reportAutoPublishPlan prints what the rules decided before the push runs.
// A held session is reported even under --quiet, as one counted line: it is
// not published, and the reasons are the fix.
func reportAutoPublishPlan(w io.Writer, quiet bool, plan autoPublishPlan, public bool) {
	if n := len(plan.republished); !quiet && n > 0 {
		switch {
		case public && n == 1:
			fmt.Fprintln(w, "auto-publish: 1 transcript is published again as a public transcript.")
		case public:
			fmt.Fprintf(w, "auto-publish: %d transcripts are published again as public transcripts.\n", n)
		case n == 1:
			fmt.Fprintln(w, "auto-publish: 1 transcript is published again as a private transcript. share it to let others read it.")
		default:
			fmt.Fprintf(w, "auto-publish: %d transcripts are published again as private transcripts. share them to let others read them.\n", n)
		}
	}
	if !quiet && len(plan.rules) > 0 && len(plan.collectives) > 0 {
		readers := "they publish private and are shared with their rule's collectives"
		if !plan.shares() {
			readers = autoPublishPrivate
		}
		fmt.Fprintf(w, "auto-publish: rule %s binds %d session(s) of this push; %s\n",
			strings.Join(plan.rules, ", "), len(plan.collectives), readers)
	}
	if !quiet && plan.startedBefore > 0 {
		fmt.Fprintf(w, "auto-publish: %d session(s) began before automatic publishing was turned on, or have no recorded start, and are not sent\n", plan.startedBefore)
	}
	if !quiet && len(plan.unknownFolder) > 0 {
		fmt.Fprintf(w, "auto-publish: %d session(s) have no known folder, so they are not sent automatically; you can publish them by hand\n", len(plan.unknownFolder))
	}
	if !quiet && plan.unbound > 0 {
		fmt.Fprintf(w, "auto-publish: %d other session(s) of this push are bound by no rule; because the push publishes bound sessions, they publish private and are shared with no one, and they keep that audience; push them apart with --repository to publish them as configured\n", plan.unbound)
	}
	if quiet && len(plan.held) > 0 {
		fmt.Fprintf(w, "auto-publish: %d session(s) were not published because their rule holds them; run the push without --quiet to see each reason\n", len(plan.held))
		return
	}
	held := make([]string, 0, len(plan.held))
	for id := range plan.held {
		held = append(held, id)
	}
	sort.Strings(held)
	for _, id := range held {
		fmt.Fprintf(w, "auto-publish: session %s was not published: %s\n", id, plan.held[id])
	}
}

// reportAutoPublishShares prints what sharing did, and every session that was
// published but not shared as its rule asks, whatever else ended the run.
// quiet keeps the summary line out, never a failure. refusals puts what
// peasant online refused in its own words. It returns an error when any session
// was not shared.
func reportAutoPublishShares(w io.Writer, refusals *village.Refusals, quiet bool, results []schema.SyncPushSessionResult, err error) error {
	if err != nil {
		fmt.Fprintf(w, "auto-publish: the push ran, but what it published could not be read back, so no transcript was shared with its rule's collectives: %v\n", err)
		return fmt.Errorf("auto-publish: no transcript was shared with its rule's collectives: %w", err)
	}
	failed, shared, waiting := 0, 0, 0
	for _, result := range results {
		if result.Status == schema.SyncPushSessionError {
			failed++
			fmt.Fprintf(w, "auto-publish: session %s was published private but not shared with every collective of its rule: %s\n", result.SessionID, refusals.ForPeople(result.Error))
			continue
		}
		for _, step := range result.Steps {
			switch {
			case step.Step == schema.SyncPushStepAddCollective && step.Outcome == schema.SyncPushStepSucceeded:
				shared++
			case step.Outcome == schema.SyncPushStepPendingApproval:
				waiting++
			}
		}
	}
	if !quiet && len(results) > 0 {
		fmt.Fprintf(w, "auto-publish: %d share(s) made, %d waiting for a collective owner's approval\n", shared, waiting)
	}
	if failed > 0 {
		return fmt.Errorf("auto-publish: %d transcript(s) were published private but not shared with every collective of their rule; the sessions and the retry command are printed above", failed)
	}
	return nil
}
