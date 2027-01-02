## peasant village delete

Delete one of your transcripts from village for good

### Synopsis

Delete one of your own transcripts from village for good. This cannot be
undone. The copy on this computer stays, and anyone who already downloaded a copy
keeps it.

The command always asks first. It shows the title, who can read the transcript now,
and how many subagent transcripts go with it. If it cannot count them, it deletes
nothing.

With --json or without a terminal it cannot ask. It then deletes nothing, shows
what it would delete, and prints the command to run after the person has said yes to
deleting this transcript. An agent must ask the person first. The code in that
command stands for exactly what was shown. If the title, the readers or the
subagent transcripts have changed since, it deletes nothing.

To take a transcript out of a collective and keep it online, use
'peasant village unshare'.

```
peasant village delete <transcript-uuid|url> [flags]
```

### Options

```
      --confirm string   The code this command showed for the transcript, given after the person has said yes to deleting it
  -h, --help             help for delete
      --json             Print one JSON document on stdout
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

