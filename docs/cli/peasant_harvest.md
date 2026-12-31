## peasant harvest

Harvest AI coding agent transcripts

### Synopsis

Discover, normalize, and store AI coding agent transcripts.
Use 'harvest logs' for file extraction only, or 'harvest index' for DB population only.

```
peasant harvest [flags]
```

### Options

```
      --all                     Process ALL sessions (clears filters, implies --force)
      --detect-commits          Detect and store git commits linked to each session (default true)
      --dry-run                 Show what would be processed without writing
      --force                   Force re-process sessions that match current filters
      --harness string          Alias for --source-harness
  -h, --help                    help for harvest
      --include-active          Deprecated compatibility flag; active sessions are processed by default (default true)
      --json                    Output as JSON instead of human-readable
      --no-related              Process only the named sessions. By default a session-scoped run also processes each named session's child sessions and its ancestors that are not recorded yet.
      --output string           Override output base path
      --profile-index           Print the run's timing profile (it is stored after every run either way)
      --project <folder>        harvest only this project's sessions. Use . for the folder you're in.
      --refresh-commits         For a named unchanged session, refresh its commit rows without re-extracting or re-indexing
      --session strings         Filter to specific session IDs (repeatable, comma-separated)
      --since string            Only sessions newer than this (positive Go duration (e.g. 30m, 1h30m), integer d, w, mo (months), y, YYYY-MM-DD (UTC), or RFC3339)
      --source-harness string   Limit discovery to one harness, using its configured or default path (antigravity-cli, claude-code, codex, cursor, opencode, pi, strike)
      --source-path string      Override source paths for the harness (replaces config, not additive)
      --verbose                 Show the full report, with file-level detail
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
* [peasant harvest index](peasant_harvest_index.md)	 - Populate database from existing peasant-sync/ files
* [peasant harvest logs](peasant_harvest_logs.md)	 - Extract transcripts to peasant-sync/ (no database)
* [peasant harvest verify](peasant_harvest_verify.md)	 - Verify database schema integrity

