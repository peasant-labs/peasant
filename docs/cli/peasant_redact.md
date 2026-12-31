## peasant redact

Redact local transcripts

### Synopsis

Apply redaction to locally stored transcripts. Sessions already redacted at the current level are skipped unless content has changed (stale).

Peasant can also hide words of your own, such as the code name of a project.
Add them in the web dashboard (settings, redaction) or in config.yaml:

  redaction:
    custom_patterns:
      - id: code-name              # a name of your choice, used once
        category: project          # secrets, pii, paths or project
        pattern: "(?i)bluefinch"   # a regular expression (Go syntax)
        replacement: "<CODE_NAME>" # leave it empty to remove the match

They apply to what you publish from then on, not to what is already published.
They match text only, never what an image shows.

```
peasant redact [flags]
```

### Options

```
      --all                    Redact all sessions
      --dry-run                Show what would be redacted without modifying files
  -h, --help                   help for redact
      --json                   Output results as JSON
      --level string           Override redaction level (standard)
      --session strings        Session IDs to redact (repeatable)
      --sessions-from string   Read session ids from a file, or from standard input when the value is -. Accepts one id per line, a JSON array of ids, the JSON array that a --json listing prints, or a sessions review --json document, which gives only its clean sessions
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

