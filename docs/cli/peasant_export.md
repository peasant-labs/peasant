## peasant export

Export session data, annotations, and schemas

### Synopsis

Export session data, annotations, and schemas.

Peasant hides keys and passwords, emails and phone numbers, and your username
in file paths, the way it does when you publish. People's names, project names
and git links stay. --unredacted writes the full text instead.

```
peasant export [flags]
```

### Options

```
  -h, --help   help for export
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

* [peasant](peasant.md)	 - Developer observability for AI coding agent sessions
* [peasant export annotations](peasant_export_annotations.md)	 - Export session annotations as JSONL
* [peasant export friction](peasant_export_friction.md)	 - Export friction episode annotations as CSV or JSON
* [peasant export schema](peasant_export_schema.md)	 - Export annotation types as structured schema configs
* [peasant export sessions](peasant_export_sessions.md)	 - Export session transcripts as JSON

