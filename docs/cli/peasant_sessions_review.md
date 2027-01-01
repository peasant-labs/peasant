## peasant sessions review

Check what publishing a session would show, before you publish it

### Synopsis

Check what publishing would send for each named session, and show three things:
what Peasant hides for you, what needs your decision, and what nobody checked.

The check builds the same data a publish sends, tool results and details
included, and reads that. Nothing is written and nothing is sent. A session's
subagent sessions are checked with it, because they are published with it.

Your decision is needed for images that tools returned, possible passwords and
keys, password or key files a tool showed, other people's email addresses, links
that anyone holding them can open, and other possible leftovers. The check shows
a masked preview, never the text itself. The same value in many turns is one
item. Images you attached to a message are not published.

Names, places, faces, private talk and text inside images are not checked. Read
the session, or ask your agent to, before you publish it.

Some matches are routine: they also hit ordinary git, go and build output, so
they are advisory and need no decision. --details lists them with every other
item and its turns. They come from these rules: residue_base64_long,
residue_hex_long, residue_go_import_path, residue_git_branch_output,
residue_git_remote_ssh and residue_git_remote_https. Every other finding makes a
session's status findings. An image alone does not.

Exit status: 0 every session is clean, 4 at least one has findings and none
failed, 1 at least one cannot be published or could not be checked.

```
peasant sessions review [flags]
```

### Examples

```
  peasant sessions review --session <id>
  peasant sessions review --session <id> --details
  peasant sessions list --json | peasant sessions review --sessions-from - --json
```

### Options

```
      --details                   List every item with its turns, routine matches included
  -h, --help                      help for review
      --json                      Output one JSON document
      --level string              Override redaction level (standard)
      --owner-email stringArray   An address that counts as yours, beside your git identity (repeatable)
      --session stringArray       Session to review (repeatable)
      --sessions-from string      Read session ids from a file, or from standard input when the value is -. Accepts one id per line, a JSON array of ids, the JSON array that a --json listing prints, or a sessions review --json document, which gives only its clean sessions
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

