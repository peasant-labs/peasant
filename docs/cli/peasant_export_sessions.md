## peasant export sessions

Export session transcripts as JSON

### Synopsis

Export session transcripts as JSON files with full turn content.

Each session uses a coherent snapshot of stored input and indexed coordinates,
producing a JSON envelope with full content. Stale or unproven inputs are refused.

A session that keeps a newer incomplete attempt beside its last-good generation
is refused by default: the newer attempt is never exported as the session, and
the last-good content is not leaked past the refusal. Pass --last-good to export
the last-good full authority explicitly.

Requires either --session for a single session or --sessions-from for a batch.
--sessions-from reads a file, or standard input when the value is -, holding one
id per line or the JSON array that 'peasant sessions list --json' prints.

With --json, stdout holds one JSON document: the sessions exported, the refusal
count by reason, and a warnings array naming every session that was refused. A
refused session is also reported on stderr with the reason stored for it and the
command that repairs it, and a run over more than one session ends with a
one-line summary on stderr: exported, refused, and why.

The command exits 1 when it refuses any session. The sessions it did export
stay written.

With --stdout and --session, the one session's transcript is written to stdout
instead of a file: the same JSON document the file would hold, followed by a
newline, and nothing else. No file or directory is created. The document is
built and checked in full before the first byte is written, so a refused,
stale, incomplete, or missing session writes nothing to stdout; its reason and
repair go to stderr and the command exits 1. Only a failure to write stdout
itself, such as a closed pipe, can leave a partial document, and it also exits
1, so treat stdout as a transcript only when the command exits 0. --stdout
cannot be combined with --sessions-from, --output-dir, or --json.

The instruction and memory files your agent loaded by itself, such as CLAUDE.md,
are left out unless you include them with --instructions include or --memory
include. `peasant config --help` shows how to set that for every transcript.

Peasant hides keys and passwords, emails and phone numbers, and your username
in file paths, the way it does when you publish. People's names, project names
and git links stay. --unredacted writes the full text instead.

```
peasant export sessions [flags]
```

### Options

```
  -h, --help                   help for sessions
      --instructions string    include or leave-out: the instruction files your agent loaded, such as CLAUDE.md and AGENTS.md
      --json                   Print one JSON document of the exported sessions and warnings on stdout
      --last-good              Export the last-good full transcript when a newer incomplete attempt is kept beside it. Without it such a session is refused rather than exporting the incomplete attempt; the store resolves the last-good authority server-side, so no session or generation identifier is accepted
      --memory string          include or leave-out: the memory files your agent loaded
      --output-dir string      Directory to write exported session JSON files (default ".")
      --session string         Single session ID to export
      --sessions-from string   Read session ids from a file, or from standard input when the value is -. Accepts one id per line, a JSON array of ids, the JSON array that a --json listing prints, or a sessions review --json document, which gives only its clean sessions
      --stdout                 Write the one --session transcript JSON document to stdout instead of a file; nothing else is written to stdout
      --unredacted             Write the full text: keep keys, passwords, emails and your username in the export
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

* [peasant export](peasant_export.md)	 - Export session data, annotations, and schemas

