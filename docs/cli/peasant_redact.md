## peasant redact

Find what to redact in saved sessions

### Synopsis

Find the keys, passwords, emails and other details to redact in saved sessions, and store a list of where they are. The sessions on this computer are not changed.

You never have to run this. Peasant redacts what you publish or export in any case.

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
      --all                    Read all saved sessions
      --dry-run                Count the details and store nothing
  -h, --help                   help for redact
      --json                   Output results as JSON
      --level string           Override redaction level (standard)
      --session strings        Session to read (repeatable)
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

