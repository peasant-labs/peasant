## peasant village unshare

Take your transcripts out of a collective

### Synopsis

Take your own transcripts out of one or more collectives, or out of all of them.

Name a transcript by its UUID or page URL, or a local session by --session or
--sessions-from, and a collective by its name, UUID or page URL, as in
'peasant village share'.

The subagent transcripts of a transcript leave the same collectives with it, also
when the transcript itself is no longer there. With --all-collectives they leave
every collective they are in. If they cannot be counted, nothing is changed.

The command does not ask first. When a transcript leaves its last collective, only
you can read it. A public transcript stays public. The command says who can read
each transcript afterwards. Anyone who already downloaded a copy keeps it. To share
a transcript with the same collective again, use its page on village.

```
peasant village unshare [<transcript-uuid|url>]... [flags]
```

### Options

```
      --all-collectives          Take each transcript out of every collective that has it
      --collective stringArray   Take each transcript out of this collective: a name, UUID or page URL (repeatable)
  -h, --help                     help for unshare
      --json                     Print one JSON document on stdout
      --session stringArray      Unshare the transcript this local session was published as (repeatable)
      --sessions-from string     Read session ids from a file, or from standard input when the value is -. Accepts one id per line, a JSON array of ids, the JSON array that a --json listing prints, or a sessions review --json document, which gives only its clean sessions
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

