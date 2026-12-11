# Antigravity

Antigravity ships as two products. Each keeps its own store under `~/.gemini`, and each has a
layout definition in `internal/harnesslayout`:

| Product | Tool | Harness | Root | Status |
| --- | --- | --- | --- | --- |
| the command-line agent, `agy` | `antigravity-cli` | `antigravity-cli` | `{home}/.gemini/antigravity-cli` | harvestable (`peasant harvest --harness antigravity-cli`) |
| the desktop application | `antigravity-ide` | `antigravity-ide` | `{home}/.gemini/antigravity` | layout-only (not ingested) |

Peasant ingests `antigravity-cli` (discovering sessions under `brain/<uuid>/.system_generated/logs/`
with `annotations/<id>.pbtxt` fallback discovery titles in `DiscoveredSession.Title`, linking
subagents from `.system_generated/subagents/*.json`, enriching non-prose metadata via optional
`conversation_summaries.db`, indexing JSONL transcripts through the canonical store with private
`subagentDescriptor.role` evidence stripped on outbound publication, and deriving stored session
titles through `metrics.Engine` and `redact`). `antigravity-ide` remains layout-only: `peasant harvest --harness
antigravity-ide` is refused as a known harness without a harvester, and a layout capture records
roots, shape, and metadata only. The evidence for the split is in
[polyrepo#77](https://github.com/peasant-labs/polyrepo/issues/77).

## Observed on

Linux x86_64, `antigravity-hub` 2.29.0 (binary `antigravity`) and `antigravity-cli` 1.5.3
(binary `agy`), both packaged by `numtide/llm-agents.nix`, two sessions per product. The roots
are home-relative and are declared for every operating system. macOS and Windows are
unverified. Antigravity does not document these formats, so expect drift between releases.

## One core, two products

Both products write the same per-session tree. The two layouts share one probe core,
`internal/harnesslayout/antigravity_core.go`; `antigravity_cli.go` and `antigravity_ide.go`
each declare what only that product writes.

```
<root>/
├── conversations/<id>.db                  conversation body, SQLite (also -wal, -shm)
├── brain/<id>/
│   ├── .system_generated/
│   │   ├── logs/transcript.jsonl          one record per step
│   │   ├── logs/transcript_full.jsonl
│   │   ├── logs/chunks/<log>/<n>.jsonl    the logs, cut into chunks
│   │   ├── steps/<n>/output.txt           output of one step
│   │   ├── subagents/<agent>.json         CLI subagent descriptor
│   │   └── messages/                      desktop application only
│   ├── .user_uploaded/                    not captured
│   └── scratch/                           not captured
├── annotations/<id>.pbtxt                 protobuf text with the title
├── presence/<id>.lock
├── conversation_summaries.db              conversation index, SQLite
└── crashes/crash_<n>.log
```

Entries at the root that only one product writes:

| Product | Root entries | Per-session extras |
| --- | --- | --- |
| `antigravity-cli` | `history.jsonl`, `implicit/*.pb`, `knowledge/`, `log/`, `persistent_terminals/`, `settings.json`, `jetski_state.pbtxt`, `jetbox_summaries_proto.pb` | none |
| `antigravity-ide` | `daemon/hub_*.json`, `antigravity_state.pbtxt`, `agyhub_summaries_proto.pb` | `brain/<id>/.system_generated/messages/` |

`daemon/hub_<pid>.json` exists only while a hub process runs.

## Sessions

A session of a tool is a conversation whose body, `conversations/<id>.db`, or whose
`brain/<id>/` directory is under that tool's root. The conversation index is not a source of
sessions: each product's `conversation_summaries.db` lists the conversations of **both**
products (the desktop application tags the agent's rows with
`source = CORTEX_TRAJECTORY_SOURCE_CLI`). An index row with no body under the root is the
other product's conversation. So each conversation is captured once, by the tool whose root
holds its body, with that tool's harness. A missing root, an empty root, and a root with an
index and no bodies each give zero sessions and no error. `-wal` and `-shm` files are not
sessions.

## What a capture records

| Artifact | Format | What the capture records |
| --- | --- | --- |
| `conversation-body` | SQLite | table and column names as field paths `$.<table>.<column>` with the JSON type of the column's affinity; kinds `rows:<table>` (row count per table), `step_type:<n>` and `status:<n>` (census of `steps`) |
| `transcript-log`, `transcript-full-log` | JSONL | field paths and JSON types; record kinds `<type>/<source>` |
| `transcript-chunks`, `step-output`, `presence-lock`, `crash-logs`, `*.pb`, `knowledge`, `cli-logs`, `persistent-terminals`, `undelivered-messages` | files | file count and total size in `bytes`; the files are never opened |
| `annotation`, `cli-state`, `ide-state` | protobuf text | field paths and scalar types; never a value |
| `prompt-history`, `cli-settings`, `daemon-hub`, `agent-messages` | JSON, JSONL | field paths and JSON types |
| `conversation-index` | SQLite | this session's row only: `step_count` (kind `step_count`), `last_modified_time`, `workspace_uris`, `source` (kind `source:<value>`), and the type of `project_id` |

Object keys that are data, such as the message identifiers that key `read.json`, are recorded
as `*`. Metadata: `UserTurns` counts `USER_INPUT` records of `transcript.jsonl`,
`AssistantMsgs` counts `PLANNER_RESPONSE` records, `ToolCalls` counts `tool_calls` entries, and
the time range comes from `created_at` and the index's `last_modified_time`. `ProjectPath` is
the first file URI of `workspace_uris`; the default report removes it, as it removes every
path. `Title` is never set: an Antigravity title is derived from conversation text.

The chunk files cut the logs by size, so a record can start in one chunk and end in the next,
and a fragment can even decode as JSON of the wrong type. The chunks are therefore counted and
sized, never read; `transcript.jsonl` and `transcript_full.jsonl` carry the shape.

## The SQLite read guard

The conversation bodies and the index hold conversation text in named columns and in the
full-text tables. For layout captures, `antigravityOpen` (`internal/harnesslayout/antigravity_core.go`)
opens SQLite read-only with a busy timeout and installs a SQLite authorizer before it returns the
connection:

- A read of an entry on the deny list makes SQLite reject the whole statement
  (`SQLITE_DENY`). The guard never substitutes `NULL` (`SQLITE_IGNORE`), which would hide the
  read. The list is `antigravityDeniedReads` in `antigravity_core.go`; the fixture
  [`antigravity_denied_reads.yaml`](../../internal/harnesslayout/testdata/antigravity_denied_reads.yaml)
  holds the same set, one refused statement per entry, and the test requires the two to be
  equal.
- On a conversation body, every column whose declared type is BLOB is refused as well, so a
  blob column that a later product version adds is refused without a code change. This rule
  applies to bodies only.
- No query uses `SELECT *`; one would touch a refused column and fail.

A refused statement fails with an error that names the table and the column, says the column
can hold conversation text, and says the fix: remove the column from the query, not from the
guard. The capture of that session then fails and is listed under `failures`. A read of the
full-text table is refused at the first read its module makes while the statement is prepared,
which is `conversations_fts_config`.

### Ingest enrichment guard (`internal/antigravitydb`)

During `antigravity-cli` discovery and metadata extraction, `internal/antigravitydb` provides
bounded read-only enrichment from `conversation_summaries.db` without exposing prose or
full-text index content:

- `OpenConn` constructs a `net/url.URL` `file:` URI with `mode=ro&immutable=1` and opens via
  `sqlite.OpenReadOnly | sqlite.OpenURI | sqlite.OpenPrivateCache` with busy timeout support.
- After opening, `OpenConn` sets and verifies `PRAGMA query_only = ON` and installs a
  deny-by-default `sqlite.Authorizer` (`authorizeSQLite`) scoped to `main`:
  - Only `OpSelect`, `OpFunction`, `PRAGMA query_only`, `PRAGMA table_info` (on
    `conversation_summaries`), `sqlite_master` / `sqlite_schema` inspection (`name`, `type`,
    `sql`), and five non-prose `conversation_summaries` columns (`conversation_id`,
    `workspace_uris`, `parent_conversation_id`, `agent_name`, `last_modified_time`) are allowed.
  - Reads of `title`, `preview`, `raw_summary`, `conversations_fts*` full-text tables, writes,
    DDL, attached databases, and unapproved pragmas are denied (`sqlite.AuthResultDeny` /
    `SQLITE_DENY`).
- `AntigravityCLIAdapter` skips opening `conversation_summaries.db` when the file is absent on
  `a.fs`, while `OpenReader` returns an error if called on a missing path and `OpenReader` /
  `Lookup` degrade gracefully when the `conversation_summaries` table is absent or omits optional
  metadata columns discovered via `PRAGMA table_info`.

### Title resolution

Title resolution has two distinct stages:

- **Discovery (`AntigravityCLIAdapter.Discover` / `DiscoverSessionAt` via `buildSession`):** populates
  `DiscoveredSession.Title` from `USER_INPUT` text, falling back to `annotations/<id>.pbtxt` when
  transcript text is empty, and for subagent sessions prefers non-whitespace
  `subagentDescriptor.role` from `brain/<parent>/.system_generated/subagents/<child>.json` (while
  populating `DiscoveredSession.DebugPaths` for managed snapshotting).
- **Snapshot, indexing, and metrics (`Pipeline` + `AntigravityCLIIndexer` + `metrics.Engine`):** the
  ingest pipeline snapshots `DebugPaths` into `<sessionDir>/debug/<child>.json` so snapshot-only
  re-indexing succeeds without the live `~/.gemini/antigravity-cli` store; `AntigravityCLIIndexer`
  prefers `<sessionDir>/debug/<child>.json` (with live sidecar fallback) and attaches private
  `subagent_role` evidence on indexed entries (which `internal/push` strips via
  `StripAntigravityCLIPrivateExtra` before outbound publication); and `metrics.Engine` computes
  stored `TitleGenerated` passed through `redact`: for subagent sessions, non-whitespace
  `subagentDescriptor.role` takes precedence over child `USER_INPUT` prose and falls back solely to
  `USER_INPUT` prose when `role` is empty, whitespace-only, or absent (leaving `TitleGenerated`
  omitted when no usable `USER_INPUT` turn exists; never `annotations/<id>.pbtxt`, and
  `subagentDescriptor.typeName` feeds `Agent` metadata only and is never used as a session title).

## Outside both layouts

- `~/.gemini/antigravity-cli/antigravity-oauth-token` and `installation_id` in both roots are
  credentials. No pattern matches them and the probes never open them.
- `~/.gemini/config/` (`config.json`, `projects/`, `plugins/`, `sidecars/`) is shared by both
  products and holds no session.
- `~/.config/Antigravity/` holds the desktop application's Electron caches. The Cline
  extension inside the desktop application keeps its tasks under
  `~/.config/Antigravity/User/globalStorage/saoudrizwan.claude-dev`, which is a root of the
  `cline` tool only.
- The agent's own installation directories in its root (`bin/`, `builtin/`, `cache/`) and its
  `cli.log` link are not captured.
