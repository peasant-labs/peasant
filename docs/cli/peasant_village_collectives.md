## peasant village collectives

Inspect saved collective metadata and explicit tracking

```
peasant village collectives [flags]
```

### Options

```
  -h, --help   help for collectives
      --json   Output the Local API JSON envelope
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

* [peasant village](peasant_village.md)	 - Publish to village, and work with the transcripts there
* [peasant village collectives fetch](peasant_village_collectives_fetch.md)	 - Fetch metadata only; independently install complete catalog, history and disclosed associations
* [peasant village collectives list](peasant_village_collectives_list.md)	 - List saved relevant collectives offline (no network or login)
* [peasant village collectives track](peasant_village_collectives_track.md)	 - Verify visibility online, then save explicit tracking (does not join or publish)
* [peasant village collectives untrack](peasant_village_collectives_untrack.md)	 - Remove explicit tracking offline using the saved account (does not leave a collective)

