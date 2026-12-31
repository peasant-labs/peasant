## peasant sessions suggest

Let an agent read a session and suggest what to redact

### Synopsis

Let an agent read a session before you publish it, and suggest what to redact.

Without --from, the command prints instructions and the session as it would be
published now, with a mark in place of each possible password and each image.
With --from, it takes the suggestions.

A suggestion changes nothing. You see each one when you review the session, and
you decide. Nothing is sent. Any agent that can run a command can use it.

```
peasant sessions suggest [flags]
```

### Examples

```
  peasant sessions suggest --session <id>
  peasant sessions suggest --session <id> --from suggestions.json
  peasant sessions suggest --session <id> --from - < suggestions.json
```

### Options

```
      --agent string     Name of the agent, shown beside its suggestions, such as codex
      --from string      File with the suggestions, or - for standard input
  -h, --help             help for suggest
      --json             Output one JSON document
      --session string   Session to read (required)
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

