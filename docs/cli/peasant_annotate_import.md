## peasant annotate import

Import annotations from JSONL files

### Synopsis

Import annotations from JSONL files produced by 'peasant export annotations'.

Each line in the JSONL file must be a valid ExportedAnnotation record.
Invalid records are skipped with a warning; valid records are imported.

An export hides secrets, emails and username paths, and an import can't
restore them. To move your own annotations to another machine, export them
with 'peasant export annotations --unredacted'.

```
peasant annotate import [flags]
```

### Options

```
      --from-dir string    Path to directory containing *--annotations.jsonl files
      --from-file string   Path to JSONL file to import
  -h, --help               help for import
      --model-id string    Model ID for agent annotators (e.g. claude-opus-4-6)
      --provider string    Provider key for agent annotators (e.g. anthropic)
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

* [peasant annotate](peasant_annotate.md)	 - Manage session and project annotations

