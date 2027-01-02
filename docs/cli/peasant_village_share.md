## peasant village share

Offer transcripts you already published to a collective

### Synopsis

Offer owned, already-published transcripts to one or more collectives.

Name a transcript by its UUID or page URL, or a local session by --session or
--sessions-from, which resolve through the publication receipt on this computer.
Its members can read a transcript the collective accepts, and a curated
collective holds it for its owner's approval.

The command asks once before it shares. --yes confirms in advance. Without --yes,
--json or a run with no terminal is refused and shares nothing. --dry-run never
asks and sends no change.

It uploads nothing, changes no visibility or license, reads no auto-publish rule,
and takes nothing back. A collective that already has a share of the transcript,
live, rejected or taken back, is skipped and not asked again.

```
peasant village share [<transcript-uuid|url>]... [flags]
```

### Options

```
      --collective stringArray   Offer each transcript to this collective: a name, UUID or page URL (repeatable; required)
      --dry-run                  Print the plan: read each transcript's visibility and share history, ask nothing and send no change
  -h, --help                     help for share
      --json                     Print one JSON document on stdout
      --session stringArray      Share the transcript this local session was published as (repeatable)
      --sessions-from string     Read session ids from a file, or from standard input when the value is -. Accepts one id per line, a JSON array of ids, the JSON array that a --json listing prints, or a sessions review --json document, which gives only its clean sessions
  -y, --yes                      Share without asking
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

