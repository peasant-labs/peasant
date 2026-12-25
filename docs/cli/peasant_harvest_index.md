## peasant harvest index

Populate database from existing peasant-sync/ files

### Synopsis

Read transcripts already in peasant-sync/ and populate the SQLite analytics database (indexing, metrics, annotations).
By default, select sessions with stale indexer revisions. Use --source-harness, --session, and --since to narrow the selection, or --force to re-process matching current sessions.
Use --all to rebuild a lost or damaged database from the files in peasant-sync/. --all clears these filters and implies --force. Saved discovery selection does not restrict stored-session maintenance. No --source-path is required.

```
peasant harvest index [flags]
```

### Options

```
      --all                     Process ALL sessions (clears filters, implies --force; rebuilds a lost database from peasant-sync/)
      --detect-commits          Detect and store git commits linked to each session (default true)
      --dry-run                 Show what would be processed without writing
      --force                   Force re-process sessions that match current filters
      --harness string          Alias for --source-harness
  -h, --help                    help for index
      --json                    Output as JSON instead of human-readable
      --no-related              Process only the named sessions. By default a session-scoped run also processes each named session's child sessions and its ancestors that are not recorded yet.
      --output string           Override output base path
      --profile-index           Print the run's timing profile (it is stored after every run either way)
      --session strings         Filter to specific session IDs (repeatable, comma-separated)
      --since string            Only sessions newer than this (positive Go duration (e.g. 30m, 1h30m), integer d, w, mo (months), y, YYYY-MM-DD (UTC), or RFC3339)
      --source-harness string   Filter stored sessions by harness (antigravity-cli, claude-code, codex, cursor, opencode, pi, strike; cleared by --all)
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

* [peasant harvest](peasant_harvest.md)	 - Harvest AI coding agent transcripts

