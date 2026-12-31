# Sessions (`peasant sessions`)

`peasant sessions` inspects the sessions peasant has ingested into the local
analytics database. It is the terminal-first counterpart to the web dashboard:
`list` answers *"what sessions do I have?"*, `context` answers *"what happened
around this point in one session?"*, and `prompts` answers *"what did the person
ask for?"*.

> **`sessions context` vs `export sessions`:** `sessions context` produces
> **human-readable terminal rendering** of a window of a transcript. `peasant
> export sessions` produces a **machine-readable JSON full-dump**
> (`SessionDetailPayload`) for tooling and the annotation pipeline. Reach for
> `context` when reading, `export` when piping.

## Prerequisites

- `peasant` binary built: `make build`
- Sessions ingested: `peasant ingest` (populates `sessions` and, via the indexer,
  `session_entries`)

## `peasant sessions list`

List ingested sessions, most recent first, as a table (or JSON).

```bash
peasant sessions list
peasant sessions list --limit 50
peasant sessions list --harness claude-code --since 7d
peasant sessions list --project peasant --sort tokens
peasant sessions list --include-subagents
peasant sessions list --has subagent,mcp --min-turns 5 --max-turns 200
peasant sessions list --json | jq '.[].id'
```

Flags:

| Flag | Default | Meaning |
|------|---------|---------|
| `--limit <n>` | `20` | Maximum sessions to show (`0` = no limit) |
| `--harness <h>` | — | Filter by harness wire value (any known harness; see [`bestiary.md`](bestiary.md#known-harnesses-declared-support-and-this-build)) |
| `--project <name>` | — | Filter by project name (matches git remote URL or directory basename) |
| `--tag <tag>` | — | Filter by session tag (see [Tags](#peasant-sessions-tag)) |
| `--since <when>` | — | Sessions starting after a date (`7d`, `24h`, `2026-01-01`) |
| `--until <when>` | — | Sessions starting before a cutoff; a date includes its entire UTC day, while an RFC3339 timestamp is the exact exclusive cutoff |
| `--has <facet>[,<facet>...]` | — | Only sessions where every named facet holds; repeat it or use commas |
| `--min-turns <n>` | — | Only sessions with at least `n` turns, using the `turns` column |
| `--max-turns <n>` | — | Only sessions with at most `n` turns, using the `turns` column |
| `--sort <field>` | `date` | Sort by `date`, `turns`, `tokens`, or `project` |
| `--reverse` | — | Ascending instead of descending |
| `--json` | — | Emit a JSON array instead of a table |

Use `--harness` with the canonical harness values; see
[`docs/bestiary.md`](bestiary.md) for the full harness set and display names.

An RFC3339 `--until` timestamp no longer has 24 hours added to it. Use a date
alone when you want to include the whole UTC day.

### Workflow facets

A facet says what happened inside a session. Peasant reads it from the stored
entries when the command runs, so nothing needs a re-index. An unknown facet, a
negative turn bound, or `--min-turns` above `--max-turns` exits with status 2
before the store opens. `--limit` applies after the facets.

| facet | holds when |
|---|---|
| `subagent` | The session has a child session, or it called the `Task` or `Agent` tool. |
| `skill` | The session ran a custom slash command, or it called the `Skill` or `skill` tool. |
| `mcp` | It called a tool whose name starts with `mcp__`. |
| `compact` | Its context was compacted: a compact boundary, or a compaction summary from Codex or OpenCode. Typing `/compact` alone does not count. |
| `clear` | A `/clear` command is recorded in the session. |
| `model-switch` | Its assistant turns observed more than one model. Claude Code's `<synthetic>` marker does not count as a model. |
| `background` | A tool call's input sets `run_in_background` to true. |
| `partial` | The session's active generation is marked partial. An older generation does not count. |

A facet can only report what the harness recorded. `mcp` sees only tool names
that start with `mcp__`, so a harness that names its MCP tools another way is not
matched. OpenCode's current format stores no model on its assistant turns and no
marker on a model switch, so `model-switch` does not hold for those sessions.

With `--json`, each row carries `facets`: every facet that holds, not only the
ones requested, in the order of the table above. It is `[]` when none holds. The
table output does not read facets unless `--has` asks for them.

## `peasant sessions context`

Show a window of transcript entries centered on a target entry, for reading what
happened around a specific point in a session.

```bash
# List recent sessions to pick one (when --session is omitted)
peasant sessions context

# Show 3 entries before/after entry_index 42
peasant sessions context --session <session-id> --turn 42

# Widen the window to 10 on each side
peasant sessions context --session <session-id> --turn 42 -C 10

# Compact tool-call rendering, or hide tool calls entirely
peasant sessions context --session <session-id> --turn 42 --format-tool-calls compact
peasant sessions context --session <session-id> --turn 42 --format-tool-calls quiet

# JSON for tooling
peasant sessions context --session <session-id> --turn 42 --json
```

Flags:

| Flag | Default | Meaning |
|------|---------|---------|
| `--session <id>` | — | Session to inspect (omit to list recent sessions to pick from) |
| `--turn <n>` | `0` | Target `entry_index` — the **raw DB index**, not a dense ordinal; `0` = first indexed entry |
| `-C, --context <k>` | `3` | Entries to show before and after the target, clamped to session boundaries |
| `--format-tool-calls <mode>` | `verbose` | `verbose` (full box), `compact` (one line), or `quiet` (hidden) |
| `--json` | — | Emit JSON instead of terminal rendering |

Each depth-0 and depth-1 entry is rendered on its own line; depth-1 entries are
indented and tool entries use box-drawing characters. `--turn` indexes by raw
`entry_index` (the value stored in `session_entries`), so it lines up with the
indices reported elsewhere rather than a re-counted ordinal.

`parent_index` names the parent entry. For a depth-1 entry it is the enclosing
depth-0 turn. For a depth-0 entry it is empty. A harness message graph, when one
exists, is carried on the entry `parent_entry_id` link instead: OpenCode records
a depth-0 message's parent message there. Renderers decide nesting by `depth`.

## `peasant sessions prompts`

Print only what the person typed in one session, in entry order. Use it to read
a session's requests before you publish it, without the harness text that
`context` and `export` include.

```bash
peasant sessions prompts <session-id>
peasant sessions prompts <session-id> --max-chars 200
peasant sessions prompts <session-id> --include-commands
peasant sessions prompts <session-id> --json | jq -r '.prompts[].text'
```

Flags:

| Flag | Default | Meaning |
|------|---------|---------|
| `--max-chars <n>` | `0` | Cut each prompt to `n` characters, on a character boundary (`0` = no cut). A cut prompt has `truncated: true` |
| `--include-commands` | — | In the text view, print a command entry's stored text instead of `/name args`. The JSON `command` field is always present |
| `--json` | — | Emit one JSON document instead of text |

The selection is the stored fields: `role = user`, `depth = 0` and
`entry_type = text`. The command adds no classification of its own. An entry
that a harness injected is left out only when ingest stored it as system
content. If a wrapper still reaches `role = user`, such as an IDE note from
Claude Code, the command lists it; the fix belongs in the indexer.

A slash-command or skill invocation stays in the list with `command` set, and
its `text` is `/name args`.

```json
{
  "warnings": [],
  "sessionId": "11111111-2222-4333-8444-555555555555",
  "parentSessionId": null,
  "promptCount": 2,
  "prompts": [
    { "entryIndex": 0, "timestamp": "2026-10-29T10:00:00Z", "text": "fix the widget", "truncated": false, "command": null },
    { "entryIndex": 9, "timestamp": "2026-10-29T10:12:00Z", "text": "/review 12", "truncated": false,
      "command": { "name": "review", "args": "12" } }
  ],
  "note": ""
}
```

- A subagent session has no human prompts. Its first user entry is the parent
  agent's instruction. The command lists the entries it finds, sets
  `parentSessionId`, and says so in `note`.
- A session with no prompts exits 0 with `prompts: []`, the empty code
  `no_matching_entries`, and a `note` that says why.
- A session whose capture is a bounded preview gets the warning
  `capture_bounded`: a long prompt may be cut. Text is otherwise whole, not the
  2,000-byte preview that `context` shows.
- A session that is not indexed is an error, exit 1, with the same text as
  `sessions context`.

The output is local and is not redacted.
## `peasant sessions grep`

Search the stored entries of many sessions for a literal string or a regular
expression. Use it to find which sessions printed a credential, or where a topic
came up, without exporting every session. Pass a hit's session id and entry
index to `sessions context --session <id> --turn <n>` to read around it.

```bash
peasant sessions grep AKIA
peasant sessions grep --regexp 'AKIA[0-9A-Z]{16}' --role tool --since 30d
peasant sessions grep --ignore-case 'password' --project peasant --json
peasant sessions list --json --limit 20 | peasant sessions grep TODO --sessions-from -
```

Flags:

| Flag | Default | Meaning |
|------|---------|---------|
| `--regexp` | — | Treat the pattern as a Go (RE2) regular expression. The default is a literal substring |
| `--ignore-case` | — | Match without regard to case |
| `--role <r,...>` | — | Only search these roles: `user`, `assistant`, `tool`, `system` |
| `--entry-type <t,...>` | — | Only search these entry types: `text`, `tool_use`, `tool_result`, `thinking`, `system`, `error`, `result` |
| `--max-matches <n>` | `100` | Stop after this many matches (`0` = no limit) |
| `--max-per-session <n>` | `10` | Keep at most this many matches per session (`0` = no limit) |
| `--snippet-chars <n>` | `200` | Characters of text in each snippet, from 1 to 2000 |
| `--sessions-from <file\|->` | — | Search only these sessions. Intersects with the filters below |
| `--session <id>` | — | Search one session. Cannot be combined with `--sessions-from` |
| `--project`, `--since`, `--until`, `--harness` | — | The same filters as `sessions list` |
| `--json` | — | Emit one JSON document instead of one line per match |

The text view prints one line per match, with control characters shown as
escapes:

```text
<session id> [<entry index>] <role> depth=<n>  <snippet>
```

```json
{
  "warnings": [],
  "pattern": "AKIA",
  "mode": "literal",
  "ignoreCase": false,
  "matches": [
    {
      "sessionId": "11111111-2222-4333-8444-555555555555",
      "entryIndex": 17,
      "role": "tool",
      "depth": 1,
      "field": "tool_output",
      "snippet": "…text around the match…",
      "snippetTruncated": true
    }
  ],
  "sessionsScanned": 117,
  "truncated": false,
  "reason": ""
}
```

- The search covers entry content, tool input and tool output. `field` names
  which one. Each field of an entry reports its first match.
- Every session is in scope, subagent sessions included.
- When a limit drops a match, `truncated` is true and `reason` names the limit.
- When nothing matches, `matches` is `[]`, the command exits 0, and `reason`
  says why. `empty_code` is `no_matching_entries`, `filters_excluded_all` or
  `store_has_no_sessions`.
- A session that holds only bounded previews is searched as stored and gets the
  warning `capture_bounded`, so a match past the preview cannot be found.
- An id in `--sessions-from` that the store does not hold, and a session that
  cannot be searched to its end, get the warning `session_refused`. The search
  goes on.

The command prints text from the store and does not redact it. The output is
local and is as sensitive as `sessions context`. It does not search session
files on disk.

## `peasant sessions review`

Before you publish a session, `sessions review` shows three things: what Peasant
hides for you, what needs your decision, and what nobody checked. It builds the
same two parts `village push` uploads, tool results and provider fields included,
and reads those. It writes and sends nothing, and it does not stop a publish on
its own.

```bash
peasant sessions review --session <id>
peasant sessions review --session <id> --details
peasant sessions review --session <id> --owner-email you@example.org
peasant sessions list --json --limit 20 | peasant sessions review --sessions-from - --json
```

- **Hidden for you** counts the different values redaction replaced. The same
  address in forty turns is one item.
- **Your call** counts what is published unless you act: images that tools
  returned, and the findings below. `--details` lists each one with its turns.
- **Stays here** counts the images you attached to messages. They are not
  published. An image a tool returned is, inside the tool's result.
- **Not checked** is always there. No rule finds names, places, faces or private
  talk, or reads the text in an image. Identifiers and a provider's encrypted
  data are not searched, and an encoded file that is not an image, such as a PDF,
  is not listed.

A session that cannot be published says so first, for example when it is over the
64 MiB publishing limit.

| kind | what it found |
|---|---|
| `credential_assignment` | A secret-named `name: value` whose value is long, high in entropy, and known to no rule; a password-named value with symbols in it or no digit; or a password written on a `mysql -p<password>` command line. |
| `credential_file_output` | A tool result from reading a credential-shaped file, a tool call that writes content to one, or a tool result listing two or more secret-named `NAME=value` lines. |
| `foreign_email` | An address that survived redaction and is not yours, in a prompt, an assistant reply, a tool call's input or a tool result. Your addresses are your git identity and each `--owner-email`. |
| `shareable_document_link` | A link on a closed list of document hosts that anyone holding it can open. |
| `redaction_residue` | A hit from the redaction module's residue rules. Some are advisory: see below. |

The rules are closed lists, kept in `internal/sessionreview`:

- A credential-shaped file is one named `.env`, `.netrc`, `.npmrc`, `.pgpass`,
  `.pypirc`, `credentials`, `credentials.json`, `.credentials.json`,
  `application_default_credentials.json`, `auth.json`, `id_rsa`, `id_ed25519`,
  `secrets.json`, `secrets.yaml`, `secrets.yml`, `service-account.json`,
  `service_account.json` or `token.json`; any `.env.<name>`, such as
  `.env.local` or `.env.production`, except a template ending in `.example`,
  `.sample`, `.template` or `.dist`; and a path ending in `.kube/config`. A
  Write or Edit call that writes content to one is a finding on the call, as
  reading one is a finding on its result.
- A password-named value belongs to a name ending in `password`, `passwd`,
  `passphrase`, `secret` or `token`, such as `DB_PASSWORD` or `client_secret`.
  Its value may hold symbols and no digit, but it must be at least 8
  characters, not low in entropy, and not a placeholder, a `$` reference, a
  path, a URL, an identifier such as `hashedPassword`, or a code expression.
  A name that only contains the word, such as `PASSWORD_MIN_LENGTH` or
  `TOKEN_TTL`, does not count.
- An inline password is the value of `-p` written against the flag on a
  `mysql`, `mysqldump`, `mysqladmin`, `mariadb` or `mariadb-dump` command line.
  A `-p` followed by a space asks for the password and is not a finding.

Before the patterns run, a JSON tool result or input is decoded to its
strings, so an escaped newline is a line again, and the line numbers a Read
tool prints ahead of each line (`     1<TAB>` or `1→`) are removed.

Some `redaction_residue` findings are advisory. A closed allowlist of the
redaction module's residue rules hits ordinary git, go and build output
(commit ids, `sha256:` digests, `go: downloading` and test lines, and the git
branch and remote listings that standard redaction keeps on purpose):
`residue_base64_long`, `residue_hex_long`, `residue_go_import_path`,
`residue_git_branch_output`, `residue_git_remote_ssh` and
`residue_git_remote_https`. A finding from one of them is listed with
`"advisory": true`, and it never changes a session's status from `clean` or
makes the review exit 4. Every other finding blocks and carries
`"advisory": false`, including every other residue rule, such as
`residue_bearer_token`, and any residue rule the module adds later until it is
allowlisted. The summary's `findings` counts every
finding and its `advisory` counts the advisory ones.

Encoded image data is an image and never a finding. The same value in many turns
is one finding, and all hits of one advisory rule in a session are one finding.

A finding shows a masked preview, such as `secret_key=**** (len 32-63)`, and
never the matched text. An address keeps only its top-level domain
(`***@***.de`), and a link on a tenant host only the host's fixed suffix
(`****.sharepoint.com/:w:/****`). A title that holds a finding is not shown.

In the `--json` document, `findings` and `images` carry a stable `code`, the first
turn in `entryIndex`, up to 20 turns in `entryIndexes`, and the number of places
in `count`. `entryIndex` is -1 for text in no turn, and `part` then says where it
is: `details` or `earlier_history`. `decisions` counts the open items by `code`,
`hidden` counts what redaction replaced, `reasonCode` says why a session cannot be
published, and `next` is the command to run next.

Each session gets a status. `clean` means it was read in full and nothing
blocking was found; it can still list advisory findings and images. `findings` means it
has at least one blocking finding. `error` means it could not
be checked or cannot be published, and `reason` says why: a session stored only as
a bounded preview is an error, never clean. A session's subagent sessions are reviewed with it, as
`village push` sends them with it, so its status covers them. A finding's
`sessionId` names the session it is in, and `subagents` counts the subagent
sessions reviewed.

The exit status is 0 when every session is clean, advisory findings or not, 4
when at least one has blocking findings and none failed, and 1 when at least one could not be reviewed. With
no session named it exits 2 and reads nothing.

The `--json` document can be piped into a command that takes `--sessions-from`,
which then takes only the clean sessions.
[The CLI contract](cli-contract.md#piping-a-review-into-a-publish) explains why
that holds even when the shell ignores the exit status.

## `peasant sessions tag`

Session tags are free-form labels you can attach to sessions and then filter on
with `sessions list --tag`.

```bash
peasant sessions tag add <session-id> <tag>      # add a tag
peasant sessions tag remove <session-id> <tag>   # remove a tag
peasant sessions tag set <session-id> <tags...>  # replace all tags
peasant sessions tag list <session-id>           # show a session's tags
```

## See also

- [`docs/cli/peasant_sessions_list.md`](cli/peasant_sessions_list.md),
  [`docs/cli/peasant_sessions_context.md`](cli/peasant_sessions_context.md),
  [`docs/cli/peasant_sessions_prompts.md`](cli/peasant_sessions_prompts.md),
  [`docs/cli/peasant_sessions_grep.md`](cli/peasant_sessions_grep.md),
  [`docs/cli/peasant_sessions_review.md`](cli/peasant_sessions_review.md) —
  auto-generated flag references
- [Annotation CLI reference](cli/peasant_annotate.md) — commands for creating and importing
  annotations
- [`docs/bestiary.md`](bestiary.md) — harness identifiers used by `--harness`
