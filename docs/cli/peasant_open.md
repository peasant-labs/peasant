## peasant open

Record one session and open its transcript in the web dashboard

### Synopsis

Record one session and open its transcript in the local web dashboard.

open harvests the session with commit detection, starts the web dashboard when it is not running, checks that the dashboard serves the session, opens the transcript in the browser, and prints two lines on stdout:

  peasant: opened "<title>" · not published
  http://localhost:8690/projects/<project-hash>/<session-id>

The state reads "published" when the store holds a publication receipt for the session. open opens the browser itself, so a caller must not open the address again.

A failed step prints one line on stderr and exits 1:

  peasant: <step> failed: <reason>; fix: <action>

The steps are "session check", "harvest", "session lookup", "dashboard start" and "dashboard check". open never opens the dashboard root in place of the session.

Ctrl-C (SIGINT) or SIGTERM cancels open: the step it interrupts, including the wait for a dashboard open started, fails with a reason that says it was canceled, not timed out. A dashboard open started keeps running in the background with its PID file, so `peasant web stop` can stop it.

With --hook, open prints the Claude Code hook response {"continue":false,"stopReason":"..."} as one line on stdout instead, with the same lines in stopReason, writes nothing to stderr, and exits 0 on every outcome of the run. A flag or argument error, such as an extra argument, stops the command before it runs: it exits 1 with the usage on stderr, as for every command.

```
peasant open [flags]
```

### Options

```
  -h, --help             help for open
      --hook             Print the Claude Code hook response JSON instead of plain lines, and exit 0 on every outcome of the run (a flag error still exits 1)
      --no-related       Process only the named sessions. By default a session-scoped run also processes each named session's child sessions and its ancestors that are not recorded yet.
      --port int         Port of the web dashboard (1-65535) (default 8690)
      --session string   ID of the session to record and open (required)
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

