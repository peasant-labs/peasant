## peasant village transcripts pull

Pull one transcript, or a collective's transcripts, from peasant online (login required)

### Synopsis

Pull one transcript (and the annotations authored on it), or every transcript an
accessible collective holds, from peasant online into the local
village-pulls/ namespace and the pulled-transcripts index. Pulled data is foreign
and one-way: it never enters ingest, analytics, or your annotate-push candidate
set.

Choose exactly one selection. A transcript reference is its UUID or a pasted
peasant online web URL. --collective names a server-visible collective by its exact
name, UUID, or selected peasant online's /collectives/<uuid> or legacy /groups/<uuid>
page URL. Full installation base paths must match. It is repeatable, and several
values pull the union, each transcript once. A collective holds the transcripts
offered to it and approved, so a transcript the caller owns but never shared with
a listed collective is not part of the selection. --user keeps only the
transcripts one peasant online account contributed: combine it with --collective for a
single collective, or pass it alone to span every collective the caller can pull
from.

A bulk pull reads its transcripts with bounded parallelism: --concurrency (1 to
8, default 4) bounds how many content reads are in flight at once, and 1 reads
serially in listed order. Above 1, per-transcript human lines print as each read
finishes while the closing summary and --json keep listed order. The connection
pool grows with --concurrency, so the reads it allows never queue behind the
pool. The schedule never changes the outcome — the same transcripts land, with
the same counts and exit code — it only overlaps the reads. A failure in one
transcript never stops the others.

An explicit live collective selection is recorded as a local tracking preference
after all references resolve and its required listing succeeds, even when empty.
It does not join, publish, or grant access. Bare --user keeps existing membership
discovery. Dry runs do not add tracking or new metadata auth/detail requests.

--dry-run reports what WOULD be pulled (and why / why-not) without writing
anything. After successful content, optional viewer-disclosed collective metadata
is refreshed separately, including when the content is already current. A
metadata failure warns on stderr without changing successful content's exit code;
--json retains the content envelope and adds associationMetadata with its true
observation state and date. Content authorization and negotiation still must
succeed. Dry runs do not refresh metadata.

```
peasant village transcripts pull [<uuid|url>] [--collective <ref>]... [flags]
```

### Options

```
      --collective stringArray   Pull every transcript a collective holds (a name, its UUID, or its /groups/<uuid> page URL). Repeatable; several values pull the union, each transcript once
      --concurrency int          Bound how many transcript content reads a bulk pull (--collective/--user) runs in parallel (1 to 8); 1 reads serially in listed order (default 4)
      --dry-run                  Report what would be pulled without writing anything
      --force                    Re-download and rewrite even when the local copy matches the served blob
  -h, --help                     help for pull
      --json                     Output as JSON instead of human-readable
      --profile-output string    Write a local JSON v1 pull profile to this file (local diagnostic only, mode 0600). Parent directory must exist. Enables profiling; prints path and bottleneck hints to stderr unless --quiet. Works with --json and --timing.
      --profile-trace string     Write an optional JSONL trace of profile events to this file (mode 0600). Requires --profile-output and a distinct regular-file destination with an existing parent. JSON records an opaque trace reference, not the path; the actual path is printed to stderr unless --quiet.
      --quiet                    Suppress the summary; print only errors and a final result line
      --timing                   Measure and report per-stage pull timing (negotiation, listing, skip-gate, per-transcript stages) to stderr, plus a per-run JSONL log under the state dir. Off by default.
      --user string              Keep only the transcripts contributed by this peasant online account. Combine with --collective for one collective; alone, it spans every collective you can pull from
      --verbose                  Show extra pull detail (peasant online host, pull directory, served-blob hash)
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

* [peasant village transcripts](peasant_village_transcripts.md)	 - Pull, list, and view transcripts from peasant online

