# Peasant

Peasant is a CLI tool that ingests AI coding assistant session data (Claude Code, OpenCode, Codex) and provides
analytics via a local web dashboard and terminal UI. It normalizes session transcripts from
multiple providers into a unified schema, stores metrics in a local SQLite database, and serves
them through a web API.

## Installation

Peasant ships a single statically linked binary (no runtime dependencies) for
**linux** and **macOS** on **amd64** and **arm64**, and for **Windows** on
**amd64**. Every release attaches `.tar.gz` archives, a Windows `.zip` and a bare
Windows `.exe`, `.deb`/`.rpm` packages, and a `checksums.txt` to its
[GitHub Release](https://github.com/peasant-labs/peasant/releases).

| Platform | Quickest path | Guide |
|----------|---------------|-------|
| Ubuntu / Debian | `sudo apt install ./peasant_<ver>_linux_<arch>.deb` | [docs/install/ubuntu.md](docs/install/ubuntu.md) |
| Fedora / CentOS | `sudo dnf install ./peasant_<ver>_linux_<arch>.rpm` | [GitHub Releases](https://github.com/peasant-labs/peasant/releases) |
| openSUSE | `sudo zypper install --allow-unsigned-rpm ./peasant_<ver>_linux_<arch>.rpm` | [GitHub Releases](https://github.com/peasant-labs/peasant/releases) |
| Arch Linux | GitHub release tarball (`linux`) | [docs/install/arch.md](docs/install/arch.md) |
| macOS | GitHub release tarball (`darwin`) | [docs/install/macos.md](docs/install/macos.md) |
| Nix | `nix profile install github:peasant-labs/peasant#peasant` | [docs/install/nix.md](docs/install/nix.md) |
| Windows | `Expand-Archive peasant_<ver>_windows_amd64.zip` (or the bare `.exe`) | [docs/install/windows.md](docs/install/windows.md) |
| WSL | install as the underlying distro, then read the caveats | [docs/install/wsl.md](docs/install/wsl.md) |

Or download a `peasant_<version>_<os>_<arch>.tar.gz` archive, verify it against
`checksums.txt`, and put the `peasant` binary on your `PATH`.

> **Note:** Final releases publish GitHub release archives, `.deb` and `.rpm`
> packages, and a macOS [Homebrew cask](docs/install/macos.md). AUR, nixpkgs,
> hosted apt, and macOS signing remain deferred until separately approved; see the
> [release runbook](docs/release-runbook.md).

## Quick start

```bash
# Enter the dev shell (provides Go toolchain, gopls, staticcheck, delve)
nix develop

# Build the binary and embedded web dashboard. This needs the pnpm version
# declared by web/package.json (packageManager) and runs a Next.js build.
# go build ./cmd/peasant builds the CLI without rebuilding the dashboard.
make build          # outputs peasant

# Set peasant up, then import your first sessions
peasant kickstart

# Harvest sessions from all configured harnesses
peasant harvest

# Start the web dashboard (background, auto-opens browser)
peasant web start

# Stop the web dashboard
peasant web stop
```

## First-run onboarding

`peasant kickstart` asks whether to set up in your browser or in the terminal. Both ask three short
steps: how you'll use peasant (on this computer only, or online too), what to import and what
redaction hides, and a review that saves. Then you can import the sessions found on this computer, all
of them or the ones you choose, or skip that.

Setup publishes nothing. An import that stops or fails keeps what it already brought in, and your
saved settings. Changing the choice of sessions later never deletes local recordings or unpublishes
Village copies. See [the kickstart guide](docs/KICKSTART.md) for the complete flow,
privacy boundaries, and recovery behavior.

## Commands

| Command | Description |
|---------|-------------|
| `peasant harvest` | Run the data ingestion pipeline |
| `peasant harvest verify` | Verify database schema integrity |
| `peasant service install` / `status` / `uninstall` | Run `peasant harvest` on a schedule with a systemd user timer (Linux; see [scheduled harvest](#scheduled-harvest-peasant-service)) |
| `peasant sessions review` | Check sessions before you publish them: looks for what redaction may have left in, such as credentials and other people's email addresses. Writes nothing (see [what it finds](docs/sessions.md#peasant-sessions-review)) |
| `peasant village push` | Push ingested transcripts + annotations to the Peasant village (incremental — server-manifest skip-gate + retraction; see [flags](#peasant-village-push-flags)) |
| `peasant village share` | Share transcripts you already published with your collectives |
| `peasant village unshare` | Take your transcripts and their subagent transcripts out of a collective, or out of all of them. It says who can read them afterwards |
| `peasant village delete` | Delete one of your transcripts from peasant online for good, with its subagent transcripts. It always asks first, and the copy on this computer stays |
| `peasant village auto` | Publish the sessions you start from now on in this repository on every `git push`, redacted and private, to the collectives you published to last: saves an auto-publish rule in `hooks.yaml` (see [the network reference](docs/NETWORK.md#6-hook-triggered-push)) and installs the pre-push hook here |
| `peasant village login` / `peasant village logout` | Authenticate with / disconnect from the village (reference: [login](docs/cli/peasant_village_login.md), [logout](docs/cli/peasant_village_logout.md), [auth model](docs/auth.md)) |
| `peasant models sync` | Fetch and sync model reference data from models.dev |
| `peasant sessions context` | Print grep-C-style turns around a session turn (terminal-rendered) |
| `peasant sessions list` | List ingested sessions |
| `peasant sessions tag` | Manage session tags (add/remove/list) |
| `peasant metrics compute` | Compute session metrics from stored transcripts |
| `peasant web start` | Open peasant in your browser (default port 8690) |
| `peasant web stop` | Stop the web dashboard server |
| `peasant open` | Open the current session's transcript in the web dashboard, or another one with `--session <id>` (see [details](#peasant-open)) |
| `peasant tui` | Launch the terminal UI (deprecated; use `peasant web` and `peasant annotate`) |
| `peasant kickstart` | Set peasant up, then import your first sessions |
| `peasant export sessions` | Export session transcripts as JSON |
| `peasant export annotations` | Export annotations as JSONL |
| `peasant export friction` | Export friction episode annotations |
| `peasant annotate sample` | Sample sessions for annotation |
| `peasant annotate create` | Create an annotation on a session/turn |
| `peasant annotate import` | Import annotations from JSONL files |
| `peasant memory` | Agent-memory commands — **experimental** (`-tags=experimental`); see [Experimental features](#experimental-features) |
| `peasant version` | Print the version |

See [docs/KICKSTART.md](docs/KICKSTART.md) for setup and [docs/TUI.md](docs/TUI.md) for keyboard shortcuts.

For Village authentication (`peasant village login`, push, and pull), see
[docs/auth.md](docs/auth.md).

To hide words of your own when you publish, see
[your own redaction patterns](docs/NETWORK.md#your-own-redaction-patterns). To make a published
transcript private again or delete it, see
[take back a published transcript](docs/NETWORK.md#take-back-a-published-transcript).

### Scripts and coding agents

[The CLI contract](docs/cli-contract.md) says what commands promise a script or a coding agent: JSON
output, exit statuses, lists of sessions and dry runs. An agent can run the commands, including
`peasant village login`. The person signs in, and decides what is published.

### `peasant village push` flags

| Flag | Description |
|------|-------------|
| `--dry-run` | Show what would be pushed (mirrors the real run exactly) without pushing |
| `--visibility <v>` | Set visibility (`private` or `public`). Also changes every already-published session the run selects, including ones shared with collectives; without it an update keeps the visibility a transcript has on the Village |
| `--timing` | Report per-phase timing (handshake/server split, redaction, annotation batches) to stderr + a per-upload JSONL under the state dir. Off by default. |
| `--concurrency <n>` | Parallel uploads + HTTP connection-pool size (default `max(1, NumCPU/2)`; raise toward `~2×NumCPU` for a large cold push). |
| `--annotation-id <ids>` / `--annotation-hash <hashes>` | Restrict the annotation push to specific annotations |
| `--non-interactive` / `--yes` | Skip the interactive wizard + public-consent prompt |
| `--quiet` / `--verbose` | Output verbosity (redaction report stays on stderr; summary on stdout) |

**How it stays fast (incremental push).** The CLI fetches the village's
**annotation manifest** (`GET /api/v1/annotations/manifest`) and uploads only the
annotations the village lacks (fail-safe → push-all if it's unreachable);
already-pushed transcripts are skipped via `pushed_at`; locally-superseded
annotations are **retracted** server-side. So a no-change re-push sends ~nothing
(sub-second). A genuinely cold push is bounded by the per-transcript S3
round-trip — see `--concurrency`. The push also runs a **version-negotiation
preflight** (`GET /api/v1/schema/version`): the village accepts a window of CLI
contract versions and the CLI downgrade-emits with a one-line notice if it's
ahead.

**Association anchors are source facts, annotations are interpretations.** When
commit detection observes a session-to-commit relationship, ingest maintains its
durable association row; the V40 migration backfills legacy current-projection
rows. Normal ingest and migration backfill do **not** create association-target
annotations just because an association exists. Those semantic records require an
explicit eligible local producer, such as a human label, annotator, miner,
classifier, or intentional local import. Pulled foreign annotations and data are
one-way and never become local push or re-push candidates. The push path sends
association anchors with the transcript before any annotation batch that may
target those anchors; legacy already-pushed sessions whose anchors were backfilled
are replayed once through the ordinary push candidate path.

### `peasant models sync` flags

| Flag | Description |
|------|-------------|
| `--provider <p>` | Filter models by provider (`anthropic`, `google`, `openai`) |
| `--dry-run` | Show the count without writing; no confirmation prompt |
| `--yes`, `-y` | Sync without the confirmation prompt (for scripts) |

### `peasant sessions tag` subcommands

| Subcommand | Description |
|------------|-------------|
| `peasant sessions tag add <session> <tag>` | Add a tag to a session |
| `peasant sessions tag remove <session> <tag>` | Remove a tag from a session |
| `peasant sessions tag list <session>` | List all tags for a session |

### `peasant harvest verify` flags

(`peasant ingest verify` is a hidden alias.)

| Flag | Description |
|------|-------------|
| `--verbose` | Show sample data from each table |
| `--content` | Verify session content objects and the search index |
| `--repair` | Mark content corruptions found by `--content` for the repair activation (requires `--content`) |

### `peasant harvest` flags

(`peasant ingest` is a hidden alias and takes the same flags.)

| Flag | Description |
|------|-------------|
| `--dry-run` | Show what would be processed without writing |
| `--force` | Force re-process sessions that match current filters |
| `--all` | Process ALL sessions (clears filters, implies `--force`) |
| `--session <ids>` | Filter to specific session IDs (repeatable, comma-separated). Overrides the selection index. |
| `--no-related` | Process only the named sessions. By default a session-scoped run also processes each named session's child sessions and its ancestors that are not recorded yet. |
| `--since <time>` | Only sessions newer than this: positive Go durations such as `30m`, `1h30m`, or integer calendar units `7d`, `2w`, `3mo` (months), `1y`, or `YYYY-MM-DD`/RFC3339. `sessions list --since/--until` and `prune --before/--after` accept the same values. Relative spans must be positive and unsigned. Harvest formerly treated `m` as months; use `mo` for months now. |
| `--source-harness <h>` | Discover only this harness using its configured or default path (`peasant harvest --help` lists the values) |
| `--harness <h>` | Alias for `--source-harness`; both names set the same filter |
| `--source-path <path>` | Override the named harness's source paths (requires `--source-harness`; replaces config, not additive) |
| `--output <path>` | Override output base path |
| `--json` | Output as JSON instead of human-readable |
| `--verbose` | Show the full report, with file-level detail |
| `--profile-index` | Print INDEX parse/write timing diagnostics |
| `--detect-commits` | Detect and store git commits linked to each session (default on; pass `--detect-commits=false` to skip) |
| `--refresh-commits` | For a named unchanged session, refresh its commit rows without re-extracting or re-indexing (default off) |
| `--include-active` | Deprecated and has no effect: active sessions are processed by default |
| `--config <path>` | Path to config file (global flag) |
| `--data-dir`, `--config-dir`, `--state-dir` | Override the data, config and state directories (global flags; see [`peasant`](docs/cli/peasant.md)) |

For `sessions list --until`, a date includes the whole UTC day; an RFC3339 timestamp is the exact exclusive cutoff. Previously, timestamp cutoffs incorrectly included another 24 hours.

When a selection index is configured (via `peasant kickstart`), harvest automatically filters to only
the selected projects, branches, and sessions. The `--session` flag overrides this filter.

### Scheduled harvest (`peasant service`)

On Linux with systemd, `peasant service install` writes a user timer. Each run is
`peasant harvest` followed by `peasant redact --all`, the same commands you would run by hand.

- Harvest imports new and changed sessions with your kickstart selection.
- Redact then redacts the transcript copies at your configured redaction level. These are in
  `peasant-sync`, or in `output.basePath` when your config sets one. Redact skips sessions
  that are already current. It runs even when harvest fails, for example because one session
  could not be read.
- The run is reported as failed when harvest fails, when redact fails, or both. When both
  fail, `systemctl --user status` shows only harvest's failure (systemd keeps the first one);
  redact's error and exit status are only in `journalctl --user -u peasant-harvest`.
- The unit sets `TimeoutStopSec=30min`, which caps the redact step only (harvest has no time
  limit). A redact stopped at the limit leaves whole files, the run is reported as failed
  (`Result=timeout`, unless harvest already failed), and the next run continues where it
  stopped.
- As after a manual harvest, the local database index keeps transcript content as recorded.
- `--no-redact` runs harvest only.
- The timer never publishes to the Village.

```bash
peasant service install --dry-run           # print both unit files; change nothing
peasant service install                     # every 1h (+ up to 5min random delay)
peasant service install --interval 15m      # or: --on-calendar '*-*-* 09:00'
peasant service status
journalctl --user -u peasant-harvest        # each run's harvest summary
peasant service uninstall
```

- The units are `peasant-harvest.service` (`Type=oneshot`) and `peasant-harvest.timer`. They
  are written to `$XDG_CONFIG_HOME/systemd/user` (default `~/.config/systemd/user`).
- `install` resolves the data, config, and state directories and writes them into both
  commands. It also writes `--config` when you pass it, and sets the same directories as
  `XDG_*` in the unit's environment. The timer then uses the database and config that the
  `install` command resolved, whatever environment the user manager has. The copies go to
  `output.basePath` if your config sets it, and otherwise to `peasant-sync` under that data
  directory.
- `install` refuses a directory or binary path that contains a control character, such as a
  newline. It also refuses a binary path that contains `"`, `\`, `'`, or `$`, because systemd
  cannot run such a path.
- When `peasant` on your `PATH` is a link to the running binary, the unit names that `PATH`
  entry. A Nix profile or Homebrew `bin` link is an example. A package-manager upgrade then
  keeps the timer working. Otherwise the unit names the binary file itself, and you re-run
  `install` after you move or upgrade it.
- Re-running `install` replaces the units. `install` and `uninstall` touch only files that
  start with peasant's marker comment. A unit you wrote by hand under the same name is never
  overwritten or removed.
- systemd starts at most one run of the service at a time. A manual `peasant harvest` or
  `peasant redact` can still run at the same time as the timer. Redact writes each file by
  rename, so no file is left half-written. However, a copy that a concurrent harvest writes
  after redact has passed it stays unredacted until the next run.
- Interval timers (`--interval`) count from the last run and do not catch up on runs missed
  while the machine was off or asleep. `--on-calendar` timers do.
- The timer runs only while your user manager runs. For it to run while you are logged out,
  run `loginctl enable-linger`.

### `peasant web start` flags

| Flag | Description |
|------|-------------|
| `--port <n>` | Port to listen on, 1-65535 (default 8690) |
| `--background` | Keep the server running after the command returns. `peasant web stop` stops it |
| `--no-browser` | Do not open the browser |
| `--dev` | Proxy to Next.js dev server on localhost:3000 |
| `--mock-data-store <sections>` | Use mock data for specific sections (replaces config, not additive) |

The server runs in the terminal that started it and opens the browser. Press `ctrl+c` to stop it.
A script that must not wait passes `--background`. The older `--foreground` is still accepted and
changes nothing.

The server listens on the loopback interface only: `127.0.0.1`, and `::1` when the host has an
IPv6 loopback. Other machines cannot reach it. `peasant web start` exits with an error while
another process already accepts connections on the port, including a dashboard that is already
running, whether from this version or an earlier one. Open the running dashboard, or run
`peasant web stop` and start it again, or choose another port with `--port`.

Every request must name the server by a loopback `Host` (`localhost`, `127.0.0.1`, or `[::1]`),
so a proxy or port forward that passes its own hostname as `Host` gets `403`.
A state-changing request (any method other than `GET`, `HEAD`, or `OPTIONS`) and a WebSocket
connection that carry an `Origin` header must come from the dashboard's own origin. Other
requests get `403`. Local clients that send no `Origin` header are accepted, such as `curl`,
`peasant web stop`, and the TUI. A browser request without an `Origin` whose `Sec-Fetch-Site`
header says it came from another origin is still refused.

### `peasant open`

`peasant open` opens the session you are working in. Run it in your project folder, or ask your
harness to run it. Without `--session`, it looks for the session in this order:

1. The session the calling harness names in the environment: `CLAUDE_CODE_SESSION_ID` (Claude Code),
   `CODEX_THREAD_ID` (Codex), `OPENCODE_SESSION_ID` (OpenCode), or `PI_SESSION_ID` (Pi). The other
   harnesses set no such variable.
2. The session with the newest activity that was started in the current folder.
3. The newest session of the same Git repository, its worktrees included.

It searches every configured harness and includes sessions that are not indexed yet. When the
session is a subagent's, it shows the main session. A variable that holds something other than a
session id is an error, because opening another session would hide the mistake. The command never
publishes a session.

It then harvests that one session with commit detection, starts the web dashboard when it is not
running, checks that the dashboard serves the session, opens the transcript in the browser, and
prints two lines on stdout:

```
peasant: opened "<title>" · not published
http://localhost:8690/projects/<project-hash>/<session-id>
```

The state reads `published` when the local store holds a Village publication receipt for the
session. A session with no generated title prints `peasant: opened an untitled session`. The
command opens the browser itself, so a caller must not open the address again.

When a step fails, the command prints one line on stderr and exits 1:

```
peasant: <what happened>. <what to do>
```

A command in the line carries whichever of `--config`, `--config-dir`,
`--data-dir`, and `--state-dir` the run was given. The command never opens the dashboard root in place of the
session.

Ctrl-C (SIGINT) or SIGTERM cancels the command: the step it interrupts, including the wait for a
dashboard the command started, fails with a reason that says it was canceled, not timed out. A
dashboard the command started keeps running in the background with its PID file, because it may
still be coming up; stop it with `peasant web stop`.

| Flag | Description |
|------|-------------|
| `--session <id>` | The session to open. By default, the calling harness's session, or else the newest one of this folder |
| `--port <n>` | Port of the web dashboard, 1-65535 (default 8690, as for `peasant web start`) |
| `--hook` | Print the Claude Code hook response `{"continue":false,"stopReason":"..."}` as one line on stdout instead, with the same lines in `stopReason`. Nothing goes to stderr, and the exit status is 0 on every outcome of the run. A flag or argument error, such as an extra argument, stops the command before it runs: it exits 1 with the usage on stderr, as for every command |
| `--no-related` | Process only the named sessions. By default a session-scoped run also processes each named session's child sessions and its ancestors that are not recorded yet. |

### `peasant tui` flags (deprecated)

`peasant tui` is deprecated. Use `peasant web` for the dashboard, sessions, and trends. Use `peasant annotate` for annotations. The command still runs and prints a notice. It will be removed after one release carries the notice.

| Flag | Description |
|------|-------------|
| `--mock-data-store <sections>` | Use mock data for specific sections (replaces config, not additive) |

## Supported providers

Peasant harvests the harnesses its adapter registry contains; `peasant harvest --help` prints
that set. Harness identity comes from the `github.com/dayvidpham/bestiary` module
(https://github.com/dayvidpham/bestiary), re-exported through `internal/defaults`. Session
formats are documented per harness (for example [`docs/pi.md`](docs/pi.md)). Membership, counts,
and deferrals are in
[`docs/bestiary.md`](docs/bestiary.md#known-harnesses-declared-support-and-this-build).
(The legacy bare wire values `claude`/`gemini` were renamed to `claude-code`/`gemini-cli`
in the bestiary migration; temporary `LegacyHarness*` deprecation shims remain until launch.)

## Ingest pipeline

`peasant harvest` runs a 9-stage pipeline (`internal/ingest/pipeline.go`):

```
DISCOVER -> DIFF -> FILTER -> EXTRACT+WRITE -> DB INSERT -> INDEX -> COMPUTE -> CLEANUP -> REPORT
```

1. **DISCOVER** — For each enabled provider, create adapter via factory and call `Discover()` to
   enumerate sessions on disk.
2. **DIFF** — Classify each session as `New`, `Updated`, `Unchanged`, or `Active` by comparing
   source modification times and metadata schema version against previously written output.
3. **FILTER** — Skip `Unchanged` and `Active` sessions unless `--force` or `--include-active` are
   set. When a selection index is configured, also skip sessions not matching the project/branch
   allowlist (see [Selection Index](#selection-index)).
4. **EXTRACT+WRITE** — Extract metadata and token metrics; atomically write output via a temp
   directory followed by a rename.
5. **DB INSERT** — Upsert dimension rows (projects, host_slugs) and session rows into SQLite.
   Best-effort; failures are non-fatal.
6. **INDEX** — Parse the stored transcript (on disk, as recorded) into `session_entries` rows via
   provider-specific indexers (Claude JSONL, OpenCode JSON). Best-effort; failures are non-fatal.
7. **COMPUTE** — Run 16 metric functions over indexed entries to populate `session_metrics`.
   Only runs for sessions that were successfully indexed.
8. **CLEANUP** — Remove orphan `.tmp-*` directories left by interrupted prior runs.
9. **REPORT** — Return a `PipelineResult` with summary counts (new, updated, unchanged, active,
   errors) and per-session results.

## Transcript representation

Peasant uses a two-layer architecture for session transcripts:

**Storage layer (DB):** The `session_entries` table stores a normalized entry tree. Each content
block (text, tool_use, tool_result, thinking) is a separate row at depth=1, with the parent
message at depth=0. This granularity enables per-entry annotation targeting, fine-grained metrics,
and cross-provider queries. Each depth=1 entry carries a `part_type` column preserving the
provider's original label (e.g. `reasoning`, `step-start`, `patch` for OpenCode; `thinking`,
`text` for Claude).

**Display layer:** `EntriesToTurns` (`internal/api/store_adapter.go`) folds the entry tree into
display-ready turns: depth=1 tool children become `ToolCalls` on their parent, structural
duplicates are suppressed, and empty entries are filtered. `SessionToDetail`
(`internal/api/websocket.go`) wraps the turns with session metadata to produce
`SessionDetailPayload` (`github.com/peasant-labs/schema`, `local_api.go`).

**`SessionDetailPayload` is the canonical transcript format.** Both the web dashboard (via
WebSocket `session_detail` channel) and the CLI export (`peasant export sessions`) produce this
exact type. There is one conversion path:

```
DB (session_entries)
  → store.ListEntries()        # raw rows
  → api.EntriesToTurns()       # fold, suppress, filter → []ingest.Turn
  → api.SessionToDetail()      # wrap with metadata → *SessionDetailPayload
```

The export additionally overlays full (untruncated) content from the source transcript, since the
DB stores truncated `content_preview`. The exported JSON uses the same camelCase field names as
the WebSocket payload.

Every `peasant export` command hides keys and passwords, emails and phone numbers, and your username
in file paths, the way publishing does. `--unredacted` writes the full text instead and says so on
stderr. Use it when you move your own annotations to another machine with
`peasant annotate import`, because hidden text can't be restored.

### Session-to-commit association architecture

`session_commits` is the mutable current projection of commits observed for a
session. `session_commit_associations` is the durable identity ledger for those
observations. Each ledger row owns one opaque association ID for one
`(session_id, observed_commit_hash)` pair. Re-ingest may replace the current
`session_commits` projection, but it must not erase the original association row
because map/review rewrite history and Village annotation validation need a
stable identity.

Commit detection creates ledger rows only for session-to-commit relationships it
observes. The V40 migration backfills ledger rows from legacy current-projection
data; a normal ingest with no detected commits creates no association row.

`annotation_target_associations` adds the local annotation target arm for those
durable IDs. It stores only the association ID; the ledger remains the authority
for the enclosing session and observed commit hash. This separation is
intentional: the association ledger records the source fact that a session
observed a commit, while an association-target annotation records an explicit
interpretation about that relationship. Normal ingest and backfill therefore
create ledger rows only. They do not auto-mint annotations such as "association
exists" or "confirmed by recorded commit" because that would duplicate source
state, create noisy push/pull data, and blur factual provenance with semantic
labels.

Pulled foreign annotations and data remain one-way and are never local push or
re-push candidates.

## Directory layout

Peasant follows the [XDG Base Directory Specification](https://specifications.freedesktop.org/basedir-spec/latest/).
All paths respect their corresponding `XDG_*` environment variable if set.

| XDG Variable | Default Path | Contents |
|---|---|---|
| `XDG_CONFIG_HOME` | `~/.config/peasant/` | `config.yaml` |
| `XDG_DATA_HOME` | `~/.local/share/peasant/` | `peasant.db` (analytics SQLite), `peasant-sync/` (ingested transcripts + metadata) |
| `XDG_STATE_HOME` | `~/.local/state/peasant/` | `web:{port}.pid` (server PID file) |

### Ingested output

```
~/.local/share/peasant/
├── peasant.db
└── peasant-sync/
    └── {hostSlug}/
        └── {sessionId}/
            ├── {sessionId}--transcript.{jsonl|json}
            └── {sessionId}--metadata.json
```

The database is the source of truth; `peasant-sync/` keeps the input files as a
backup, so the database can be rebuilt if it is ever lost or corrupted. Run
`peasant harvest index --all` to rebuild a lost or damaged database from those
files. A rebuild restores transcripts and metadata only: it does not restore
annotations, Village publication records, session origin attribution, or a
session's readiness to be shared, so a rebuilt session cannot be shared until the
next harvest reads it from its source.

See [docs/pipeline.md](docs/pipeline.md) for the ingest write flow, staging
directory behavior, and the distinction between on-disk transcripts and the
canonical `SessionDetailPayload` representation. See
[docs/architecture.md](docs/architecture.md) for C4 diagrams and call sequences of the
whole system.

## Analytics schema

The SQLite database uses a BCNF-normalized schema with migrations from **v1 to v41** (the
latest is `migrationV41` in `internal/store/migrations.go`; the next new migration is V42).
All tables use `STRICT` mode.

### Migration history (early milestones)

The DDL below shows the **v1 core**; later migrations add the `session_entries`/`session_entries_ext`
indexing tables, the `models` reference table, the annotation tables, the agent-memory tables
(`lessons`, `memory_injection_log`, `lesson_sources`), cost columns, pull/license/search data,
and the association ledger/target arm - see `internal/store/migrations.go` and the
per-migration test files for the authoritative list.

| Version | Feature |
|---------|---------|
| v1 | Initial 6-table schema (projects, host_slugs, sessions, session_metrics, daily_summary, daily_summary_harness) |
| v2 | SessionMetrics widened with v2 quality columns |
| v3 | IngestLog audit table |
| v4 | Push tracking (`pushed_at`, `push_log`) + Full-depth indexing (`depth`, `parent_index`, `tool_input`, `tool_output`) |
| v5 | SessionEntriesExt EAV table for known keys (`tokens_reasoning`, `cache_read`, `cache_write`, `model_id`) |
| v6 | Models reference table for model enrichment from models.dev |
| v7 | Cost analytics columns (`cost_*_usd`) on session_metrics and daily_summary |
| v8 | DailySummaryByProject table + acceptance_rate column |
| v9 | Tags column on sessions, scope column on session_metrics |
| v10–v28 | Annotation infrastructure, agent-memory (`lessons` + embeddings), type/origin dimension tables |
| v29-v33 | lessons FK/dedup refinements, `memory_injection_log`, `lesson_sources`, `model_harness` rename |
| v34-v38 | Village pull tables, transcript search index, custom labels, local and pulled license mirrors |
| v39-v41 | turn label seeds, durable session-to-commit association ledger, association annotation target arm |

### Table overview

| Table | Kind | Description |
|-------|------|-------------|
| `projects` | Dimension | One row per project; keyed by `project_hash` |
| `host_slugs` | Dimension | One row per host/remote; keyed by `host_slug` |
| `sessions` | Fact | One row per ingested session; references both dimension tables |
| `session_metrics` | Fact | Token counts and turn/tool stats for one session |
| `session_commits` | Fact/projection | Current commit observations for one session; replaced on re-ingest |
| `session_commit_associations` | Durable ledger | Stable IDs for session-to-observed-commit facts, used by map/review and association annotations |
| `annotation_target_associations` | Annotation target arm | Explicit semantic annotations about a durable session/commit association |
| `daily_summary` | Aggregate | Cross-provider daily rollup; recomputed on every ingest |
| `daily_summary_harness` | Aggregate | Per-provider daily rollup; composite PK `(date_utc, model_harness)` |

### DDL

```sql
CREATE TABLE projects (
    project_hash TEXT PRIMARY KEY,
    project_name TEXT NOT NULL,
    project_path TEXT NOT NULL
) STRICT;

CREATE TABLE host_slugs (
    host_slug  TEXT PRIMARY KEY,
    git_remote TEXT
) STRICT;

CREATE TABLE sessions (
    session_id     TEXT PRIMARY KEY,
    parent_id      TEXT REFERENCES sessions(session_id),
    model_harness  TEXT NOT NULL CHECK (model_harness IN ('claude','opencode','codex','gemini')),
    model_id       TEXT NOT NULL,
    host_slug      TEXT NOT NULL REFERENCES host_slugs(host_slug),
    project_hash   TEXT NOT NULL REFERENCES projects(project_hash),
    start_ms       INTEGER NOT NULL,
    end_ms         INTEGER NOT NULL,
    ingested_ms    INTEGER NOT NULL,
    source_path    TEXT NOT NULL,
    source_format  TEXT NOT NULL CHECK (source_format IN ('jsonl','json')),
    schema_version INTEGER NOT NULL DEFAULT 1,
    git_branch     TEXT,
    git_worktree   TEXT,
    git_tracking   TEXT,
    tool_version   TEXT
) STRICT;

-- Indexes on sessions for common query patterns
CREATE INDEX idx_sessions_start    ON sessions(start_ms);
CREATE INDEX idx_sessions_harness  ON sessions(model_harness);
CREATE INDEX idx_sessions_project  ON sessions(project_hash);
CREATE INDEX idx_sessions_host     ON sessions(host_slug);
CREATE INDEX idx_sessions_parent   ON sessions(parent_id) WHERE parent_id IS NOT NULL;

CREATE TABLE session_metrics (
    session_id      TEXT PRIMARY KEY REFERENCES sessions(session_id),
    turn_count      INTEGER NOT NULL DEFAULT 0,
    tool_call_count INTEGER NOT NULL DEFAULT 0,
    subagent_count  INTEGER NOT NULL DEFAULT 0,
    duration_ms     INTEGER NOT NULL DEFAULT 0,
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    tokens_total    INTEGER NOT NULL GENERATED ALWAYS AS (tokens_in + tokens_out) STORED
) STRICT;

CREATE TABLE daily_summary (
    date_utc        TEXT PRIMARY KEY,
    session_count   INTEGER NOT NULL DEFAULT 0,
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    tokens_total    INTEGER NOT NULL DEFAULT 0,
    avg_duration_ms REAL    NOT NULL DEFAULT 0,
    avg_turns       REAL    NOT NULL DEFAULT 0,
    tool_call_count INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE daily_summary_harness (
    date_utc        TEXT NOT NULL,
    model_harness   TEXT NOT NULL CHECK (model_harness IN ('claude','opencode','codex','gemini')),
    session_count   INTEGER NOT NULL DEFAULT 0,
    tokens_in       INTEGER NOT NULL DEFAULT 0,
    tokens_out      INTEGER NOT NULL DEFAULT 0,
    tokens_total    INTEGER NOT NULL DEFAULT 0,
    avg_duration_ms REAL    NOT NULL DEFAULT 0,
    avg_turns       REAL    NOT NULL DEFAULT 0,
    tool_call_count INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (date_utc, model_harness)
) STRICT, WITHOUT ROWID;
```

### Key design notes

- `tokens_total` in `session_metrics` is a `GENERATED ALWAYS AS (tokens_in + tokens_out) STORED`
  column — it is never written directly.
- `daily_summary` and `daily_summary_harness` are recomputed inside the `InsertSessions`
  transaction on every ingest; callers do not need to trigger summary updates separately.
- `parent_id` on `sessions` is a self-referencing FK supporting subagent session trees.
- The `host_slug` and `project_hash` FK relationships enforce referential integrity; the
  dimension rows are upserted before the fact rows within the same transaction.

## Configuration

Peasant reads its configuration from:

```
$XDG_CONFIG_HOME/peasant/config.yaml   # if XDG_CONFIG_HOME is set
~/.config/peasant/config.yaml          # otherwise
```

If no config file exists, Peasant uses built-in defaults and prints a notice directing you to
`peasant kickstart`. CLI flags (`--source-harness`, `--source-path`, `--output`) override the
config file for a single run.

The web dashboard's settings page (`http://localhost:8690/settings`) shows every key. A change
saves to `config.yaml` at once, one key per change. Keys that the dashboard reads only at startup,
the saved selection (`peasant kickstart` edits it), and the Village login are shown read-only.
The page also lists the auto-publish rules in `hooks.yaml`. It installs their hooks in the
repositories Peasant has recorded, only when you choose to. `peasant config` edits a subset of
the keys. On the page, a key that `peasant config` cannot change is tagged "not in peasant config".

### Instruction and memory files

Your agent loads instruction files, such as `CLAUDE.md` and `AGENTS.md`, and memory files by itself.
Two keys in `config.yaml` say whether they are published:

```yaml
push:
  instructionFiles: include   # files such as CLAUDE.md and AGENTS.md
  memoryFiles: leave-out      # what your agent remembers between sessions
```

| Key | What it is about |
|-----|------------------|
| `push.instructionFiles` | Files such as `CLAUDE.md` and `AGENTS.md`. |
| `push.memoryFiles` | What your agent remembers between sessions. |

| Value | What it does |
|-------|--------------|
| `include` | The files are published. |
| `leave-out` | The files are left out. |
| no key | You are asked when you publish in the terminal. Everything else leaves the files out. |

In the web dashboard, one choice under **redaction** sets both keys. A choice you make for one
transcript counts more than these keys. See
[Instruction and memory files](docs/NETWORK.md#instruction-and-memory-files).

### Selection index

Kickstart saves the selection index in `config.yaml`. This example shows its persisted
shape.

<!-- verified-example: selection-config -->
```yaml
selection:
  mode: selected
  autoIngestNewBranches: true
  harnesses:
    claude-code:
      projects:
        - gitRemote: https://github.com/example/atlas.git
          clonePaths:
            - /projects/atlas
            - /projects/atlas-review
          branches:
            - main
            - release
      sessions:
        - 11111111-1111-4111-8111-111111111111
      exclusions:
        branches:
          - clonePath: /projects/atlas-review
            branches:
              - experiment
        sessions:
          - 22222222-2222-4222-8222-222222222222
```

Kickstart writes the real `clonePaths` values. The paths in this example are sample paths.

| Field or value | Purpose |
|----------------|---------|
| `mode: all` | Do not apply a selection filter. |
| `mode: selected` | Apply the rules under `harnesses`. |
| `autoIngestNewBranches` | Store the choice for newly found branches. |
| `harnesses` | Group project and explicit session rules by recording harness. |
| `projects[].gitRemote` / `name` | Store the project label fields. |
| `projects[].clonePaths` | Store the resolved physical clone paths for one project entry. |
| `projects[].branches` | Store an optional branch list. An empty list means all branches for the entry. |
| `sessions` | Store explicit session IDs. |
| `exclusions.branches` | Deny named branches only for one exact physical clone path. |
| `exclusions.sessions` | Deny exact session IDs for one recording harness. |

Use the kickstart guide for each user job:

| User job | Guide |
|----------|-------|
| Run kickstart again or change saved choices | [Restore saved choices](docs/KICKSTART.md#restore-saved-choices) |
| Understand `clonePaths` and local clone identity | [Physical clone identity](docs/KICKSTART.md#physical-clone-identity) |
| Understand exact branch and session exclusions | [Exact exclusions](docs/KICKSTART.md#exact-exclusions) |
| Open an old selected entry without `clonePaths` | [Convert old pathless selected rules](docs/KICKSTART.md#convert-old-pathless-selected-rules) |
| Open a config that uses `mode: all` | [Convert an old all-projects setting](docs/KICKSTART.md#convert-an-old-all-projects-setting) |
| Save when no selected work is available | [Save with no effective project](docs/KICKSTART.md#save-with-no-effective-project) |
| Understand project lists, push choices, direct links, and manual deletion | [Viewer lists and stored data](docs/KICKSTART.md#viewer-lists-and-stored-data) |

## Web dashboard

The web dashboard (`peasant web start`) serves a Next.js frontend that connects to the backend via
WebSocket. The server pushes data on 6 channels, each broadcast every 5 seconds:

| Channel | Message type | Payload | Page |
|---------|-------------|---------|------|
| `dashboard` | `dashboard` | KPIs: total sessions/tokens, avg duration/turns, acceptance rate | `/` |
| `sessions` | `sessions` | Session list with summary stats | `/sessions` |
| `session_detail` | `session_detail` | Full session with turns/tool calls | `/sessions/detail?id=...` |
| `trends` | `trends` | Daily token/session counts | `/trends` |
| `quality` | `quality` | Per-session quality metrics (outcome, signal density, retry loops, effectiveAnnotations) | `/` (charts) |
| `annotations` | `annotations` | Annotation updates (stub — not yet implemented) | — |

### WebSocket protocol

Connect to `/api/v1/ws` and send JSON messages to subscribe. Subscriptions use a
`ChannelSubscription` struct with `topic`, and optionally `axis` and `id` fields:

```json
{"type": "subscribe", "channels": [{"topic": "dashboard"}, {"topic": "quality"}]}
{"type": "subscribe", "channels": [{"topic": "session_detail", "id": "SESSION_ID"}]}
{"type": "subscribe", "channels": [{"topic": "annotations", "axis": "session", "id": "SESSION_ID"}]}
{"type": "unsubscribe", "channels": [{"topic": "dashboard"}]}
```

The server responds with `{"type": "connected", "version": "..."}` on connect, then pushes
snapshots immediately on subscribe and every `ServerBroadcastTick` (5s) thereafter.

Topic-specific fields:
- `session_detail` requires `id` (session ID)
- `annotations` requires `axis` (`type`, `session`, or `project`) and `id`
- All other topics have no additional fields

### REST endpoints

| Route | Method | Description |
|-------|--------|-------------|
| `/api/v1/health` | GET | Health check (`{"status": "ok"}`) |
| `/api/v1/ws` | GET | WebSocket upgrade |
| `/api/v1/config/mock` | GET | Current mock configuration |
| `/api/v1/sessions` | GET | Session list (REST alternative to WS) |
| `/api/v1/shutdown` | POST | Graceful server shutdown |

### Running in dev mode

```bash
# Backend serves static Next.js build (production mode)
peasant web start

# Backend proxies to Next.js dev server (hot reload)
peasant web start --dev --no-browser

# In another terminal:
cd web && pnpm dev                # Next.js dev server on :3000
```

## Progressive mock system

Peasant supports granular control over mock vs real data for development and testing. By default mock
data is **disabled** (`DefaultMockEnabled = false` in `internal/defaults/mock.go`). Enable it via
config or CLI flags to overlay mock data on specific sections while the rest uses real data.

### Configuration

```yaml
# config.yaml
mock:
  enabled: true                        # Enable mock data globally
  web: [dashboard, sessions, trends]   # Use mock for these web sections
  tui: [sessions]                      # Use mock for these TUI sections
  api: [sessions]                      # Use mock for these API sections
```

### Available sections

| Component | Sections |
|-----------|----------|
| `web` | `dashboard`, `sessions`, `trends`, `metrics`, `qualitySessions` |
| `tui` | `sessions` |
| `api` | `sessions` |

### CLI override

CLI flags **replace** configured sections (not additive), following the `--source-path` convention:

```bash
# Use mock data for web dashboard only
peasant web start --mock-data-store=web,dashboard

# Use mock data for all web sections
peasant web start --mock-data-store=web

# Disable all mocks (even if config enables them)
peasant web start --mock-data-store=none

# Replace TUI sections (peasant tui is deprecated)
peasant tui --mock-data-store=tui
```

### Architecture

- **ProgressiveProvider** (`internal/api/progressive.go`): Decorator that routes requests to mock
  or real provider based on configuration
- **MockProvider** (`internal/mock/provider.go`): Mock data implementation registered via
  `MockProviderFactory` init() pattern to avoid import cycles
- **Typed enums** (`internal/defaults/mock.go`): `MockComponents.Web`, `MockSections.Dashboard`, etc.

### Agentic testing with the progressive mock system

The progressive mock system enables automated testing loops where an agent can start a server,
send requests, and verify responses programmatically. The key enabler is `--foreground`, which
runs the server in the calling process (no background fork), making it controllable from scripts
and agent sessions.

#### Pattern 1: curl/wget verification

Start the server in one process and probe it from another:

```bash
# Terminal 1: start server in foreground on a test port
./peasant web start --port 9999 --no-browser

# Terminal 2: verify endpoints
# Health check
curl -s http://localhost:9999/api/v1/health | jq .

# Check mock config
curl -s http://localhost:9999/api/v1/config/mock | jq .

# REST sessions endpoint
curl -s http://localhost:9999/api/v1/sessions | jq '.sessions | length'

# WebSocket subscribe (one-shot with websocat)
echo '{"type":"subscribe","channels":["dashboard"]}' \
  | websocat ws://localhost:9999/api/v1/ws \
  | head -2 | jq .
```

Compare mock vs real data by running two servers:

```bash
# Server A: real data
./peasant web start --port 9990 --no-browser &

# Server B: mock data for quality
./peasant web start --port 9991 --no-browser --mock-data-store=web,qualitySessions &

# Compare session counts
REAL=$(curl -s http://localhost:9990/api/v1/sessions | jq '.sessions | length')
MOCK=$(curl -s http://localhost:9991/api/v1/sessions | jq '.sessions | length')
echo "Real: $REAL, Mock: $MOCK"

./peasant web stop --port 9990
./peasant web stop --port 9991
```

#### Pattern 2: Playwright/Puppeteer browser automation

See `TESTING.md` for planned Playwright patterns (shell invocation, example test cases, required
frontend changes). These are **not yet verified** — no `web/e2e/` directory or `data-testid`
attributes exist yet.

#### Pattern 3: Go integration tests

Existing Go tests demonstrate the patterns for testing the progressive provider and store adapter:

- **Mock/real routing:** `internal/api/progressive_test.go` —
  `TestProgressiveProvider_MockEnabled_RoutesToMock`,
  `TestProgressiveProvider_MockDisabled_RoutesToReal`,
  `TestProgressiveProvider_QualitySessions_RoutesToMock`
- **Quality metrics round-trip:** `internal/api/store_adapter_test.go:595` —
  `TestStoreDataProvider_QualitySessions_WithQualityMetrics`
- **Session detail with entries/turns:** `internal/api/store_adapter_test.go:692` —
  `TestStoreDataProvider_SessionByID_WithEntries`
- **Empty session handling:** `internal/api/store_adapter_test.go:812` —
  `TestStoreDataProvider_SessionByID_NoEntries`

These tests use `httptest.NewServer` with `NewHub(provider)` to stand up a real HTTP server
backed by an in-memory SQLite store. The WebSocket E2E pattern in `AGENTS.md` extends this with
`github.com/coder/websocket` for channel subscription testing.

## Experimental features

File familiarity / understanding coverage is an **incomplete experiment**, not a
shipped app feature. See the [experimental feature register](docs/EXPERIMENTAL_FEATURES.md)
for its current surfaces and remaining work. Feature completion and its opt-in
flag are deferred; no familiarity flag is implemented today.

Some features are shelved in the default build and gated behind a flag: the
`peasant memory` command group (Go build tag `-tags=experimental`), the
`/review` page's real-data mode (env `NEXT_PUBLIC_EXPERIMENTAL_REVIEW=1`), and the
code-map navigation capability (`peasant web start --experimental`, a
discoverability gate that never removes the underlying `/map` routes; the local
app's section registry currently keeps the code map route-only in every mode). See
[EXPERIMENTAL.md](EXPERIMENTAL.md) for how to enable them, and
[docs/memory.md](docs/memory.md) for the agent-memory reference.

## Development

### Optional screenshot harness dependency

`freeze` is an optional development dependency used only by the guided TUI screenshot harness. The
Nix development shell supplies it as `charm-freeze`. Normal Peasant builds, runtime execution, and
default tests do not require it. The two opt-in entry points are `make guided-screenshots-test` and
`make guided-screenshots`; see [TESTING.md](TESTING.md#guided-tui-screenshot-harness-manual-prototype)
for the operational guide and visual-review expectations.

```bash
# Enter dev shell
nix develop

# Build
make build

# Run all quality gates (fmt + vet + ast-grep + tests) — required before merging
make check

# Run tests with the mandatory race detector
go test -race ./...

# Run a single package
go test -race ./internal/ingest/ -v

# Run a single test
go test -race ./internal/ingest/ -run TestPipeline_DryRun -v

# Static analysis (ast-grep rules)
ast-grep scan --config sgconfig.yml .

# Full-stack end-to-end harness — podman: Postgres + RustFS + real village + real peasant CLI.
# Build-tagged `e2e` (OUT of `make check`); needs podman + a village checkout.
make e2e            # asserted: ingest fixture → push (skip-gate + retraction) → village secret-scan
make demo           # same harness, verbose + unasserted ("watch it happen")
```

See [docs/e2e.md](docs/e2e.md) for the harness walkthrough,
[docs/e2e-fixture.md](docs/e2e-fixture.md) for committed-fixture provenance, and
[`TESTING.md`](TESTING.md) for the full E2E testing map (WebSocket E2E, fixture
meta-tests in `make check`, and this podman harness). The always-on fixture
meta-tests DO run inside `make check`.

### Cross-platform builds

Peasant builds one module for Linux, macOS, and Windows. The build-tag split, the path rules,
and the Windows-specific behavior are in [`docs/cross-platform.md`](docs/cross-platform.md).
Check a Windows build from a Linux workstation before you push:

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 ./scripts/vet-go.sh
```

### Web build & lockfiles

`web/package.json` is the source of truth for web dependencies, and
`web/pnpm-lock.yaml` is the only lockfile. `make web` requires the pnpm version
pinned by `packageManager`; it fails if pnpm is unavailable and never resolves a
second dependency tree with npm.

After any dependency change, regenerate and commit the pnpm lockfile:

```bash
cd web
pnpm install
git add package.json pnpm-lock.yaml
```

Use `pnpm install --frozen-lockfile` to reproduce the committed dependency graph
without modifying it. CI and artifact-producing workflows use the same pnpm-only
path.

### Package map

| Package | Description |
|---------|-------------|
| `cmd/peasant` | CLI entry point; Cobra command wiring |
| `internal/ingest` | 9-stage pipeline, source adapters (Claude, OpenCode), diff logic |
| `internal/store` | SQLite data access layer; schema migrations; read/write queries |
| `internal/api` | HTTP server, WebSocket hub, and `ProgressiveProvider` for mock/real data routing |
| `internal/mock` | Mock data provider implementation for development/testing |
| `internal/config` | Config loading, validation, and defaults |
| `internal/defaults` | Single source of truth for all cross-package constants |
| `internal/tui` | Bubbletea terminal UI |
| `github.com/peasant-labs/redact` | External public module owning redaction levels, detection, rewriting, and validation |
| `internal/testutil` | Shared test fixtures: `MemFS`, `StubGitResolver`, `StubAdapter` |
| `github.com/peasant-labs/schema` (external module) | Unified schema/wire types for peasant push + pull, consumed via `go.mod` pin. The Go SOT + generated OpenAPI specs live in that module's repo, not in peasant. |

### Working with the OpenAPI specs (they live in the schema module)

The OpenAPI specs are the **single source of truth** owned by the
`github.com/peasant-labs/schema` module, generated from its Go source and held
byte-fresh + immutable by that module's own gates. Peasant **consumes** the
published module by pinning it in `go.mod`; it does not regenerate or vendor the
specs. To change the contract, land it in the schema repo (regenerate there, and
version-bump for any released-surface change) and then re-pin peasant's `go.mod`.

This includes Peasant's local web server. Adding, removing, or changing an
externally observable HTTP or WebSocket route, method, request or response
payload, message, capability token, or status behavior requires a corresponding
change to the Peasant Local OpenAPI specification in the schema repository.
The implementation and contract may be prototyped together on unmerged branches
to validate the design. Before the Peasant change merges or ships, land and tag
the schema contract, re-pin Peasant to that release, and verify the implementation
against it. Local handler structs are not a substitute for the canonical contract.

See [`docs/contract/versioning-procedure.md`](docs/contract/versioning-procedure.md).

### Schema versioning

The PublishRequest schema version is defined in `internal/defaults/schema.go` as `PublishSchemaVersion`. Bump this constant for a wire-format change; the versioned OpenAPI specs are regenerated in the `github.com/peasant-labs/schema` module (peasant has no schema-gen command), and peasant re-pins the module afterwards.

## Schema versions explained

Peasant uses three distinct schema versions for different data stores and APIs:

| Schema | Location | Current | Purpose |
|--------|----------|---------|---------|
| **Database** | `internal/store/migrations.go` | v41 | SQLite `peasant.db` tables and columns |
| **Metadata** | `internal/ingest/metadata.go` | v3 | `{sessionId}--metadata.json` files |
| **Publish (content contract)** | `internal/defaults/schema.go` | `"0.1.1"` (`PushContractVersion`) | `peasant village push` wire format; negotiated against the village's `[Min, Current]` window |

> Distinct from the **`github.com/peasant-labs/schema` module version** (`v0.1.0`, published), which is how
> peasant and village pin the shared types — bumped in lockstep at each release (tag the schema module → regen OpenAPI/TS → deploy village → re-pin).

### When to bump each schema

| Schema | Bump when | Example change |
|--------|-----------|----------------|
| **Database (vN)** | Adding tables, columns, or constraints to SQLite | New `tags` table → v9 |
| **Metadata (vN)** | Changing the JSON structure written to `--metadata.json` | New field in `UnifiedMetadata` |
| **Publish ("M.m")** | Changing the JSON structure sent to village API | Breaking change to `PublishRequest` |

### Database migration workflow

New database features require a migration in `internal/store/migrations.go`:

```go
// internal/store/migrations.go
var migrations = []Migration{
    {Version: 1, DDL: "CREATE TABLE ...", Description: "initial schema"},
    // ...
    {Version: 10, DDL: "CREATE TABLE new_feature...", Description: "new feature"},
}
```

Run verification after migrations:

```bash
./peasant harvest verify
```

### Database verification

SQL scripts for querying and verifying the database are in `scripts/query-db.sql`:

```bash
# Run a specific query
sqlite3 ~/.local/share/peasant/peasant.db < scripts/query-db.sql

# Or run individual queries
sqlite3 ~/.local/share/peasant/peasant.db "SELECT COUNT(*) FROM sessions;"
sqlite3 ~/.local/share/peasant/peasant.db "PRAGMA table_info(sessions);"
```

The script includes queries for:
- Database overview (table list, row counts)
- Sessions (recent, by provider, pushed, tagged)
- Session entries (by type, depth, tool usage)
- Session metrics (costs, outcomes)
- Daily summaries (by date, provider, project)
- Models (from models.dev)
- Session entries ext (EAV attributes)
- Ingest/push logs
- Debug checks (orphaned rows, duplicates)

## License

Peasant is licensed under the **Apache License, Version 2.0** (`Apache-2.0`). The full
text is in [`LICENSE`](LICENSE).

This covers the Peasant software itself. It is separate from the **transcript
licenses** (`CC0-1.0` / `CC-BY-4.0` / `CC-BY-SA-4.0`) that you attach to session data
you publish with `peasant village push --license`; those govern the content you share,
not this tool.
