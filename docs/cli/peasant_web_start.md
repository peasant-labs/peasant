## peasant web start

Open peasant in your browser

### Synopsis

Open peasant in your browser.

The server runs in this terminal until you press ctrl+c. With --background it
keeps running after the command returns, and "peasant web stop" stops it.

```
peasant web start [flags]
```

### Options

```
      --background               Keep the server running after this command returns; stop it with 'peasant web stop'
      --dev                      Dev mode: proxy to the Next.js dev server
      --experimental             Advertise the code-map navigation capability; the local app currently keeps the code map reachable by URL only, so the header and palette do not change
  -h, --help                     help for start
      --mock-data-store string   Use mock data store (comma-separated: web,tui,api or dashboard,sessions,trends,metrics,qualitySessions)
      --no-browser               Do not open the browser
      --port int                 Port to listen on (1-65535) (default 8690)
      --verbose                  Enable verbose logging (debug level)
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

* [peasant web](peasant_web.md)	 - Open peasant in your browser, or stop it

