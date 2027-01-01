# Network Boundary Reference

This document describes **every piece of data** that Peasant sends over the network, **when** it is sent, and **what user action triggers it**.

Peasant is a local-first tool. All ingestion, indexing, and analysis happens on your machine. Data leaves your device only through the actions described below, and by default every one of them is something you run yourself.

**There is one exception, and you have to turn it on.** If you install a Git upload hook for a repository (`peasant village hooks install`, `peasant village auto`, or the local API's settings install route), Peasant uploads the sessions you start in that repository from then on, automatically — on every commit, or every push, depending on the event you chose. Nothing installs a hook for you, installation is per repository, and `peasant village hooks status` reports what is installed and `peasant village hooks uninstall` removes it. Until you install one, nothing on this page happens without you typing a command.

## Summary

| Action | Trigger | Destination | Data Sent | Automatic? |
|--------|---------|-------------|-----------|------------|
| [Push transcripts](#1-push-transcripts) | `peasant push` | Village API | Session metadata + transcript | No — wizard confirmation |
| [Push annotations](#2-push-annotations) | `peasant push` | Village API | Annotation labels + scores | No — wizard confirmation |
| [Hook-triggered push](#6-hook-triggered-push) | `git commit` or `git push` | Village API | Same as the two rows above; under an auto-publish rule, also a share of each sent transcript with the rule's collectives | **Yes — after an explicit per-repository install** |
| [`peasant village auto`](#6-hook-triggered-push) | `peasant village auto` | Village API | Nothing (GET only): the shares of the transcript you published last, and your collectives' names | No — explicit command |
| [Waiting prompt request lookup](#7-waiting-prompt-request-lookup) | `peasant village push` (by hand or from a hook) | Village API | Nothing (GET only) | Yes — whenever a logged-in push runs |
| [Unshare](#take-back-a-published-transcript) | `peasant village unshare` | Village API | The ids of the transcript, its subagent transcripts and the collective | No — explicit command |
| [Delete](#take-back-a-published-transcript) | `peasant village delete` | Village API | The id of the transcript | No — asks first, about that one transcript |
| [Login](#3-login) | `peasant village login` | Village API | OAuth code exchange | No — explicit command |
| [Logout](#4-logout) | `peasant village logout` | Village API | API key revocation | No — explicit command |
| [Model registry fetch](#5-model-registry-fetch) | `peasant ingest` | models.dev | Nothing (GET only) | Yes — during ingest |

**No telemetry. No analytics. No crash reporting. No update checker. No phone-home.**

---

## 1. Push Transcripts

**Trigger:** `peasant push` command → interactive wizard → user confirms session selection.

**Endpoint:** `POST {village}/api/v1/transcripts/publish`

**Authentication:** Bearer token (obtained via `peasant village login`)

**Consent mechanism:**
- User must first run `peasant village login` (one-time OAuth flow)
- A push you run yourself shows an interactive wizard listing sessions to upload
- User selects/deselects individual sessions before confirming
- `--force` flag skips the wizard (for scripting)
- Non-TTY environments skip the wizard automatically
- `--non-interactive` (or `--yes`) skips the wizard deliberately. **This is what an installed Git hook runs**, so a hook-triggered push shows no wizard and asks nothing — see [Hook-triggered push](#6-hook-triggered-push), where installing the hook is the consent step instead.
- A public push needs explicit consent: answering `y` at the prompt, or `--yes`/`--non-interactive`. `--json` is an output format, never consent: a public push under `--json` without `--yes` is refused before any request to peasant online, exits 3, and carries the refusal in the JSON document's `refusal` field.
- `--session <id>` (repeatable) and `--sessions-from <file|->` name the sessions to push and skip the wizard. Naming a session is an AND with every other narrowing and readiness: it never makes a session publishable that the push would otherwise leave out. The subagent sessions of a named main session go with it, nested ones included, unless `--without-subagents` is given. They follow the named session's saved-selection decision instead of their own branch (a subagent session often runs on an auto-named worktree branch), but only while the named session itself passes the selection and is ready; each subagent session's own readiness and every other filter still apply.
- `--collective <name|uuid|url>` (repeatable, needs named sessions) publishes those sessions private and unlicensed and shares each sent transcript with the named collectives. It does not consult the auto-publish rules for those sessions, so the push asks once before it runs (`--yes`, `-y` or `--non-interactive` skips the question; without a terminal it is refused and exits 3). To resolve the names, `village push --dry-run --collective` reads `GET {village}/api/v1/collectives`, the list of collectives you belong to. For a session it would update, a dry run that shares with collectives (through `--collective` or an auto-publish rule) also reads who can read the published transcript, `GET {village}/api/v1/transcripts/<id>`, the same question the real push asks, so its plan holds a public transcript the push would hold. A dry run makes no other request, except the question below, and writes nothing.
- A push does not put a transcript you deleted back online by itself. Before it sends anything, and in a dry run, it asks once which of your published transcripts are still there: `POST {village}/api/v1/pull/transcripts/skip-gate` with the ids of the transcripts it holds a receipt for, up to 1,000 in a request, and nothing else. It asks again about one transcript right before it sends an update of it. A session whose transcript is gone is not published, also when it changed since, when `--force` is given, or when an auto-publish rule covers it, and the summary says how many were not published. Its subagent sessions are not published either. Only `--session <id>`, or publishing that one session from its own page in the dashboard, publishes it again: as a new transcript, private and without a license unless you ask for something else in that run. That push shares it with nobody unless you say so with `--collective`, also when a rule covers it; the rule can share it when the session changes later. The subagent sessions whose transcripts were deleted with it come along; one whose transcript you deleted on its own needs its own `--session`. A list (`--sessions-from`), the wizard, setup and a hook do not publish a deleted transcript.
- When village does not answer that question, no session it was asked about is updated, and nothing is said to be deleted. When it answers and has none of the transcripts you published from this computer, the push does not publish those sessions and says that, without saying that you deleted them.
- What this cannot know: the receipts are on this computer. Another computer, a new database, or a session you pruned and then indexed again has none, so a push there publishes the session as a new one. And when you delete a transcript while an update of it is on its way, village takes the update as a new transcript; it starts private.

**What is sent:**

The push payload is a `multipart/form-data` request with two parts:

### Part 1: Metadata JSON (`PublishRequest`)

| Field | Example | Privacy | Notes |
|-------|---------|---------|-------|
| `identity.sessionId` | `a1b2c3d4-...` | Low | Random UUID |
| `identity.schemaVersion` | `7` | None | |
| `identity.parentSessionId` | `e5f6g7h8-...` | Low | Random UUID, null for root sessions |
| `model.provider` | `"claude"` | None | Provider name enum |
| `model.model` | `"claude-sonnet-4-20250514"` | None | Model identifier |
| `model.harnessVersion` | `"2.1.47"` | None | CLI tool version |
| `model.hostSlug` | `"github.com--user--repo"` | **HIGH** | Git remote in slug form. Plain boolean, **default: omitted** |
| `timestamp.start` | `1709913600000` | Low | Unix milliseconds |
| `timestamp.end` | `1709917200000` | Low | Unix milliseconds |
| `timestamp.ingested` | `1709920800000` | Low | Unix milliseconds |
| `source.filePath` | `"/home/<USER>/.claude/projects/..."` | Medium | Redacted — username replaced with `<USER>`, slug patterns redacted |
| `source.format` | `"jsonl"` | None | |
| `git.remote` | `"git@github.com:user/repo.git"` | **HIGH** | Reveals git identity. Tri-state, **default: sent as-is** — not redacted at the standard level either |
| `git.branch` | `"feat/my-feature"` | Medium | May contain feature descriptions. Plain boolean, **default: omitted** |
| `git.worktree` | `"/home/<USER>/dev/project"` | Medium | Redacted path |
| `git.tracking` | `"origin/main"` | Low | |
| `git.associations[].id` | `"assoc-..."` | Low | Opaque durable ID for one local session-to-observed-commit fact |
| `git.associations[].observedCommitHash` | `"abc123..."` | Medium | Commit hash observed during the session; sent so Village can validate later association-target annotations |
| `project.hash` | `"a1b2c3..."` | **HIGH** | Per-installation salted, non-correlatable identifier. **Always sent**, never field-visibility-gated |
| `project.filePath` | `"/<PATH>/project"` | Medium | Canonical-form path (everything before the project folder replaced by `<PATH>`). Tri-state, **default: sent only when no repository label went out** — see "Field Visibility Controls" |
| `project.name` | `"github.com:owner/repo"` | Low | The repository label (`host:owner/repo`) derived from the recorded git remote — **never** the raw project name/basename. Tri-state, **default: sent when the remote is recognizable** — see "Field Visibility Controls" |
| `stats.turnCount` | `42` | None | Aggregate count |
| `stats.toolCallCount` | `15` | None | Aggregate count |
| `stats.subagentCount` | `3` | None | Aggregate count |
| `stats.durationMs` | `360000` | None | Session duration |
| `stats.tokensIn` | `50000` | None | Token count |
| `stats.tokensOut` | `12000` | None | Token count |
| `quality.*` | (various metrics) | None | Computed quality scores |
| `entries[].contentPreview` | `"Let me help you..."` | **HIGH** | Up to 500 chars of conversation content. **Redacted by pattern — see [Transcript content is redacted, by pattern](#transcript-content-is-redacted-by-pattern).** |
| `entries[].toolInput` | `"{\"path\": \"/home/<USER>/...\"}"` | **HIGH** | Tool call arguments, including file paths. **Redacted by pattern.** |
| `entries[].toolOutput` | `"file contents..."` | **HIGH** | Tool call results, including file contents. **Redacted by pattern.** |
| `entries[].toolNamesCsv` | `"Read,Write,Bash"` | Low | Tool names only |
| `diagnostics.warnings[]` | (structured errors) | Medium | Locations/messages redacted |
| `subagents[].sessionId` | `"x1y2z3..."` | Low | Random UUID |

### Part 2: Transcript File

The full session transcript, built from the indexed entries. Contains the complete conversation including user prompts, assistant responses, tool calls, and tool results.

**Redaction applied before upload:**

1. **Metadata** is re-redacted at the effective level immediately before upload, with your custom patterns applied. At the offered Standard level, recognized identifying patterns are replaced in file paths, the working directory, and diagnostic locations. The git remote, git branch, host slug, and project name are identity fields published as recorded at every offered level when their field-visibility settings include them.
2. **Then content.** The same rules run over conversation content, tool arguments and tool results before the body is uploaded.

### Transcript content is redacted, by pattern

Peasant redacts conversation content, tool arguments, and tool results on the way out, at your configured level, using the same rules and the same code path as `peasant redact`. One redaction pipeline, two entrypoints.

Redaction is **pattern matching**. It finds the shapes it recognizes — API keys, email addresses, home-directory paths — and replaces each match with a canonical placeholder such as `<ANTHROPIC_KEY>` or `<EMAIL>`. It cannot promise it found every one.

**What that means for you, stated plainly:**

- **Your code is published, with matched tokens replaced.** Structure survives: a fenced block stays a fenced block, and a key inside it becomes `<ANTHROPIC_KEY>`. A published transcript can therefore differ from what you see locally.
- **Personal data that no pattern matched is published.** Matching removes the shapes it recognizes and cannot guarantee it found every one. This is the limit that matters, and it applies to content and metadata alike.
- **Identifying paths are redacted where a pattern matches them**, in content as well as in the metadata fields listed above. A home directory becomes `/Users/<USER>/...` — the username goes and the rest of the path stays.
- **The village scans the transcript it receives for secrets** and rejects a publish carrying them. That check does not depend on Peasant's rules, so it catches some of what Peasant's patterns would miss — but it reads the transcript part only, not the metadata published beside it, so treat it as a backstop for part of a publish rather than a second net under all of it.

If a session contains something you do not want published, exclude it at the wizard, or narrow what is eligible with the selection settings, rather than relying on redaction to remove it — pattern matching is a net, not a guarantee. `peasant redact` rewrites your stored transcripts in place at a chosen level if you want the local copy cleaned too; it is a separate, explicit action.

> **Changed in this version.** Content used to be published exactly as recorded, and the levels below Maximum used to replace every fenced code block with a `<CODE_BLOCK>` placeholder — which removed the artifact without scanning what was inside it. Both are fixed: content is redacted, and code survives with matched tokens replaced.

### What redaction does not catch

Redaction matches text patterns. It does not know what a sentence means. These stay in unless a pattern of yours matches them:

- names of people, places and companies
- private talk, such as health, money or opinions
- anything an image shows: faces, and text inside the picture

An image attached to a message is not published. The transcript only says that an image was there. An image a tool returned, such as a screenshot, can be part of the tool's result, and is then published with it.

An image file can also hold metadata, such as the location, the camera details and the author. Peasant removes it from the images in a tool's result before they are published or exported. The picture stays the same, and so does the copy on your computer. Peasant only removes metadata from images. Other files, such as PDFs, keep theirs, including any photos inside them. An image whose metadata cannot be removed, because the file is damaged or its format is one Peasant does not know, is not published. In its place the transcript says `[image not published: its location, camera details, and other metadata couldn't be removed]`.

`peasant sessions review --session <id>` looks for what redaction may have left in, before you publish. It does not look at images, and it does not look for names. See [`peasant sessions review`](sessions.md#peasant-sessions-review).

### Your own redaction patterns

You can add patterns that hide words the built-in rules do not know, such as the code name of a project. They are kept in `config.yaml`, in the config directory (`~/.config/peasant/` by default), under `redaction.custom_patterns`:

```yaml
redaction:
  custom_patterns:
    - id: code-name
      category: project
      pattern: "(?i)bluefinch"
      replacement: "<CODE_NAME>"
```

| key | what it is |
|---|---|
| `id` | A name of your choice. Required. Use each name once. |
| `category` | What kind of detail it is: `secrets`, `pii`, `paths` or `project`. Required. Reports count matches by category; the pattern works the same in each. |
| `pattern` | A regular expression, in [Go's syntax](https://pkg.go.dev/regexp/syntax). `(?i)` at the start ignores upper and lower case. Required. |
| `replacement` | The text to put in place of each match. Empty or left out removes the match. |

You can also add them in the web dashboard: open settings, find **redaction**, and choose **add a pattern** under "your own patterns". The `peasant config` screen does not show them.

- **They work on top of the built-in rules**, in the transcript and in the metadata published with it. That includes the project name, the git remote and the branch, which the built-in rules leave as they are.
- **They apply to what you publish from then on.** A transcript that is already published stays as it is until you publish that session again. A published annotation is replaced by the next push that covers its session.
- **A change applies to the next scan and publish, also in a dashboard that is already open.** Re-scan a session to see what the change hides.
- **`peasant export`, `peasant sessions review` and `peasant redact` use them too.**
- **They match text only.** They do not change what an image shows.
- **They cover annotations too**, wherever they were made. See [Push annotations](#2-push-annotations).
- **A mistake stops everything that redacts.** While `config.yaml` has a mistake that Peasant can find, such as an unknown category, a pattern that is not a valid regular expression, or a misspelled setting under `redaction`, `peasant village push`, `peasant export`, `peasant redact`, `peasant sessions review` and publishing from the web dashboard stop with an error. The error says which setting is wrong and does not print your pattern. A `git push` still goes through, and its hook publishes nothing. `peasant village auto` and `peasant village hooks install` install no hook until you fix the file.

### Take back a published transcript

There are two ways: stop other people from reading it, or delete it from peasant online. Neither changes the session on your computer. Neither reaches copies that someone already downloaded, and a Creative Commons license you gave stays in force for them.

**Make it private.** Only you can read it then, also when you shared it with a collective.

- On its page on peasant online, open the **more** menu, choose **edit title**, set **visibility** to **private**, and save.
- Or run `peasant village push --session <id> --visibility private`. This also covers the subagent sessions published with it; add `--without-subagents` to leave them out. If the session changed since you published it, the command publishes the new content too.

**Take it out of a collective.** When it leaves its last collective, only you can read it. A public transcript stays public. The command takes its subagent transcripts out of the same collectives too.

- Run `peasant village unshare <transcript> --collective <name>`, or give `--all-collectives`. It does not ask first, and it says who can read the transcript afterwards.
- Or, on its page, open the **more** menu, choose **manage access**, and remove the collective.

The command reads your account, the transcript, your collectives and the list of everything you published, to find the subagent transcripts. If it cannot count them, it changes nothing. It sends `DELETE {village}/api/v1/transcripts/{id}/share/{collectiveId}` with no body for each of these transcripts and each collective that has it.

**Delete it.** Deleting cannot be undone.

- Run `peasant village delete <transcript>`. It shows the title, who can read it now and how many subagent transcripts go with it, and then asks. Without a terminal, or with `--json`, it deletes nothing and prints the command to run after the person has said yes to that transcript. If the transcript changes in between, that command deletes nothing.
- Or, on peasant online, open the account menu, then **profile**, choose the bin next to the transcript ("delete transcript"), and answer **yes**.

The command reads your account, the transcript and the list of everything you published, to count the subagent transcripts. If it cannot count them, it deletes nothing. It then sends one `DELETE {village}/api/v1/transcripts/{id}` with no body. It then reads the list again. It names any subagent transcript that is still there, as an older peasant online leaves them, and any other transcript that is gone too. Pushes from this computer do not put it back online by themselves, also when automatic publishing is on for its repository. If you prune the session here and index it again, a push does. To publish the session again, name it with `peasant village push --session <id>` or publish it from its own page in the dashboard.

`peasant prune` is something else: it removes sessions from this computer and leaves published transcripts online.

### Field Visibility Controls

The following fields can be controlled from the push payload via `config.yaml`:

```yaml
push:
  fields:
    gitRemote: false     # tri-state, default: on — omit the git remote URL
    gitBranch: false     # plain boolean, default: false — omit branch name
    projectPath: false   # tri-state, default: on — omit the local project path
    hostSlug: false      # plain boolean, default: false — omit host slug
    projectName: false   # tri-state, default: on — omit the repository label
```

`gitBranch` and `hostSlug` are plain booleans: an absent key and an explicit `false`
are the same thing (both off).

`gitRemote`, `projectPath`, and `projectName` are **tri-state**: an *absent* key
resolves to **on** (peasant sends the value by default); an *explicit* `true` or
`false` is kept exactly as written. This means a fresh `config.yaml` with no
`push.fields` block at all still sends the repository label and the git remote URL —
see `config.ProjectIdentitySentence` for the exact user-facing wording, shared
verbatim by the push wizard's consent screen and `internal/onboarding`.

`projectName` and `gitRemote` gate the SAME decision, not two independent ones: a
recognizable git remote (`host:owner/repo`) is only rendered as the repository
label when both are visible — withholding the raw remote also withholds the label
derived from it, because the label names the exact git identity in a different
shape. `projectPath` is sent only when no label went out (no recognizable remote,
or the label was withheld): a label already identifies the project, so pairing it
with the local filesystem path would leak directory structure for no benefit. The
project path sent in this fallback case is redacted to the canonical form
(`/<PATH>/<project>`), never the raw path.

`project.hash` (a per-installation salted, non-correlatable identifier) is never
gated by any of these fields — it is always sent so the village can group a single
user's sessions by project without recovering any plaintext.

A field set to `false` produces `null` or empty values in the JSON — it never
reaches the network.

Association rows are different from annotations. Ingest creates them as durable
source facts only when commit detection observes commits, and the V40 migration
backfills legacy current-projection rows. Push includes current association
anchors with transcript metadata. Normal ingest and migration backfill do not
auto-create association-target annotations from those facts.

---

## 2. Push Annotations

**Trigger:** `peasant push` command (same wizard as transcripts)

**Endpoint:** `POST {village}/api/v1/annotations`

**What is sent per annotation:**

| Field | Example | Privacy | Notes |
|-------|---------|---------|-------|
| `contentHash` | `"sha3-256-hex"` | None | Deduplication key |
| `targetKind` | `"session"` | None | Enum: session, entry, annotation, project, or association |
| `sessionId` | `"a1b2c3..."` | Low | Random UUID |
| `targetAssociationId` | `"assoc-..."` | Low | Present only when `targetKind` is `"association"`; references a durable association anchor already published for the same owner |
| `typeId` | `"outcome"` | None | Annotation type |
| `value` | `"success"` | Low | Annotation value |
| `isPrimary` | `true` | None | |
| `confidence` | `0.85` | None | |
| `reason` | `"Task completed successfully"` | Medium | Free-text justification |
| `annotatorName` | `"auto-classifier"` | Low | Who or what made the annotation |
| `provenance` | `{"method": "heuristic"}` | Low | How an automatic annotation was made: a method, a function, a version and named details |
| `projectHash` | `"a1b2c3..."` | **HIGH** | Same unsalted hash as transcripts |

**Annotations are redacted like the transcript**, with the built-in rules and
your own patterns, before they leave your computer. This covers the value, the
reason, the annotator's name and the provenance. The annotations on your
computer stay as they are. Two things are never rewritten:

- a value from a fixed list, such as `resolved`, so that it stays a value of
  that list
- what the annotation is attached to: a session, a turn, another annotation, an
  association, or a project's hash

If Peasant can't redact an annotation, or `config.yaml` has a mistake, it sends
no annotations.

**The session scope stays on your computer.** `metadata.session_scope` holds the
folder a session worked in. Peasant never sends it. The next push that covers the
session removes a copy that an older version published.

**Automatic annotations.** Peasant no longer makes the rule-based ones: the
session outcome, user frustration, frustration signal and resolution evidence. It
publishes none that is only on your computer. Those already on village stay there,
also after Peasant reads a session again or you remove them from this computer. A
push only replaces their text when redaction changes it. Annotations by people
and by agents work as before.

**Annotations published earlier.** Versions before this one published
annotations as they were stored. The next push that covers a session replaces
them with the redacted form, also when the transcript did not change. The same
happens after you change your patterns.

- `peasant village push` without a session covers every session your settings
  let you publish.
- `peasant village push --session <id>`, publishing from the web dashboard and a
  Git hook cover only the sessions they publish.
- An annotation or a session you removed from this computer is out of reach. A
  push does not change its published annotations.

To find these copies again, Peasant keeps `sent-annotations.jsonl` in its state
directory (`~/.local/state/peasant/` by default). It holds the ids and hashes of
annotations, not their text. `sent-annotations-copy.jsonl` beside it is a second
copy. If one file is damaged, Peasant keeps it under another name, starts a new
one from the other, and notes that in `logs/sent-annotations.log`.

If both files are lost or damaged, a redacted annotation published earlier can
stay on village beside the new one after you add or change a pattern. It hides
what your patterns hid when it was published, and not what the new one hides. An
unredacted copy is still found and removed.

When you use Peasant on two computers, a push can't tell which of them published
an annotation. It removes the redacted form of an annotation by a person or an
agent only when this computer published it.

Annotations are batched (500 per request). The first batch is sent
synchronously; remaining batches use bounded parallelism.

Association-target annotations are explicit semantic records. They are sent only
when an eligible local producer has written them, including an intentional local
import. Pulled foreign annotations and data are one-way and never become local
push or re-push candidates. The push command sends transcript metadata, including
durable association anchors, before annotation batches; a Village that cannot
resolve the referenced owner-scoped association rejects the annotation batch
rather than accepting a dangling target.

---

## 3. Login

**Trigger:** `peasant village login` command ([reference](cli/peasant_village_login.md))

**Endpoint:** `{village}/api/v1/auth/cli/login` (browser redirect) + `{village}/api/v1/auth/cli/exchange` (code exchange)

**Flow:**
1. Peasant starts a local HTTP server on `127.0.0.1:17249`
2. Opens browser to village login page with OAuth state parameter
3. User authenticates in browser
4. Village redirects to local callback with authorization code
5. Peasant exchanges code for API key via POST to `/api/v1/auth/cli/exchange`

**What is sent:** OAuth authorization code + state token
**What is received:** API key, key ID, user ID, username
**What is stored locally:** API key + key ID in `credentials.json` in the config directory (`$XDG_CONFIG_HOME/peasant/credentials.json`, by default `~/.config/peasant/credentials.json`), mode `0600`; see [the auth model](auth.md#1-identity--credentials)

---

## 4. Logout

**Trigger:** `peasant village logout` command ([reference](cli/peasant_village_logout.md))

**Endpoint:** `DELETE {village}/api/v1/auth/api-keys/{keyId}`

**What is sent:** Authorization header with the key being revoked (DELETE request, no body)

---

## 5. Model Registry Fetch

**Trigger:** Automatic during `peasant ingest` pipeline

**Endpoint:** `GET https://models.dev/api.json`

**What is sent:** Nothing — this is a simple GET request with no authentication, no cookies, no identifying headers beyond the default Go HTTP client User-Agent.

**What is received:** Public model registry data (provider names, model IDs, pricing, context windows).

**Fallback:** If the fetch fails (offline, timeout), Peasant falls back to a static model registry embedded in the binary. No user data is exposed.

---

## 6. Hook-triggered push

This is the only path on this page that sends data without you running a command, and it exists only after you install it.

**Trigger:** `git commit` (a `post-commit` hook) or `git push` (a `pre-push` hook), in a repository where you installed one.

**Endpoint:** the same publish endpoints as [Push transcripts](#1-push-transcripts) and [Push annotations](#2-push-annotations). Under an auto-publish rule, the push also shares each transcript it sent with its rule's collectives (`POST {village}/api/v1/transcripts/{id}/share`, one collective per request). Before sending a bound update, it reads the owned transcript (`GET {village}/api/v1/transcripts/{id}`) to refuse a public audience; unchanged sessions need no such read. Each collective's latest decision is read from `GET {village}/api/v1/users/me/collectives/{groupId}/transcripts/{id}/events`, before offering an update and after sharing to report the outcome.

**Consent mechanism:** installing a plain terminal hook consents to its configured publication. Saving a rule consents to that binding and changes what an existing hook publishes. Installing a rule hook adds its trigger; that hook requires an active binding before it sends anything.

- Nothing installs a hook for you. You run `peasant village hooks install --event post-commit` (or `--event pre-push`) yourself, **per repository**, naming the event explicitly — there is no default and no all-repositories option. `peasant village auto` and the local API's settings install route install the hooks of an auto-publish rule, also one repository per act, and only in a repository Peasant has recorded sessions in.
- Install writes only into an empty hook slot, or over a hook Peasant itself wrote. Anything else already in that slot — including a file from another tool — is left exactly as it is and reported, never edited, wrapped, or renamed. `peasant village hooks status` is the read-only preview: it reports what Git would run for each event without changing anything.
- From then on, **every matching Git operation uploads the sessions you start after that, without asking.** The hook runs `peasant village push --non-interactive --quiet`, which deliberately skips the wizard described in section 1. There is no per-commit prompt, and by design there cannot be one: Git is waiting.
- `peasant village hooks status` reports exactly what is installed and what it will publish at, including a warning if your configuration would make the upload fail.
- `peasant village hooks uninstall` removes it. It removes only a hook Peasant wrote.

**Scope:** the upload is confined to the repository Git is acting on, and it honours the same selection settings as a manual push. It does not publish other projects.

**Which sessions:** a hook sends the sessions you start after you turn automatic publishing on. For a rule, that is its `since` in `hooks.yaml`, in UTC: Peasant writes it when the rule is saved, resumed, or pointed at another folder or remote, and keeps it when only the collectives or events change. A rule without `since` gets the time Peasant first reads it. For a hook installed without a rule, it is the `--started-since` time in the hook's own command, which installing over the hook keeps; a hook without one gets it on its next run. So a hook installed by an earlier version starts at its first run after the upgrade: sessions begun between the two are not sent by themselves, and `peasant village push` sends them. The session's recorded start is compared in milliseconds, and it must be later. A session you began before is not sent, even when you go on with it; one this account already published is still updated, and the update adds no reader. A subagent session starts when the session that started it did. A session with no recorded start is not sent. A session whose folder is not known is not sent either, new or already published: the harness has to name the folder or lead to it, and a subagent session without its own uses the folder of the session that started it. A run without `--quiet` says how many it left out, and an installed hook's run is quiet. If the time cannot be written, the hook sends nothing and says why. `peasant village push`, run by hand, has no such limit.

**Auto-publish rules:** `hooks.yaml`, in the config directory (where `credentials.json` is), holds the auto-publish rules. A rule maps one folder glob or one git remote pattern to Village collectives, or to none, and names the hook events it installs; saving one installs nothing. `peasant village push`, which a hook runs, matches the rules per session, against the repository each session was recorded in; a linked worktree counts as its main repository. When a push sends a session a rule binds, the whole push is collectives-only: every session it sends is published redacted and private, no license is sent whatever `push.license` and `push.visibility` say, and each bound transcript it sent is shared with its rule's collectives (a curated collective holds the share for its owner's approval). A new transcript under a rule that names no collective is private to you; an update keeps the readers it has. A session no rule binds, in such a push, is published private and shared with no one, and an update later keeps that audience; push such a repository apart with `--repository` to publish it as configured. Nothing is held back for review; setting up the rule was the consent. A rule never makes a transcript public: before a bound update, the push asks Village who can read the transcript, and one that is public there is not updated (make it private on Village and the next push updates and shares it). A rule with no event (`events: []`) is paused: the sessions it covers are not published. An update does not ask again a collective that holds the transcript, rejected it, or lost it. A share that fails, including one the `--timeout` budget cuts off, is reported and recorded as the session's latest failed attempt; `peasant village push --repository <repo> --force` publishes and shares it again. `peasant village auto` sets up a rule for one repository with the collectives you published to last, read from the village; when that transcript has none, the rule has none. Any managed hook applies the rules, including one installed with `peasant village hooks install`, so saving a rule changes what an installed hook publishes. Kickstart's publication and the local web's publish do not read the rules. Removing a rule leaves its hook file, but a rule-installed hook requires an active matching binding before publishing. Deleting or pausing the last binding stops it; overlapping active bindings continue. Separately installed plain terminal hooks keep their independent consent. Existing Village publications and granted access remain.

**Failure behaviour:** a failed upload prints a warning and lets your commit or push proceed. Peasant never blocks or undoes Git work because the village was unreachable, rejected the payload, or your login expired. The hook always exits successfully.

**Latency:** the upload is synchronous and runs inside your Git command, so it adds its own network time to every commit or push. `--timeout` bounds it.

**What redaction covers:** exactly as in section 1 — see [Transcript content is redacted, by pattern](#transcript-content-is-redacted-by-pattern). A hook does not add protection and does not remove any; it changes when the upload happens, not what it contains.


Folder globs match repository roots with case-sensitive spelling: `*` stays
within a path segment, `**` spans depth, and `~` means home. A symlink in the
literal prefix is resolved. Existing nested repositories match only their own
roots. If a recorded directory is gone, its former repository root cannot be
known, so folder rules also match its ancestors; a deleted nested repository can
therefore inherit a containing folder's rule. Remote patterns ignore case and
`*` stays within one segment; write `host/group/*/*` to reach subgroups, because
`**` is refused in remote patterns.


---

## 7. Waiting prompt request lookup

A reviewer can ask the author to attach the prompts behind a pull request. When that happens, the author is the only person who can act on it, and the only place Peasant can reach them is a push. So a logged-in `peasant village push` asks the village once whether anything is waiting for the repository it is pushing, and prints one line for each match.

**Trigger:** `peasant village push`, by hand or from an [installed hook](#6-hook-triggered-push), when login is already confirmed.

**Endpoint:** `GET {village}/api/v1/users/me/prompt-requests`

**Authentication:** Bearer token (obtained via `peasant village login`)

**Data sent:** nothing. It is a GET with no body: the request carries your credentials and the identity they already imply, exactly as the other Village reads do. The response names the pull requests waiting on you, so Peasant can print the repository, the pull request number, and the command to run.

**Failure behaviour:** a lookup that fails — no network, a non-2xx status, or a response this version cannot read — prints nothing and changes nothing about the push. It cannot publish, and it cannot spend the upload's time: the read happens before the `--timeout` clock for the upload starts, and is bounded to one second of its own. A village that accepts the connection and never answers costs that second and no more; the upload still gets its whole budget.

**What attaching does, and does not do:** attaching a pull request's prompts **never uploads anything.** It does not publish a transcript into the commons, and it does not share one with GitHub. It only widens who may read transcripts that are **already published**, by granting a pull request's readers access to the transcripts attached to it. If you have nothing published, attaching publishes nothing.

**What it matches:** the request names two repositories: the one the pull request is opened against, and the one its head came from, which is a fork's repository or the base itself for a pull request from the same repository. A push from a clone of either prints the hint, so an author working from their fork sees it.

**One limit on a renamed fork:** a fork renamed away from the base's repository name prints the hint, but the by-hand `peasant village push` cannot complete it. That path finds an attachment by the repository name the fork shares with the base, which a renamed fork no longer shares. The pull request's own attach flow still works.

**What it prints:** one line per waiting request for the repository being pushed, for example:

```
waiting: example-org/sample-app#216 — run 'peasant village push' to attach the prompts behind it
```

A request for any other repository prints nothing. This is the one line a `--quiet` push still prints besides errors and its final result line: a hook run is the surface where the author is reachable, so a hint held back for a quieter run would never be read.

---

## Village URL

| Environment | URL |
|-------------|-----|
| Production | `https://api.village.peasantlabs.org` |
| Local dev | `https://localhost:8443` |
| Override | `PEASANT_VILLAGE_URL` environment variable or `village.url` in `config.yaml` |

---

## What Peasant Does NOT Do

- **No telemetry or analytics** — no usage data, feature flags, or behavioral tracking
- **No crash reporting** — errors are logged locally only
- **No update checker** — no version polling or auto-update
- **No background network calls** — nothing runs on a timer, in a daemon, or between commands. The only automatic fetch is `models.dev` during an explicit `peasant ingest`. A [Git upload hook](#6-hook-triggered-push), if you installed one, uploads inside your own `git commit` or `git push` — it is automatic in the sense that it needs no separate command, and it still runs only when you run Git in that repository. A logged-in push also makes one read, the [waiting prompt request lookup](#7-waiting-prompt-request-lookup), which sends nothing and publishes nothing; it runs inside the push you already started, never on its own
- **No data sharing without an explicit user action that enables it** — publishing requires a login, and either a wizard confirmation (`peasant push`) or a per-repository hook you installed yourself. Peasant never publishes a repository you did not either push by hand or install a hook for
