## peasant village auto

Publish this repository's sessions on every git push, to the collectives you published to last

### Synopsis

Turn on auto-publish for one repository, in one step.

auto reads the collectives you published to last from village: the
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
printed, and the command fails.

```
peasant village auto [--dir <repo>] [flags]
```

### Options

```
      --dir string   Repository to act on (default: the working directory) (default ".")
  -h, --help         help for auto
```

### Options inherited from parent commands

```
      --config string       Path to config file (default "~/.config/peasant/config.yaml")
      --config-dir string   Override the config directory (default: $XDG_CONFIG_HOME or ~/.config); config lives under <config-dir>/peasant
      --data-dir string     Override the data directory (default: $XDG_DATA_HOME or ~/.local/share); the DB + peasant-sync live under <data-dir>/peasant
      --state-dir string    Override the state directory (default: $XDG_STATE_HOME or ~/.local/state); logs/PID live under <state-dir>/peasant
  -v, --version             Print the version
```

### SEE ALSO

* [peasant village](peasant_village.md)	 - Publish to village, and work with the transcripts there

