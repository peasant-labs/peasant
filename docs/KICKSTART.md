# Kickstart

`peasant kickstart` opens Peasant's guided local setup flow. It discovers recorded agent sessions,
walks through the canonical settings one section at a time, saves once after review, and then imports
the selected sessions into the local Peasant store.

Kickstart never publishes a transcript. Sharing remains a separate, explicit action.

<!-- verified-example: kickstart-commands -->
```bash
peasant kickstart
peasant kickstart --reset
```

`peasant ftue` is an alias for the same command. Kickstart currently starts only when invoked; the
bare `peasant` command does not automatically open it.

## Guided flow

Discovery runs before the interactive screen. The guided flow then presents:

1. **Village connection:** connect now or continue locally. A machine with valid credentials skips
   this prompt. Connecting only authenticates the machine; publishing stays explicit and opt-in.
2. **Transcript selection:** choose all recorded sessions or narrow the project-first tree by project,
   branch, or session. The harness facet filters the same tree without redefining the selection.
   An unnamed project with no parseable remote is labeled with its resolved path suffix; a named
   project with an unparseable remote keeps its bare discovery name. A project whose only
   sessions are branchless shows them directly under the project row.
3. **New branches:** for a narrowed selection, choose whether future branches in fully selected
   projects should be imported automatically. This section is hidden when all sessions are selected.
4. **Publication:** keep transcripts local, or plan to publish later. Either answer only records a
   preference.
5. **Auto-publish:** "publish automatically?" with the answers `yes` and `not now`, which is the
   default. The line under the question says that you choose which folders go to which collectives
   in settings later. `yes` saves `push.autoPublishIntent: true` and also sets
   `push.sharePreference` to `share-later`, because the intent never holds beside keep local:
   choosing keep local afterwards withdraws it. `not now` changes nothing else. Neither answer saves
   an auto-publish rule, installs a Git hook, or contacts a Village. The intent is a saved answer
   that the local settings read reports; the auto-publish rules in `hooks.yaml` decide what a push
   publishes.
6. **Privacy:** review synthetic examples processed by the real Standard redactor used before a later
   explicit publication. Each canonical category leads a tokenized diff: `- before:` marks removed
   input and `+ after:` marks replacement output, so color is never the only distinction. Local
   imports remain original unless you explicitly run `peasant redact`. If kickstart cannot validate
   an example, it withholds that unverified output and displays an actionable error; the settings flow
   remains available.
7. **Content license:** choose the default license for a later explicit share. No license is the
   default, and saving any default does not publish anything.
8. **Sharing visibility:** when connected to a Village, choose the default visibility for later
   explicit pushes. A disconnected flow offers an optional login at this boundary before continuing
   locally without the visibility section. Login keeps the buffered selection, filters, tree position,
   and preview focus in place, and publishes nothing.
9. **Claude retention:** when Claude Code sessions were discovered, choose how long Claude Code keeps
   its local transcript files.
10. **Review and save:** review every visible buffered value and the promised local effects, then
    confirm one config commit. The consent summary states that kickstart publishes nothing.

Where a section includes narrative guidance, it shows its setting heading first, then its short guide
band and field description, then the control. Background-bearing guide and diff rows fill the complete
available line in both themes. Conditional sections and their guidance disappear together. The fields,
validation, and persisted values are the same canonical definitions used by the dense config editor.

On the transcript-selection step, the left pane is the project tree and the right pane previews the
highlighted session. An imported session is read through the same local-store path used by the
transcript viewer. A session that Peasant has not imported yet is read from the transcript its
harness wrote, which discovery found before any import. Peasant reads that file in place. It copies
no transcript, and it writes nothing to disk or to the local store to show the preview. Kickstart
keeps the turns of the last few previewed sessions in memory only, and it drops them when it exits.
A session that discovery found no transcript for is identified as not imported yet.

Changing selection controls future discovery and import. It does not hide sessions already in the
local store, delete them, or remove copies shared previously.

## Save, retention, and local import

Kickstart buffers edits in a draft. Moving between sections writes nothing. The final confirmation:

1. drops edits from settings that became hidden;
2. validates every visible field;
3. atomically commits the resolved configuration file, rejecting concurrent changes;
4. applies the selected Claude retention value when that section was offered; and
5. runs the existing local ingest path over the committed selection.

The order is config first, Claude retention second, local import third. There is no push client,
publisher, publication receipt, or background sharing step in this path.

Local import preserves the original recorded transcript content. The configured privacy level protects
a later explicit publication; use `peasant redact` when you intentionally want to rewrite local data.

While local import runs, kickstart names the real import stages and shows elapsed time. It only offers
a qualified estimate when completed bounded work supports one. The completion screen remains visible
until you explicitly leave it. If import fails, the committed configuration and any applied retention
setting remain in force; retry reruns only local import and does not recommit or reapply either setting.

After a successful import, the completion screen reports that kickstart published nothing and introduces
the command list with: "these useful next steps let you modify config, open the local dashboard,
connect to a village, or explicitly publish later; kickstart runs none of them."

```text
peasant config
peasant web start
peasant village login
peasant village push
```

`peasant config` opens the interactive settings editor without importing or publishing. `peasant web
start` reports the real local address when it starts, so kickstart does not invent a localhost URL.
Village login and push remain separate, explicit actions.

Pressing `esc` or `q` opens a leave-without-saving confirmation. Confirming that exit leaves the config
and Claude settings bytes unchanged and does not run local ingest.

## Setup in the browser

The local web app sets peasant up at `/kickstart`, in three short steps, and then offers to import
your first sessions. The steps, their words and their rules come from the server: what a step offers,
when it shows, and whether an answer is valid are decided there, and the page draws them. Setup fills
the whole screen, without the sidebar.

1. **How you'll use.** `local` keeps everything on this computer. `online` asks you to log in to
   peasant online with GitHub, on the same row. You can go on with `online` only once you are logged
   in. If the log in does not finish, the choice goes back to `local` and the row says why.
2. **Import & privacy.** Whether sessions on a new Git branch come in without asking, how long Claude
   Code keeps its sessions (shown when Claude Code sessions were found, or while the scan still runs),
   and the redaction level with an example made by the real redactor.
3. **Review & save.** Every answer with a way back to it, and the exact changes to `config.yaml`.

Saving comes before choosing sessions, so leaving after the third step loses nothing. The save imports
nothing by itself.

- **First sessions (optional).** After the save you can choose sessions and import them, or skip. Only
  sessions that peasant already holds, or that you saved before, start chosen. Search, a harness
  filter and grouping by Git branch change which rows are listed, and never what is chosen. Skipping
  saves no selection, so a later `peasant harvest` still imports every session; `/selection` narrows
  it whenever you want.
- **What setup does not ask.** Publishing preferences, the default license, the default visibility and
  automatic publishing are in settings. A save of setup leaves their saved values as they are.
- **Leaving.** `exit setup` asks first, because the answers are not saved yet. After you leave, the
  other pages open in that browser tab, and a new tab offers setup again.
- **First run.** Until setup has been saved, every top-level page of the app sends you to
  `/kickstart`, and so does `/selection`, which changes the file that setup creates. Once setup is
  saved the app never redirects again. A link to an indexed session or the publish wizard is never
  redirected. `/selection` waits for the answer before it starts anything, so it opens no session on
  the way to setup. If the app cannot tell whether setup was saved, it redirects nothing.
- **Run it again.** Settings has a "run setup again" link at the top. It opens `/kickstart` with your
  saved choices filled in, the way `peasant kickstart` restores them.
- **Only the selection.** `/selection` is the same page with three steps: choose sessions, review,
  and import. Settings links to it from the projects section. It saves only the `selection` keys and
  leaves every other setting as it was. It edits a configuration that setup wrote: before setup has
  been saved it refuses to save, writes nothing, and says to run setup first at `/kickstart`. It has
  its own session, so opening it never disturbs a setup that is already open.
- **Many tabs.** Every tab of a page shares one live session. An answer in one tab appears in the
  others without a reload. If you change a field that another tab changed after you last looked, your
  answer is applied and the page says which field it replaced.
- **Scan and import.** The scan of your sessions starts when the page opens and its progress
  is shown as it runs. The import runs once, after you import your first sessions or save `/selection`,
  and keeps running if you close the page.
- **Saving.** Nothing is written until the review step. The review lists any answered field whose
  saved value changed while you were setting up, with a choice of keeping yours or taking the saved
  value for each. A field you did not answer is never overwritten, with one exception: an answer can
  set another field as a side effect (choosing to publish automatically sets the share preference),
  and if that field's saved value changed while you were setting up, the review lists it too. The
  summary describes what the save will write, starting from the file as it is now, so taking the
  saved value shows the saved value. When the retention step showed a Claude Code period, the save
  applies that period after the configuration is saved, whether you changed it or not, as the terminal
  does. Under the summary, a collapsed view shows the exact lines that change in `config.yaml`.
- **After the import.** The page counts the sessions as they are read, then says how many came in and
  links to publishing a session, home, and the collectives on peasant online. Setup never publishes a
  transcript and never installs a Git hook. Both stay explicit actions that you start yourself.

The page is a client of the same local API as the rest of the app, and it accepts changes only from
the app's own origin. `--reset` exists only on the command line.

## Dense config editor

Use `peasant config` when setup guidance is not needed. `peasant settings` is an alias for the same
dense section-navigation screen. It mounts the same registry and fields as kickstart but intentionally
does not render the guide bands.

The config editor saves with `ctrl+s`, confirms discard on exit, and never imports or shares sessions.
If its Claude retention value changed, it commits config first and writes retention once afterward.
See [TUI keyboard shortcuts](TUI.md#config-screen) for its controls.

## Keyboard controls

| Action | Keys |
|--------|------|
| Move within a field | `arrow keys` or `j` / `k` where offered |
| Toggle or select | `space` |
| Next guided section | `tab` |
| Previous guided section | `shift+tab` |
| Confirm final review | `enter` |
| Leave without saving | `esc` or `q`, then confirm |
| Show or close help | `?` |

In the selection tree, use left/right or `h`/`l` to collapse and expand, `f` to cycle the harness view,
and `/` to start filtering. Type a query and press `enter` to keep the filter or `esc` to clear it.
The page and jump keys are shown in the footer. `ctrl+l` moves focus to the preview pane and `ctrl+h`
returns focus to the tree. `space` applies to the highlighted row: a project, a branch, and a session
row each change the selection at their own grain. [Sessions with no recorded branch](#sessions-with-no-recorded-branch)
describes what the branchless rows save.

## Reset and standalone boundaries

`--reset` removes Peasant configuration, credentials, database, ingested data, and state before
starting again. It lists those paths and asks for confirmation first. Without a terminal it refuses
and removes nothing; pass `--confirm` to reset from a script. `--confirm` without `--reset` is
rejected. After a confirmed reset kickstart starts the setup wizard, which needs a terminal, so
`--reset --confirm` from a script removes the data and then exits 1 with the no-terminal error.
At the prompt only `y` or `yes` (any case, surrounding blanks ignored) resets; anything else,
including `y` followed by more words, keeps everything. `peasant prune` reads its prompt the same way.
Known limits: `--reset` removes each target in turn and stops at the first one it cannot remove, so
on a partly read-only data directory it can leave a partial reset. The error names the target that failed, and the ones before it are already gone.
It also takes no harvest run lock, so do not run it while a harvest or `peasant web` is writing the
same data directory.

Without `--reset`, kickstart loads the resolved `--config` or `--config-dir` file and
changes that configuration. It preserves unrelated settings, custom source paths, and other loaded
values. Kickstart does not rebuild the file from defaults or silently write a different path.

## Restore saved choices

On a later run, kickstart restores each available saved project, branch, and explicit session choice.
It applies these saved choices after the first successful project-tree load. If the tree refreshes
during the same run, it keeps edits that you already made on the screen.

A project that Peasant finds for the first time starts clear. This is also true after you used
**Select all projects** on an earlier run. That action saves only the projects on the current screen.
It does not select projects that Peasant finds later.

A new branch in a selected project follows the saved `autoIngestNewBranches` value:

- `true` lets discovery include a branch that is not in the saved branch list.
- `false` keeps discovery on the saved branch list. A project choice with no branch list still means
  all branches in that selected project.

Kickstart saves the branches you chose. Choosing a branch saves that branch, even when it is the
only branch in its clone, and ticking a project saves every branch it shows. A session recorded
later on another branch of that clone is imported only when `autoIngestNewBranches` is `true`. The
terminal and the web setup page save the same selection for the same chosen sessions, whichever row
you ticked. Only a clone with no named branch is saved without a branch list, because it has no
branch to name. A selection saved by an earlier version can still hold a project with no branch
list. It keeps meaning all branches until you change the selection and save it again, when the list of
the branches you chose replaces it. The review step shows that change. A rule with a branch list never
imports a session that has no branch, such as one recorded in a detached checkout, even when
`autoIngestNewBranches` is `true`; kickstart saves those sessions by session id.

A session or branch that the list showed and you did not choose stays out, whatever
`autoIngestNewBranches` says. Kickstart saves it as an exact exclusion: the whole branch when you
chose nothing on it, or the single session when you chose others on the same branch. A branch that
appears later still follows `autoIngestNewBranches`. A selection saved by an earlier version can lack
these exclusions. While `autoIngestNewBranches` is `true`, a branch you left out then shows as chosen
the next time you open the list. Clear it and save once more.

An exact branch exclusion still wins when `autoIngestNewBranches` is `true`. Clearing one available
branch records a denial for that physical clone and branch. It does not disable automatic discovery
for another branch or a sibling clone.

Kickstart keeps a saved project, clone path, branch, or session when the current scan cannot offer it
for editing. Another visible edit does not remove the unavailable choice. Kickstart removes an
available choice only after you clear it and save. If an unavailable branch belongs to an available
project, clearing that project and saving removes the branch with its parent.

## Physical clone identity

Peasant identifies a local clone with a resolved absolute physical path. It resolves symbolic links
before it compares or saves the path. A symbolic link and its target identify the same clone.

One Git remote entry can contain several `clonePaths`. One shared `branches` list applies to every
path in that entry. Peasant can use a Git remote or project name only when the current scan finds one
physical clone with that value. Peasant does not use a remote or name alone to choose between
ambiguous clones. An old selection entry without `clonePaths` stays readable and follows the same
uniqueness rule until kickstart migrates it from stored clone evidence.

For a project with no Git remote, Peasant uses the resolved path as identity. A remote that is
present but unparseable gives no canonical label: a named project keeps its bare discovery name,
and an unnamed project falls back to its resolved path suffix. When discovery resolves a project
name and the project records no remote, Kickstart shows that name with a short path when it must
distinguish equal names. When discovery resolves no name either, the project row shows only the
shortest trailing path segments that keep it distinct from the other path-identified projects in
the same scan; two rows that share a tail widen together. For an unnamed project, a resolved path
with no relative suffix, such as a filesystem root, is shown as the resolved path itself; otherwise
the label stays relative. The saved entry keeps the exact absolute clone path. The selection tree
never renders the `(unknown project)` placeholder, and kickstart never writes it to a saved
selection. See the
[Selection index example](../README.md#selection-index) for the saved YAML shape.

## Sessions with no recorded branch

A harness recording can omit the branch. When such sessions are a project's ONLY sessions, the
selection tree omits the branch level: they render directly under the project row. A project that
also records a real branch keeps the branch level, and its branchless sessions stay under the
`(no branch detected)` row beside the named branches. That label is display text only: the matcher
compares recorded branch names, so the placeholder can never match one.

`space` applies at every visible row grain:

- On the project row, Peasant saves a project rule for that exact clone path. The rule carries no
  branch list, so it admits the project's named branches and its branchless sessions together.
- On a branch row, Peasant adds that branch to the project's branch list. Checking the last branch
  row by hand keeps the branch-level rule; it does not turn into a project rule that also admits
  future branches.
- On a session row, Peasant saves that one session ID, or an exact session exclusion when the
  session was already admitted.
- On a mixed project's `(no branch detected)` row, Peasant expands the row into one explicit session
  rule per changed session. A selection adds the session IDs; a clear adds exact session exclusions.

Kickstart never saves `(no branch detected)` as a branch name or a branch exclusion. A selected
`(no branch detected)` row becomes explicit per-session rules in `sessions`; a cleared one becomes
per-session rules in `exclusions.sessions`. A saved file that still names the placeholder is resolved
into the explicit session IDs, or exclusions, of the sessions it covers when kickstart loads it; an
older file that carries the previous `(unknown branch)` label is recognized the same way.

## Exact exclusions

Each harness can store exact branch and session exclusions. Peasant applies positive project and
session rules first. It then applies these exact exclusions.

- A branch exclusion contains one resolved `clonePath` and one or more branch names. It does not
  exclude the same branch in another clone.
- A session exclusion contains one exact session ID. It still excludes that session when a project
  rule admits the session.
- Selecting the branch or session again removes its exclusion.

Harvest, viewer lists, the save gate, push, and `peasant prune --unselected` use the same matcher.
Direct links to stored history remain available. An exclusion changes discovery. It does not delete
local data.

## Convert old pathless selected rules

An old `selection.mode: selected` entry can identify a project by name or Git remote without a
`clonePaths` list. On the next kickstart run, Peasant compares that entry with sessions in the local
store. It migrates every matching stored physical clone to exact paths. A matching clone found only
by the current scanner starts clear.

When several saved rules apply to one matching stored clone, Peasant unions their branch lists,
removes duplicates, and sorts the result. For example, `[dev, main]` plus `[main, release]` becomes
`[dev, main, release]`. Disjoint lists such as `[main]` and `[release]` retain the clone with both
branches. If any matching rule has no branch list, the migrated clone remains unrestricted. An
already path-bound rule for that stored clone also contributes its saved branches while kickstart
canonicalizes the cohort.

Same-remote Git clones share one entry only when their resulting branch unions are equal. Unresolved
stored sessions remain exact session choices only when the canonical positive matcher admits them
after exact exclusions.

This migration runs in memory before the project editor opens. Peasant writes the exact paths only
after you confirm the final save. No, Back, quit, or cancel leaves the old file unchanged.

## Convert an old all-projects setting

An old `selection.mode: all` value contains no exact project list. On the next kickstart run, Peasant
prepares an exact `selected` list in memory. It uses sessions that are in the local store at the time
of that run.

- A scanned project starts selected only when Peasant can match it to a current stored session by
  harness and resolved physical path.
- A newly scanned project with no matching stored session starts clear.
- A stored session whose project is not available in the scan stays saved as an explicit session ID.
- The saved `autoIngestNewBranches` value does not change.

The conversion does not write the config when the screen opens. It writes only after you review and
confirm the final save. If you decline or cancel, the file stays unchanged and the conversion runs
again on the next kickstart run. Peasant does not have an old project snapshot. It cannot reconstruct
which projects existed when the old setting was written.

## Save with no effective project

Before the final write, kickstart checks the current selection against evidence from the current
discovery scan and the local session store. It asks for confirmation only when no effective project
and no available selected child session remain. A selected child with canonical project evidence
makes its parent project effective. A selected explicit session that is already in the local store can
also suppress the warning even when the discovery scan cannot find its project or path. Peasant keeps
its exact descendant identity and does not guess a project identity. A saved choice that is absent
from both the scan and the local store stays in the config, but it cannot suppress the warning or
create an unknown project row.

The confirmation states these effects:

- Existing projects stay ingested and indexed.
- The web viewer does not list them.
- They are not available for a future push until you change the selection.
- Peasant does not delete data.

The No choice is selected by default. Kickstart asks again on every run that reaches this state.
Choosing No or Back returns without a write. If you cancel, kickstart exits without a write. These
paths do not start ingest. Yes saves the no-project choice through the normal atomic config write. It
does not delete existing data.

## Viewer lists and stored data

Home and Map show every stored project. If one available child session is selected, its stored
parent project appears in that list. Showing the parent does not select its sibling sessions.

Selection controls future ingestion and the hook/CLI push and prune choices. It is not a browsing
filter and not an access-control rule for stored history: Home, Map/Review, the session and
project lists, search, the command palette, counts, and the share chooser show every ingested row
they are allowed to show for its origin, index readiness, and the explicit query or account bounds.
The share chooser still lists every ingested pushable session; a row the saved selector leaves out
of future automatic or CLI publication is marked outside the selection, and an explicit publish
from the chooser remains a separate user action. A restrictive, empty, stale, or invalid saved
selection cannot hide the library or produce an all-hidden state.

A direct link to a stored session or canonical project still resolves. Saving a narrow selection
does not delete files or database rows, and it does not unpublish Village copies.

`peasant prune --unselected` is a separate destructive command. It requires
`selection.mode: selected`. It checks harness, project, clone, branch, explicit session, and exact
exclusion rules. A stored session stays only when the complete saved selection admits its recorded
branch and exact identity.

Preview the deletion first. The second command shows the deletion preview and asks for confirmation
before it permanently deletes the listed sessions from the local database and filesystem.

<!-- verified-example: unselected-prune-commands -->
```bash
peasant prune --unselected --dry-run
peasant prune --unselected
```

Kickstart never runs this command. Changing the selection does not delete stored data.

Other lifecycle actions remain separate:

- Publish with the explicit share or Village push flow.
- Install or remove repository upload hooks with `peasant village hooks` commands.
- Remove local transcript data with `peasant prune`.

See also:

- [Kickstart CLI reference](cli/peasant_kickstart.md)
- [TUI keyboard shortcuts](TUI.md)
