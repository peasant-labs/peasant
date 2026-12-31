# The CLI contract for scripts and agents

This page describes what a peasant command promises a program that drives it: a
shell script, a CI job, or a coding agent. The rules are implemented once, in
`internal/clicontract`, and a command follows them by calling that package.

Not every command follows every rule yet. The table at the end lists which
commands do today.

## The five rules

1. **`--json` prints one document.** With `--json`, stdout holds one JSON
   document and nothing else.
2. **stdout is data only.** Notes, progress and warnings go to stderr. With
   `--json`, every warning is also inside the document, in `warnings`.
3. **`--sessions-from <file|->` takes a list of sessions.** It reads session
   ids from a file, or from standard input when the value is `-`.
4. **`--dry-run` never prompts and never writes.** A command that has no safe
   dry run does not offer the flag.
5. **An empty result is a success with a reason.** It exits 0 and the document
   carries a typed reason. A failure exits non-zero.

## Exit statuses

| status | meaning |
|---|---|
| 0 | The command succeeded. An empty result is a success. |
| 1 | The command failed after it had started its work. |
| 2 | The command refused how it was called: flags that cannot be combined, a flag value outside its closed set, a `--sessions-from` input it cannot read, or a confirmation it cannot ask for. Nothing was attempted. Fix the call; retrying it unchanged fails again. |
| 3 | `village push`, `village share`, `village unshare` or `village delete` stopped before it sent peasant online anything to change. Nothing was published, shared, unshared or deleted, and nothing was recorded as published. |
| 4 | `sessions review` ran to the end and found residue. No session failed, and at least one has blocking findings. Advisory findings alone never make it exit 4, and neither do images. A session it could not check, or that cannot be published, makes it exit 1 instead. |
| 130 | ctrl+c stopped the command at a question. The line on the terminal says what was not done. |
| 143 | A terminate signal stopped the command at a question, in the same way. |

Status 2 is raised by the refusals that `internal/clicontract` owns. An unknown
flag or a flag with a missing value is reported by the flag parser and still
exits 1. `village push`, `village share`, `village unshare` and `village delete` are the exception: they exit 3,
because their callers read the status as whether anything was sent.

## Session ids in: `--sessions-from`

`--sessions-from` reads a file, or standard input when the value is `-`. It
accepts four shapes and picks one from the first character that is not a
space:

- **One id per line.** Blank lines and lines that start with `#` are skipped.
- **A JSON array of ids**, for example `["a1b2...", "c3d4..."]`.
- **A JSON array of objects.** Each object gives its `id` key, or else its
  `session_id` key, or else its `sessionId` key. This is the array
  `peasant sessions list --json` prints, so its output can be piped straight in.
- **A `sessions review --json` document.** An object with a `sessions` array,
  each element carrying `sessionId` and `status`. Any other object is refused.

From a review document only the sessions with status `clean` are taken. The same
rule holds for any array object whose `status` is a review status (`clean`,
`findings` or `error`), whichever of `id`, `session_id` or `sessionId` names
it, so `jq .sessions` or renaming the key does not remove it. An object with
`sessionId` and a status outside that set is refused. A reshaped review is
refused rather than read:

- an object shaped as a review finding (it carries `entryIndex`, or `kind` and
  `rule`), such as a `jq` projection of `.findings[]`;
- a review row that lost its `status` but kept its `findings`;
- an object whose `id`, `session_id` and `sessionId` keys disagree;
- an object that gives a key twice, or a key that differs from `id`,
  `session_id`, `sessionId`, `status`, `sessions`, `findings`, `entryIndex`,
  `kind` or `rule` only in case. Keys are matched exactly.

Each session left out is reported by the
receiving command as a `session_refused` warning, and a run continues with the
clean ones. When no session is clean the input is refused with exit status 2,
and the refusal names each session and its status (`village push` exits 3 for
this refusal, as for its others).

A repeated id is used once, at its first position. An input in any other shape
is refused with the line or array index of the fault. An input that names no id
at all is refused: a list that selects nothing never widens to every session.

`--sessions-from` replaces the other ways to choose sessions. It cannot be
combined with `--session` or `--all`, except on `village push`,
`village share` and `village unshare`, where `--session` adds to the list: the repeated `--session` ids come first, then the
list, each id once. A filter such as `--since` on `sessions grep` is not a way
to choose sessions: it intersects with the list.

```sh
peasant sessions list --json --limit 20 | peasant export sessions --sessions-from - --output-dir out --json
```

### Piping a review into a publish

```sh
peasant sessions list --json \
  | peasant sessions review --sessions-from - --json \
  | peasant village push --sessions-from - --dry-run --json
```

`sessions review` exits 4 when it finds residue, and it still prints its
document. In a shell pipe without `set -o pipefail`, that status is not seen and
the next command runs anyway. This is why the clean-only rule lives in the
reader: the session with findings stops at `--sessions-from`, whatever the shell
did with the exit status. A session whose only open item is an image from a tool
is `clean`, so read `decisions` too before you publish from a script. Use `set -o pipefail` when a script must also stop on
findings. A review that writes nothing to the pipe, such as a usage error,
leaves an empty input, which the next command refuses.

The status of a review entry covers the session's subagent sessions, because
`village push` sends them with it. Naming a session with `--session` on
`village push` is your own choice and is not filtered.

## Warnings and empty results out

Every JSON document from a command that follows rule 2 carries these fields at
its top level:

| field | type | when |
|---|---|---|
| `warnings` | array | Always. It is `[]` when there are none, never `null`. |
| `empty_code` | string | Only when the result is empty. |
| `empty_reason` | string | Only when the result is empty. A sentence saying why and what to do next. |

Each warning is an object:

| field | meaning |
|---|---|
| `code` | One of the warning codes below. |
| `message` | What happened, in a sentence. |
| `session_id` | The session the warning is about, when it is about one. |

The same warning is printed on stderr as `warning: session <id>: <message>` or
`warning: <message>`.

Warning codes:

| code | meaning |
|---|---|
| `session_refused` | A session the command was asked for and did not process. |
| `index_stale` | A result read from an index that is behind its sources. |
| `index_maintenance_pending` | Index maintenance is due and has not run. |
| `filter_ignored` | A filter the command accepted and did not apply. |
| `capture_bounded` | A session whose stored text is a bounded preview, or whose capture lacks content, so a read of it is not whole. |

Empty codes:

| code | meaning |
|---|---|
| `store_has_no_sessions` | The local store holds no session. |
| `filters_excluded_all` | Sessions exist, and the filters, selection or scope excluded every one. |
| `input_list_was_empty` | The input list named nothing to act on. |
| `nothing_changed` | There was nothing new to do. |
| `not_fetched_yet` | A local copy of state from peasant online has not been fetched yet. |
| `no_matching_entries` | Stored sessions were read, and no entry met the command's selection. |

Both sets are closed. A new code is added to the set before any command prints
it.

## Prompts

A command that would ask for confirmation decides in this order:

1. With `--dry-run`, it does not ask, and it changes nothing.
2. With `--yes`, it proceeds without asking.
3. With `--json`, or with no terminal to answer, it refuses with exit status 2
   and a message naming `--yes`. Under `--json` a prompt would corrupt the
   document on stdout, so it is never shown.
4. Otherwise it asks.

ctrl+c ends any question at once, and so does a terminate signal. The command
prints one line that says what it did not do, such as `stopped. nothing was
deleted.`, and exits 130 or 143. Later input stays for the shell.

Every command that has `--yes` also accepts `-y`.

`village push` has its own public-consent rule. A public push needs `--yes`
(or `--non-interactive`) or a `y` at its prompt. Under `--json` without `--yes`
a public push is refused before any request to peasant online, exits 3, and
names `--yes` in the document's `refusal` field.

A push by hand, without `--yes`, does not publish a session that holds a
possible password you have not decided about. The other sessions are published,
and the command exits 1. `peasant sessions review --details` lists what was
found. With `--yes` the session is published, and the command says afterwards
which session held one. `--yes` is for scripts: an agent must not use it to skip
the decision. Automatic publishing never holds a session for this. A publish
from the dashboard or from `peasant kickstart` holds such a session too.

Every publish, automatic publishing included, holds a session in which
something you redacted cannot be found where it was. After a session is pruned,
the same holds for short texts you redacted in it, because Peasant does not keep
them: you redact them again and say that you are done. The command says which of
the two it is, and nothing of the session is sent until you have reviewed it.

`village share` has no consent exception and follows the same order, with one
difference: its refusal exits 3, like the other `village share` stops, and under
`--json` it names `--yes` in the document's `refusal` field. A run with nothing
to ask, because every collective already has a share, shows no prompt.

`village unshare` never asks, because a transcript can be shared again on peasant
online.

`village delete` always asks, and has no `--yes`. Where it cannot ask, under
`--json` or without a terminal, it exits 3, deletes nothing, and gives the
command to run after the person has said yes to that transcript, in the
document's `confirm_command` field under `--json`. The code in its `--confirm`
stands for the transcript, its title, who can read it and the exact subagent
transcripts, as they were shown. The command reads all of that again, and
deletes nothing when the code does not match. A change in the moment between
that last read and the deletion cannot be seen, because peasant online cannot
be told what is expected. The command therefore reads the list once more after
the deletion, and exits 1 and names any other transcript that is gone too. A
transcript that was published in that same moment cannot be named. An agent shows the person what would be deleted and asks before it
runs the command. At a terminal the command also reads everything again after
the yes, and asks again when something changed.

## What a refusal from peasant online says

When peasant online refuses a request with a sentence written for people, a
`village` command shows only that sentence. The operation, the HTTP status and
the code stay in the `--json` document and in the push error log. A refusal
without such a sentence keeps the operation, the status and peasant online's
short error text. The body itself is never printed. When it has no error text,
the `--json` document and the log keep its first 200 characters, without markup.

## The `village share` document

`village share` offers transcripts you already published to collectives. It
calls only the share route and reads, so it uploads nothing, changes no
visibility or license, reads no auto-publish rule, and takes nothing back. Its
`--json` document has these keys, with `warnings` and the empty fields beside
them:

| key | meaning |
|---|---|
| `dry_run` | Whether the run was a dry run. |
| `needsConfirmation` | On a dry run only: whether the same run needs a confirmation, because `--yes` is absent. |
| `collectives` | The collectives `--collective` named, as `{id, name}`. |
| `transcripts` | One entry per transcript, with `transcript_id`, `steps`, and when known `session_id`, `url` and `visibility`. |
| `errors` | One `{ref, message}` per reference or session that did not resolve to a transcript. |
| `refusal` | Why a run stopped before it shared anything. Only on such a run. |

Each step is the Local API's step object, with its camelCase `collectiveId`. A
collective that already has a share is `skipped` with a reason: an approved or
pending share is held, and a rejected or taken-back share is not asked again. A
dry run reports `not_attempted` with the reason `dry run: would share`, makes
only reads, and writes nothing. With nothing to ask, `empty_code` is
`nothing_changed`.

The command exits 0 when every step is `succeeded`, `pending_approval` or
`skipped`, and also when a prompt is declined. A target that does not resolve,
or whose transcript cannot be read, does not stop the other targets. When the run
sent at least one share request and a step failed or a target did not resolve,
it exits 1. When it sent no share request, it exits 3 whatever stopped it: a
refused call, a confirmation it cannot ask for, a missing login, an unreadable
store, a `--collective` that is unknown, ambiguous, or not one you belong to, or
every target failing before a request. A dry run sends no request, so a dry run
with a failed target also exits 3. Every exit-3 run names its cause in the
document's `refusal` field.

## The `village unshare` document

`village unshare` takes your own transcripts out of the collectives that
`--collective` names, or out of every one with `--all-collectives`. The subagent
transcripts leave the same collectives, also when the transcript itself is not
there, and with `--all-collectives` every collective they are in. When they cannot be counted, the run
changes nothing and exits 3. Its `--json` document has these keys, with `warnings` and the empty fields beside them:

| key | meaning |
|---|---|
| `collectives` | The collectives the run acted on, as `{id, name}`. |
| `transcripts` | One entry per transcript of yours, with `transcript_id`, `title`, `steps`, and what peasant online said afterwards: `visibility`, `readers`, a sentence that says who can read it, and `collectives`, those that still have it, as `{id, name, status}`. |
| `transcripts[].subagents` | One entry, with the same fields, per subagent transcript that a change was meant for, or that other people can still read. |
| `errors` | One `{ref, message}` per reference that did not resolve to a transcript of yours, with `status`, `code` and `detail` when peasant online refused it. |
| `notes` | What else a person should know. |
| `refusal` | Why a run changed nothing and exited 3. Only on such a run. |

Each step is a `remove_collective`. A collective that does not have the
transcript is `skipped`, and nothing is sent for it. An entry whose change or
closing read failed has an `error`, `{message, status, code, detail}`. When the
closing read failed, `visibility` and `readers` are absent. With nothing to do,
`empty_code` is `nothing_changed` and the run exits 0. It exits 1 when it sent a
change and anything failed, and 3 when it sent none and anything failed. Running
the same command again is safe.

## The `village delete` document

`village delete` deletes one transcript of yours from peasant online.

| key | meaning |
|---|---|
| `transcript_id`, `title`, `visibility`, `readers`, `collectives` | The transcript, and who could read it before the deletion. |
| `subagents` | How many subagent transcripts go with it. Absent when they were not counted, and then nothing is deleted. |
| `deleted` | Whether the transcript is gone from peasant online. |
| `subagents_left` | The ids of counted subagent transcripts that are still online after the deletion. Absent when that is not known. |
| `also_gone` | The ids of other transcripts of yours that were online before the deletion, were not shown, and are gone after it. |
| `confirm_command` | The command that deletes it, for after the person said yes. Only when the run could not ask. |
| `error` | What failed, as `{message, status, code, detail}`. |
| `notes` | What else a person should know. |
| `refusal` | Why a run deleted nothing and exited 3. Only on such a run. |

It exits 0 when the transcript and every counted subagent transcript are gone,
and also when the question is answered with no. It exits 1 when it asked for the
deletion and anything went wrong, also when the transcript is gone and a subagent
transcript is not, or when more is gone than was shown.

## The `village push` plan

When `village push` is given `--session` or `--sessions-from`, its `--json`
document gains these keys beside the ones it always had:

| key | meaning |
|---|---|
| `dry_run` | Whether the run was a dry run. |
| `collectives` | The collectives `--collective` named, as `{id, name}`. |
| `visibility` | The visibility the run publishes at. |
| `needsConfirmation` | Whether the same run without `--dry-run` would ask before it publishes, because `--collective` skips the auto-publish rules and `--yes` is absent. |
| `plan` | One entry per requested session, in request order. |

Each plan entry has `session_id`, `verdict`, `selectedBy` (`request`, or
`parent` for a subagent session that travels with its main session) and, when
there is one, `reason`, `detail`, `title`, `next` and `shares`. A main
session's subagent sessions are listed in its `subagents`, the whole tree of
them, a subagent session's own subagent sessions included, each with
`selectedBy: parent`; with `--without-subagents` the entry counts the whole
tree in `subagentsOmitted` instead.

A subagent session pulled in with a named session follows that session's
saved-selection decision rather than its own branch: subagent sessions often
run on auto-named worktree branches, or after a branch switch, that the saved
selection never chose to exclude. The inheritance holds only while the named
session passes the selection and is ready, so the run sends it; the subagent
session's own readiness and every other filter still apply. Its entry carries
`selectionInheritedFrom: <named session id>` only where its own branch would
have been excluded. A subagent session named on its own keeps its own
selection check. Each
share names `collective_id`, `step` (`add_collective`) and `would` (`share`);
a real run adds `outcome` and, for a skipped or failed share, `reason`.

Verdicts: `will_publish`, `will_update`, `unchanged`, `held`, `excluded`,
`not_ready`, `unknown_session`, `failed`. Reasons: `not_in_store`,
`outside_repository`, `harness_mismatch`, `branch_selection_excluded`,
`needs_ingest`, `cohort_not_ready`, `latest_attempt_kept`,
`unchanged_content`, `transcript_is_public`, `no_metrics`, `no_model_reply`,
`too_large_to_publish`.
Both sets are closed. `needs_ingest` names the forced harvest that re-indexes
the session; `no_model_reply` is a session that has not reached a model (it
holds no assistant reply yet, only setup or local commands), so its source
names no model, which peasant online requires. A later reply in the session
can add one, which the next harvest records; a harvest alone cannot.
`too_large_to_publish` is a session whose transcript entries or content
document is larger than the 64 MiB publication redaction input cap; its detail
names the document's size and the cap, and no harvest can clear it.

With a plan, the counts are the tally of the plan and nothing else. Every
entry, each subagent session included, adds one to exactly one count, so the
counts add up to the number of entries:

| count | the entries with verdict |
|---|---|
| `new` | `will_publish` |
| `updated` | `will_update` |
| `skipped` | `unchanged` |
| `held` | `held` |
| `errors` | `failed`: the run tried the session and could not send it |
| `not_ready` | `not_ready`: the session is not ready to publish; its `reason` and `detail` say why |
| `excluded` | `excluded`: the run's own narrowing left the session out |
| `unknown_session` | `unknown_session` |

`not_ready`, `excluded` and `unknown_session` appear only with a plan. A push
that names no sessions keeps the counts it always printed, and there a session
that is not ready counts in `errors`. The text summary prints the same counts, and the push error log and the `--profile-output` outcome read them too: with a plan, a session that is not ready was not sent, which is not an error, so it alone writes no error log and does not fail the profile. The exit status reads the same counts: a run that reached peasant online exits 1 when `errors` is above zero (an upload error, an upload peasant online refused, or a failed share), and a session that is `not_ready`, `excluded` or `unchanged` never makes it exit 1. A push that names no sessions decides the same way from its `sessions`, leaving out those that were not ready.
The `sessions` list still holds only the sessions the run sent or tried to
send, so it can be shorter than the plan.

`village push` reports every refusal it makes before it sends peasant online
anything to write with exit status 3, a refusal of how it was called included:
an unreadable `--sessions-from` list, a session id the store does not hold, an
unknown collective (found by the one read, `GET /api/v1/collectives`, that
resolves the names), or a `--collective` confirmation it cannot ask for. Under
`--json` the refusal is also in the document's `refusal` field.

## Which commands follow the contract today

| command | follows |
|---|---|
| `export sessions` | `--sessions-from` (the earlier `--session-from-file` still works, unlisted), `--json` with `warnings`, `refused` and `refusal_reasons` counts in the document, and one stderr summary line for a run over more than one session, such as `2 of 3 sessions exported, 1 refused: 1 strict_capture_refused; peasant harvest index re-indexes 1 of them`. It exits 1 when it refuses any session, and the sessions it did export stay written. `--stdout` with `--session` writes that one transcript document to stdout and nothing else, creating no file; a refusal writes nothing to stdout and exits 1, and only a failed stdout write can leave partial bytes, also with exit 1. It refuses `--sessions-from`, `--output-dir` and `--json` as usage errors |
| `redact` | `--sessions-from` |
| `sessions prompts` | `--json` with `warnings`, `empty_code` and `empty_reason`; a refused call exits 2 before the store opens |
| `sessions grep` | `--json` with `warnings`, `empty_code` and `empty_reason`; `--sessions-from`, which intersects with `--project`, `--since`, `--until` and `--harness`; a refused call exits 2 before the store opens |
| `sessions search` | `--json` preserves the ranked search payload alongside `warnings`, `empty_code` and `empty_reason`; `--sessions-from`; invocation refusals exit 2 before the store opens |
| `redact` | `--sessions-from`, with `warnings` in its `--json` document only when a review document left sessions out |
| `sessions review` | `--sessions-from`, `--json` with `warnings` |
| `village push` | `--json` with `warnings`, `empty_code` and `empty_reason`, and `unread_parts` on a session whose upload leaves out parts Peasant can't read; `-y`; `--sessions-from`, with a per-session `plan` (below) |
| `village share` | `--json` with `warnings`, `empty_code` and `empty_reason`; `-y`; `--sessions-from`; `--dry-run` |
| `village unshare` | `--json` with `warnings`, `empty_code` and `empty_reason`; `--sessions-from` |
| `village delete` | `--json` with `warnings`, `empty_code` and `empty_reason`; `--confirm <code>` instead of `--yes` |
| `upgrade` | `-y` |

`sessions list --json` prints a bare array, which has no place for `warnings`.
Each row carries `facets`, an array that is `[]` when no workflow facet holds.
`sessions list` refuses an unknown `--has` value or an impossible turn bound with
exit status 2 before it opens the store.

Every `export` command redacts what it writes. With `--unredacted` it writes the full text and one
stderr line that says so.

`export annotations`, `annotate prune` and `annotate sample` still take
`--session-from-file`, a path only.
