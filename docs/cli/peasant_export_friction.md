## peasant export friction

Export friction episode annotations as CSV or JSON

### Synopsis

Export friction episode annotations as CSV or JSON.

Peasant hides keys and passwords, emails and phone numbers, and your username
in file paths, the way it does when you publish. People's names, project names
and git links stay. --unredacted writes the full text instead.

```
peasant export friction [flags]
```

### Options

```
      --annotator string   Filter by annotator name (e.g., 'llm-judge:claude-opus-4-6', 'human-cli')
  -h, --help               help for friction
      --json               Output as JSON instead of CSV
      --paired             Pair human and agent annotations per session for agreement analysis
      --session string     Filter to a specific session ID
      --summary            Output per-session summary instead of per-episode detail
      --unredacted         Write the full text: keep keys, passwords, emails and your username in the export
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

