## peasant sessions grep

Search entries across sessions

### Synopsis

Search the stored entries of many sessions for a literal string or a Go
regular expression, and print each match with its session id, entry index, role,
depth and a bounded snippet.

The search covers entry content, tool input and tool output, in main sessions and
subagent sessions alike. The default is a case-sensitive literal match. --regexp
selects RE2 syntax, which has no backtracking blow-up, so a pattern cannot hang
the command. Each field of an entry reports its first match.

A session's text is searched whole when its capture holds it whole. A session
that holds only bounded previews is searched as stored and gets the warning
capture_bounded, so a match past the preview cannot be found.

This command prints text from the store and does not redact it. The output is
local and is as sensitive as sessions context. It reads the store only, and it
does not search session files on disk.

--sessions-from limits the search to a list of sessions and intersects with
--project, --since, --until and --harness. It cannot be combined with --session.

```
peasant sessions grep <pattern> [flags]
```

### Options

```
      --entry-type strings     Only search these entry types (text, tool_use, tool_result, thinking, system, error, result)
      --harness string         Filter by harness (claude-code, gemini-cli, codex, opencode)
  -h, --help                   help for grep
      --ignore-case            Match without regard to case
      --json                   Output as one JSON document
      --max-matches int        Stop after this many matches (0 = no limit) (default 100)
      --max-per-session int    Keep at most this many matches per session (0 = no limit) (default 10)
      --project string         Filter by project name (matches git remote URL or directory basename)
      --regexp                 Treat the pattern as a Go (RE2) regular expression
      --role strings           Only search these roles (user, assistant, tool, system)
      --session string         Search one session id
      --sessions-from string   Read session ids from a file, or from standard input when the value is -. Accepts one id per line, a JSON array of ids, the JSON array that a --json listing prints, or a sessions review --json document, which gives only its clean sessions
      --since string           Search sessions starting after this date (e.g. 7d, 24h, 2026-01-01)
      --snippet-chars int      Characters of text in each snippet, around the match (1 to 2000) (default 200)
      --until string           Search sessions starting before this date (e.g. 7d, 24h, 2026-01-01)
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

* [peasant sessions](peasant_sessions.md)	 - Manage sessions

