## peasant export annotations

Export session annotations as JSONL

### Synopsis

Export session annotations as JSONL, one file per session.

Peasant hides keys and passwords, emails and phone numbers, and your username
in file paths, the way it does when you publish. People's names, project names
and git links stay. --unredacted writes the full text instead.

'peasant annotate import' reads these files. Use --unredacted when you move
your own annotations to another machine: hidden text can't be restored, so a
reason or an annotator name that holds an email comes back changed.

```
peasant export annotations [flags]
```

### Options

```
  -h, --help                       help for annotations
      --output-dir string          Directory to write exported annotation JSONL files (default ".")
      --session string             Single session ID whose annotations to export
      --session-from-file string   Path to a newline-delimited file of session IDs
      --unredacted                 Write the full text: keep keys, passwords, emails and your username in the export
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

* [peasant export](peasant_export.md)	 - Export session data, annotations, and schemas

