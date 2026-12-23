## peasant kickstart

Set peasant up, then import your first sessions

```
peasant kickstart [flags]
```

### Options

```
      --confirm    With --reset: skip the confirmation prompt (for scripts/CI)
  -h, --help       help for kickstart
      --port int   Port for the setup page in your browser (1-65535) (default 8690)
      --reset      Remove config, credentials, database, ingested data, and state (full reset); asks for confirmation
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

