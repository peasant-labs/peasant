## peasant annotate list

List annotations for a session

### Synopsis

List annotations for a session

Output is local and is not redacted, as with sessions context.

```
peasant annotate list <session-id> [flags]
```

### Options

```
  -h, --help   help for list
      --json   Output as one JSON document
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

* [peasant annotate](peasant_annotate.md)	 - Manage session and project annotations

