## peasant

Developer observability for AI coding agent sessions

```
peasant [flags]
```

### Options

```
      --config string       Path to config file (default "~/.config/peasant/config.yaml")
      --config-dir string   Override the config directory (default: $XDG_CONFIG_HOME or ~/.config); config lives under <config-dir>/peasant
      --data-dir string     Override the data directory (default: $XDG_DATA_HOME or ~/.local/share); the DB + peasant-sync live under <data-dir>/peasant
  -h, --help                help for peasant
      --state-dir string    Override the state directory (default: $XDG_STATE_HOME or ~/.local/state); logs/PID live under <state-dir>/peasant
  -v, --version             Print the version
```

### SEE ALSO

* [peasant annotate](peasant_annotate.md)	 - Manage session and project annotations
* [peasant completion](peasant_completion.md)	 - Generate the autocompletion script for the specified shell
* [peasant config](peasant_config.md)	 - Edit peasant configuration
* [peasant export](peasant_export.md)	 - Export session data, annotations, and schemas
* [peasant harvest](peasant_harvest.md)	 - Harvest AI coding agent transcripts
* [peasant kickstart](peasant_kickstart.md)	 - Set peasant up, then import your first sessions
* [peasant layout](peasant_layout.md)	 - Describe and capture the storage layout of tools Peasant does not ingest yet
* [peasant metrics](peasant_metrics.md)	 - Manage session metrics
* [peasant migrate](peasant_migrate.md)	 - Upgrade the store schema, then convert file-backed sessions to the harmonized content model
* [peasant models](peasant_models.md)	 - Manage model reference data
* [peasant open](peasant_open.md)	 - Open the current session's transcript in the web dashboard
* [peasant prune](peasant_prune.md)	 - Remove sessions from local store and database
* [peasant reclaim](peasant_reclaim.md)	 - Reclaim superseded managed generations (rows and blob directories)
* [peasant redact](peasant_redact.md)	 - Redact local transcripts
* [peasant service](peasant_service.md)	 - Run harvest on a schedule with a systemd user timer (Linux)
* [peasant sessions](peasant_sessions.md)	 - Manage sessions
* [peasant upgrade](peasant_upgrade.md)	 - Upgrade Peasant
* [peasant user](peasant_user.md)	 - Inspect the local owner and claim local sessions
* [peasant version](peasant_version.md)	 - Print the version
* [peasant village](peasant_village.md)	 - Publish to village, and work with the transcripts there
* [peasant web](peasant_web.md)	 - Open peasant in your browser, or stop it


### Scripts and agents

[The CLI contract](../cli-contract.md) describes what every command promises a
program that drives it: one JSON document on stdout with --json, warnings
inside that document, --sessions-from, prompts, and exit statuses.
