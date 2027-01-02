# Kickstart

`peasant kickstart` sets peasant up. It asks where you want to do it, in your browser or in the
terminal. Both ask the same three short steps, save, and then offer to import your first sessions.

Kickstart never publishes a transcript. Sharing remains a separate, explicit action.

<!-- verified-example: kickstart-commands -->
```bash
peasant kickstart
peasant kickstart --reset
```

`peasant ftue` is an alias for the same command. Kickstart currently starts only when invoked; the
bare `peasant` command does not automatically open it.

## Setup in the terminal

The first page offers two places:

- **set up in your browser** starts the local web app from this window, opens
  [its setup page](#setup-in-the-browser), and shows the address in case the browser did not open.
  Peasant keeps running in the window until you press `ctrl+c`. `set up here instead` goes on in the
  terminal while the page keeps working. If peasant was already running, kickstart opens that one
  and leaves it running when you go. `--port` chooses another port.
- **set up here in the terminal** goes on in the window.

Then come three steps. A line at the top shows where you are, and a finished step is green.

1. **Usage.** `local` keeps everything on this computer. `online` logs you in with GitHub
   to village, the site where you share sessions with others. The page shows the login address for
   a browser that did not open; it works only on this computer, and `c` copies it. If the login does
   not finish, the step says why, names the log file, and lets you choose again.
2. **Preferences.** Whether sessions on a new Git branch come in without asking, how long Claude
   Code keeps its sessions (when Claude Code is on this computer), and what redaction hides. Local
   imports stay original unless you run `peasant redact`; redaction applies to what you publish.
3. **Review & save.** Every answer, and `save`. Until then nothing is written. Leaving earlier asks
   first, and changes neither `config.yaml` nor Claude Code's settings.

After the save, peasant shows how many sessions it found and where they came from. The scan starts
with the first step, so it has usually ended by then. If it has not, the page waits with
`skip for now` as the only choice, and the cursor goes to the import when the sessions appear. For the
first second after the choices change, `enter` does nothing, so a key meant for the page before can't
start or skip an import.

- **import all** takes every session listed.
- **choose which ones** opens the list. Everything starts in when nothing was chosen or imported
  before. `enter` puts a session, a Git branch or a whole project in or out. A wide window shows what
  the highlighted row holds beside the list.
- **import the ones you chose before** comes first when a saved choice takes in only some of them.
- **skip for now** saves no choice. A later `peasant harvest` then follows the choice already in
  `config.yaml`, or imports every session when there is none.

When two saved choices for the same project contradict each other, setup can't tell which sessions to
take. It says so, names the file to correct, and imports nothing.

The preview reads an imported session from the local store, and any other from the transcript its
harness wrote. It copies no transcript and writes nothing.

The import names its real stages and counts, and gives an estimate only when finished work supports
one. `ctrl+c` stops it; what was already imported stays. If it fails, your settings are saved and you
can try again. The count at the end can be higher than the number you chose, because sessions that
yours started come with them.

The last page offers commands, and `enter` runs the highlighted one after setup closes:

```text
peasant web start
peasant village push
peasant village login
```

Setup needs a window of at least 60 columns by 20 rows. In a smaller one it asks for more room and
keeps your place.

### What a save does

The save writes `config.yaml` in one step and refuses to overwrite a change made meanwhile. If the
review showed how long Claude Code keeps its sessions, that period is written next, to Claude Code's
own settings, whether you changed it or not. The review says so when it is a change.
Publishing preferences, the default license, the default visibility and automatic publishing are not
asked. They are in `peasant config`, and a save of setup leaves their saved values as they are.

Choosing sessions changes what is discovered and imported from then on. It does not hide sessions
already in the local store, delete them, or remove copies you shared.

## Setup in the browser

The local web app sets peasant up at `/kickstart`, in three short steps, and then offers to import
your first sessions. The steps, their words and their rules come from the server: what a step offers,
when it shows, and whether an answer is valid are decided there, and the page draws them. Setup fills
the whole screen, without the sidebar.

1. **Usage.** `local` keeps everything on this computer. `online` asks you to log in to
   village with GitHub, on the same row. You can go on with `online` only once you are logged
   in. If the login does not finish, the choice goes back to `local` and the row says why.
2. **Preferences.** Whether sessions on a new Git branch come in without asking, how long Claude
   Code keeps its sessions (shown when Claude Code sessions were found, or while the scan still runs),
   and the redaction level with an example made by the real redactor.
3. **Review & save.** Every answer with a way back to it, and the exact changes to `config.yaml`.

Saving comes before choosing sessions, so leaving after the third step loses nothing. The save imports
nothing by itself.

- **Import sessions (optional).** After the save you can choose sessions and import them, or skip. Only
  sessions that peasant already holds, or that you saved before, start chosen. Search, a harness
  filter and grouping by Git branch change which rows are listed, and never what is chosen. Skipping
  saves no selection, so a later `peasant harvest` still imports every session; `/selection` narrows
  it whenever you want. The box above the list decides about
  [projects that appear later](#projects-that-appear-later). It starts empty.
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
  `daemon.projectMode`, the box above the list, and leaves every other setting as it was. It edits a configuration that setup wrote: before setup has
  been saved it refuses to save, writes nothing, and says to run setup first at `/kickstart`. It has
  its own session, so opening it never disturbs a setup that is already open.
- **Many tabs.** Every tab of a page shares one live session. An answer in one tab appears in the
  others without a reload. If you change a field that another tab changed after you last looked, your
  answer is applied and the page says which field it replaced.
- **Coming back later.** Unsaved answers are kept in memory for as long as a page shows them, and for 30
  minutes after the last one is gone. If they are gone when a page comes back, for example because
  Peasant was restarted, the page opens a new session at the same step and puts your answers into it.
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
  links to publishing a session, home, and the collectives on village. Setup never publishes a
  transcript and never installs a Git hook. Both stay explicit actions that you start yourself.

The page is a client of the same local API as the rest of the app, and it accepts changes only from
the app's own origin. `--reset` exists only on the command line.

## Dense config editor

Use `peasant config` when setup guidance is not needed. `peasant settings` is an alias for the same
dense section-navigation screen. It has every setting, and setup asks only a few of them.

The config editor saves with `ctrl+s`, confirms discard on exit, and never imports or shares sessions.
If its Claude retention value changed, it commits config first and writes retention once afterward.
See [TUI keyboard shortcuts](TUI.md#config-screen) for its controls.

## Keyboard controls

| Action | Keys |
|--------|------|
| Move | `arrow keys` or `j` / `k` |
| Choose the highlighted row, or change it | `enter` |
| Go back | `esc` |
| Leave setup | `q` or `ctrl+c`; asks first when something is not saved |
| Stop an import | `ctrl+c`; `q` does nothing while one runs |
| Copy the login address | `c` |

The list of sessions has more keys, shown under it. See
[TUI keyboard shortcuts](TUI.md#kickstart-session-selection).

## Reset and standalone boundaries

`--reset` removes Peasant configuration, credentials, database, ingested data, and state before
starting again. It lists those paths and asks for confirmation first. Without a terminal it refuses
and removes nothing; pass `--confirm` to reset from a script. `--confirm` without `--reset` is
rejected. After a confirmed reset kickstart starts setup, which needs a terminal, so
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
It applies them when the scan has ended.

A project that Peasant finds for the first time starts clear, unless
[new projects are imported](#projects-that-appear-later). This is also true after you imported
all sessions on an earlier run. That saves only the projects found then. It does not select projects
that Peasant finds later. On the first run, with nothing saved or
imported yet, every project starts in.

## Projects that appear later

"automatically import sessions from new projects from now on" is a box under the list, in setup in
the browser and in the terminal, on `/selection`, and a switch in settings. It is one setting,
`daemon.projectMode`: `opt-out` is on, `opt-in` is off and the default.

- **On.** The next import takes in a project that is neither chosen nor left out. Its sessions are
  imported and nothing is published: a push still follows the choices you saved. When you open the
  list again the project is ticked, and a save gives it a rule like any other.
- **Off.** Only what you chose is imported.

The box says nothing about the projects on the list. Each save records all of them in
`selection.knownProjects`, chosen or not, and what was on the list and not chosen stays out, whatever
becomes of its folder. A project you did not see yet comes in by itself, unless one of these holds:

- One of its sessions is older than the last save of the list, or than the moment the switch was turned
  on. A project that appeared while the page was open waits, too.
- Its repository, one of its remotes, or its folder or one above it is known. Remotes are compared by
  owner and name: the host, upper case and `.git` at the end make no difference, so an SSH alias is the
  same remote. A remote that is a path is the folder it names, so a clone of a left-out folder stays out.
  Outside Git, a folder above a known one is known as well.
- It starts with the same commit as a left-out project. It can be that project, renamed on its site and
  cloned again, or a fork of it: Peasant cannot tell. A fork of a chosen project, with a remote of its
  own, comes in.
- It has the name of a left-out project that Peasant cannot recognize in another way: one outside Git, or
  one that was gone before an import could record it. The name is that of the folder or of the repository
  in a remote. Upper case, and a number or "copy" at the end, make no difference.

While the box is on, an import records the repository, the remotes and the first commit of each known
project whose folder is there, and again after its Git configuration changed. So a repository that is
moved, renamed or cloned later stays out. A folder that does not answer within a second, as on a drive
that is away, is taken for gone in that import.

A session's folder that is gone was often a worktree, so Peasant also records the repository it probably
belonged to: the one around it, and the ones its name, or the name of a folder above it in the home
folder, starts with. That finds `app`, or a bare `app.git`, for `app-fix`, `app-worktrees/fix`,
`app.worktrees/fix`, `worktrees/app/fix` and `.worktrees/app-fix`.

What waits is on the list without a tick, and the log has a line with the reason: the web server writes
it, and so does `peasant harvest` when its output goes to a file. A repository Git cannot read waits, and
so does a project of Cursor, whose recordings do not say when they started. Tick it once and it is
chosen.

The limit: a left-out project of which Peasant knows only the name, because it is outside Git or was
deleted before the save, comes in like a new one when it comes back under a completely different name with
only new sessions. So does a copy of a left-out project that was made a new repository with `git init`,
and a left-out repository that was renamed on its site and cloned again with `--depth 1`, because such a
clone does not say how its history starts. It is imported on this computer only, and nothing is published.

A Git repository inside another folder or repository is a project of its own.

Turning the switch on in settings makes the same record. Peasant first searches this computer for
projects, and the switch shows on when they are recorded. The ones without a rule are left out, also
the ones that appeared while the switch was off. If a harness or a folder of its recordings cannot be
read, the switch stays off and says why, because you would not see every project on the list.

Without `knownProjects` nothing counts as new, whatever the file says. An older version could turn
the switch on without any effect. It is shown as on, and it starts to work with the first save of the
list, or when you turn it off and on. With `mode: all` every project comes in, so `/selection` shows the box ticked; a save then turns
the setting into a list and keeps the box. In `peasant config`, a project that appeared since the last
save is shown as left out, and an edit of the list there saves it that way.

## New branches of a chosen project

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

The branch can be in another folder. Once a save has recorded `knownProjects`, a branch in a new
worktree of the same repository comes in like one in the folder you chose. A branch you left out in
one folder stays out in all of them. If you chose only some sessions of a project, and no whole branch,
no new branch of it comes in. A selection saved by an earlier version has no `knownProjects`, so its
worktrees stay out until you save the list once. They are on the list without a tick.

An exact branch exclusion still wins when `autoIngestNewBranches` is `true`. Clearing one available
branch records a denial for that physical clone and branch. It does not disable automatic discovery
for another branch.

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

Choosing works at every visible row grain:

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
  exclude the same branch in another clone that you chose. It does keep the branch out of worktrees
  that come in because new branches do.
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

The list of sessions starts no import and saves nothing while no session is in; it asks for at least
one. To go on without sessions, choose `skip for now`.

In the browser, `/selection` can save an empty choice, and its review says `selection: nothing chosen`
first. An empty choice has these effects:

- Existing projects stay ingested and indexed.
- They are not available for a future push until you change the selection.
- Peasant does not delete data.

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
does not delete files or database rows, and it does not unpublish village copies.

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
