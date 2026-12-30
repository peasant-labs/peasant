package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// villageAutoEvent is the hook `peasant village auto` installs: a push is the
// moment a change leaves the machine.
const villageAutoEvent = schema.AutoPublishPrePush

// BuildVillageAutoCommand constructs `peasant village auto`.
func BuildVillageAutoCommand() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "auto [--dir <repo>]",
		Short: "Publish this repository's sessions on every git push, to the collectives you published to last",
		Long: `Turn on auto-publish for one repository, in one step.

auto reads the collectives you published to last from peasant online: the
collectives that can read, or wait to read, the transcript this computer
published last for your account. When that transcript is shared with none, the
rule names none: a new transcript is private to you, and an update keeps its
readers. It saves an
auto-publish rule for this repository in hooks.yaml in the config directory: a
rule for its origin remote, or for exactly its folder when it has none. Then it
installs the rule's hooks, the managed pre-push hook at first, in this
repository. In a linked worktree, the rule and the hook are its main
repository's, which covers every worktree. Peasant installs a hook only in a
repository it has indexed sessions in, so run it in a repository you have
opened a session of.

From then on, every git push sends the sessions you start from now on in this
repository. A session you began before is not sent by itself, even when you go
on with it; one you already published is still updated, and an update adds no
reader. A session with no recorded start is not sent. Sessions
are published redacted and private, with no license, and each new
transcript the push sends is shared with the rule's collectives, if it names
any. A transcript that is already public is not updated by a rule. Nothing is
held back for review: running this command is the consent. The hook always
exits successfully, so a failed upload never blocks the push.

Running it again updates the rule to the collectives you published to last,
and the rule keeps the time it was turned on.
Nothing is installed in any other repository. To pause the rule, set its
events to [] in hooks.yaml; to remove it, delete it from hooks.yaml; to remove
the hook, run 'peasant village hooks uninstall'. A hook installed for a rule
requires an active matching binding before publishing: deleting or pausing its
last binding stops it, while a retained active binding can keep it publishing.
The hook file stays in place. Separately installed terminal hooks retain their
own consent. A rule looks
like this:

  version: 1
  autoPublish:
    - id: repo-3f2a1c9e4b7d
      kind: remote          # or folder: a glob such as ~/work/*
      match: github.com/acme/tools
      events: [pre-push]    # and/or post-commit; [] pauses the rule
      collectives: [11111111-1111-4111-8111-111111111111]
      since: 2026-01-31T09:00:00Z

Peasant writes since: the rule sends only sessions started after it. A rule
without one, such as a rule you write by hand, gets the time Peasant first reads
it. A paused rule has none, so a resumed rule starts when you resume it. If you
change match by hand, delete since too, so the rule starts again from then.

Folder globs name the repository root, with case-sensitive matching. '*' stays
within one segment, '**' spans depth, and '~' means home. A symlink in the
literal prefix is resolved. Remote patterns ignore case and '*' stays within
one segment; name subgroup depth explicitly, as host/group/*/*.

It prints one line naming who can read what the repository now publishes, from
every rule that covers it. A hook file Peasant did not write is never
changed: the rule is saved, the reason and the section to add by hand are
printed, and the command fails.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			return runVillageAuto(cmd, dir)
		},
	}
	addHookDirFlag(cmd, &dir)
	return cmd
}

func runVillageAuto(cmd *cobra.Command, dir string) error {
	ctx := cmd.Context()
	started := time.Now()
	if err := checkHookRedactionLevel(cmd); err != nil {
		return err
	}
	creds, err := auth.LoadCredentialsFrom(configDirOverride(cmd))
	if err != nil || creds == nil || !creds.IsValid() || creds.VillageURL == "" {
		return fmt.Errorf("village auto: this computer is not logged in to peasant online, so the collectives you published to last cannot be read; nothing was changed; run 'peasant village login', then retry")
	}
	git := &ingest.ExecGitResolver{}
	repo, err := autopublish.Resolve(ctx, git, dir, true)
	if err != nil {
		return fmt.Errorf("village auto: %w; nothing was changed; run it inside the repository, or pass --dir", err)
	}
	// A linked worktree runs its main repository's hooks, so the rule and the
	// hook are the main repository's; the rule covers every worktree of it.
	if repo.MainRoot != "" {
		repo.Root, repo.MainRoot = repo.MainRoot, ""
	}
	db, cleanup, err := openDB(cmd)
	if err != nil {
		return fmt.Errorf("village auto: %w; nothing was changed", err)
	}
	defer cleanup()
	recorded, err := autopublish.Recorded(ctx, db, git)
	if err != nil {
		return fmt.Errorf("village auto: %w; nothing was changed", err)
	}
	if !slices.ContainsFunc(recorded, func(r autopublish.Repository) bool { return r.Root == repo.Root }) {
		return fmt.Errorf("village auto: Peasant has recorded no session in %s yet, and it installs a hook only in a repository it has recorded; nothing was changed; open a session of this repository with /peasant or run 'peasant ingest', then retry", repo.Root)
	}
	client := village.NewVillageClient(creds.VillageURL, creds.APIKey, nil)
	collectives, err := lastPublishedCollectives(ctx, db, client, creds)
	if err != nil {
		return err
	}
	ids := make([]schema.VillageUUID, len(collectives))
	names := map[schema.VillageUUID]string{}
	for i, collective := range collectives {
		ids[i] = collective.CollectiveID
		names[collective.CollectiveID] = collective.Name
	}

	var rule autopublish.Rule
	var rules []autopublish.Rule
	rulesPath := autoPublishRulesPath(cmd)
	if err := autopublish.Update(rulesPath, func(existing []autopublish.Rule) ([]autopublish.Rule, error) {
		rules, rule = upsertRepositoryRule(existing, repo, ids)
		// A rule that does not cover the repository it was written for would
		// bind other repositories and not this one.
		if !rule.Covers(repo) {
			return nil, fmt.Errorf("the rule %s %q does not cover %s; nothing was changed; report this, with the repository path", rule.Kind, rule.Match, repo.Root)
		}
		return rules, nil
	}); err != nil {
		return fmt.Errorf("village auto: %w", err)
	}

	hooks := autopublish.Hooks{Lifecycle: githooks.New(githooks.NewExecGit()), Binding: hookBinding(cmd)}
	_, report, err := hooks.Install(ctx, rule, repo.Root, recorded)
	if err != nil {
		return fmt.Errorf("village auto: the rule is saved in %s, but its hooks were not installed: %w", rulesPath, err)
	}
	var blocked []githooks.Event
	for _, result := range report.Results {
		written := result.Outcome == githooks.OutcomeCreated || result.Outcome == githooks.OutcomeReplaced
		// A section added by hand to a hook Peasant does not manage already
		// uploads from that slot.
		if !written && !result.UploadsFromForeignFile() {
			blocked = append(blocked, result.Event)
		}
	}
	if len(blocked) > 0 {
		renderChangeReport(cmd.ErrOrStderr(), report)
		return fmt.Errorf("village auto: the rule is saved, but the %s hook was not installed in %s, so that event does not publish yet; follow the guidance printed above", joinEvents(blocked), repo.Root)
	}
	for _, result := range report.Results {
		renderHookWarnings(cmd.ErrOrStderr(), result.Warnings)
	}
	renderInstallEnvironmentNotices(cmd, report)

	decision := autopublish.Decide(rules, repo)
	readers := autoPublishPrivate
	if len(decision.Collectives) > 0 {
		readers = "to " + strings.Join(collectiveNames(ctx, client, decision.Collectives, names), ", ")
	}
	sessions := "the sessions you start from now on"
	for _, saved := range rules {
		if saved.ID == rule.ID && saved.Since.Before(started.Truncate(time.Millisecond)) {
			sessions = "the sessions started after " + saved.Since.Format(time.RFC3339)
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "peasant: this repo now publishes %s automatically on %s, %s · change it in settings\n",
		sessions, describeEvents(decision.Events), readers)
	return nil
}

// describeEvents names the git actions that publish, for the one-line answer.
func describeEvents(events []schema.AutoPublishEvent) string {
	commit, push := slices.Contains(events, schema.AutoPublishPostCommit), slices.Contains(events, schema.AutoPublishPrePush)
	switch {
	case commit && push:
		return "git commit and git push"
	case commit:
		return "git commit"
	default:
		return "git push"
	}
}

// collectiveNames names each collective: from the shares already read, else
// from the collectives the user belongs to, else by its identifier.
func collectiveNames(ctx context.Context, client *village.VillageClient, ids []schema.VillageUUID, known map[schema.VillageUUID]string) []string {
	missing := slices.ContainsFunc(ids, func(id schema.VillageUUID) bool { return known[id] == "" })
	if missing {
		if groups, err := client.ListCollectives(ctx); err == nil {
			for _, group := range groups {
				if known[group.ID] == "" {
					known[group.ID] = group.Name
				}
			}
		}
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = known[id]
		if names[i] == "" {
			names[i] = id.String()
		}
	}
	return names
}

// lastPublishedCollectives reads, from the village, the collectives that can
// read or wait to read the transcript this computer published last for the
// signed-in account, by name. None is an answer, not a failure: the rule then
// names none, and what it publishes is private to its owner.
func lastPublishedCollectives(ctx context.Context, db *store.Store, client *village.VillageClient, creds *auth.Credentials) ([]village.TranscriptShare, error) {
	latest, err := db.LatestPublication(ctx, creds.VillageURL, creds.UserID)
	if err != nil {
		return nil, fmt.Errorf("village auto: %w; nothing was changed", err)
	}
	if latest == nil {
		return nil, fmt.Errorf("village auto: you have not published a session from this computer yet, so there is no choice of readers to repeat; nothing was changed; publish one session, with or without a collective, then retry")
	}
	access, err := client.TranscriptAccess(ctx, latest.Receipt.TranscriptID)
	if err != nil {
		return nil, fmt.Errorf("village auto: the collectives of the transcript you published last could not be read from peasant online: %v; nothing was changed; check the connection and your login, then retry", err)
	}
	var collectives []village.TranscriptShare
	for _, share := range access.Shares {
		if share.Status == schema.VillageShareStatusApproved || share.Status == schema.VillageShareStatusPending {
			collectives = append(collectives, share)
		}
	}
	// By name, so the rule and the line read the same on every run.
	slices.SortFunc(collectives, func(a, b village.TranscriptShare) int {
		return strings.Compare(a.Name, b.Name)
	})
	return collectives, nil
}

// upsertRepositoryRule makes the rule for exactly this repository publish to
// the collectives on a push: its origin remote when it has one (the branch's
// upstream otherwise), else its folder. A rule with the same pattern is
// updated in place, so running the command again changes the collectives
// rather than adding a second rule.
func upsertRepositoryRule(rules []autopublish.Rule, repo autopublish.Repository, collectives []schema.VillageUUID) ([]autopublish.Rule, autopublish.Rule) {
	kind, match := schema.AutoPublishRuleFolder, autopublish.FolderMatch(repo.Root)
	for _, remote := range []string{repo.Origin, repo.Remote} {
		if bare := autopublish.RemoteMatch(remote); bare != "" {
			kind, match = schema.AutoPublishRuleRemote, bare
			break
		}
	}
	for i, rule := range rules {
		samePattern := rule.Match == match || (kind == schema.AutoPublishRuleRemote && strings.EqualFold(rule.Match, match))
		if rule.Kind == kind && samePattern {
			rules[i].Collectives = collectives
			if !slices.Contains(rule.Events, villageAutoEvent) {
				rules[i].Events = append(rules[i].Events, villageAutoEvent)
			}
			return rules, rules[i]
		}
	}
	sum := sha256.Sum256([]byte(string(kind) + "\x00" + match))
	id := "repo-" + hex.EncodeToString(sum[:6])
	// A rule edited since it was written keeps its identifier, so a new rule
	// for the old pattern takes the next free one.
	for n := 2; slices.ContainsFunc(rules, func(r autopublish.Rule) bool { return r.ID == id }); n++ {
		id = fmt.Sprintf("repo-%s-%d", hex.EncodeToString(sum[:6]), n)
	}
	rule := autopublish.Rule{ID: id, Kind: kind, Match: match, Events: []schema.AutoPublishEvent{villageAutoEvent}, Collectives: collectives}
	return append(rules, rule), rule
}
