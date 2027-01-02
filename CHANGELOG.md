# Changelog

All notable changes to Peasant are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and Peasant follows
[Semantic Versioning](https://semver.org/). Published versions link to their
GitHub Releases, which hold the signed artifacts and checksums. A version that
was tagged but not published links to its tag instead.

## [0.52.1] - 2027-01-02

- show every agent's own logo (#1667)

## [0.52.0] - 2027-01-02

- show each agent as its icon in the import list (#1665)
- import sessions from new projects when asked to (#1662)

## [0.51.3] - 2027-01-02

- say plainly what each setup screen is for (#1658)

## [0.51.2] - 2027-01-02

- call the online app village (#1660)

## [0.51.1] - 2027-01-01

- import only the sessions that are ticked (#1657)

## [0.51.0] - 2027-01-01

- list annotations on messages, also when the message is gone (#1645)
- redact annotations before they are published (#1629)
- stop making automatic annotations (#1632)
- harvest Claude subagents whose files hold lines Peasant doesn't know (#1620)
- harvest one project with --project (#1621)
- say how many missing messages an update adds (#1643)
- keep deleted transcripts deleted (#1626)
- leave the publication state to the page (#1648)
- take back the old copy of an annotation that moved (#1653)
- remove place and camera details from images in tool results (#1644)

## [0.50.2] - 2026-12-31

- redact the whole private key (#1647)

## [0.50.1] - 2026-12-31

- keep the original text that only the database holds (#1640)
- only harvest, and leave saved sessions as they were recorded (#1631)
- keep unchanged sessions published as they are when they are read again (#1630)

## [0.50.0] - 2026-12-31

- stop redact and review when the settings cannot be read (#1622)
- finish an interrupted upgrade from the saved copy (#1625)
- take a published transcript back, or delete it, from the command line (#1624)

## [0.49.1] - 2026-12-30

- publish automatically only sessions whose folder is known (#1614)
- serve only a segment's own turns when a reply's span contains its thinking (#1574)

## [0.49.0] - 2026-12-30

- show where a pull request was recorded (#1602)
- say what automatic publishing does, and fill small gaps in setup and metrics (#1601)

## [0.48.1] - 2026-12-30

- show only whole totals, and open project previews in setup (#1596)
- warn about an unreadable Antigravity database instead of stopping (#1598)

## [0.48.0] - 2026-12-30

- give projects one session count and one name, and keep home's menus on the page (#1588)
- automatic publishing sends the sessions you start after you turn it on (#1587)
- open home's search results at the turn they quote, and say what a scan and a project hold (#1593)

## [0.47.2] - 2026-12-30

- show matched words in bold, and update open lists when a publish ends (#1580)
- open links and search results at the turn they name (#1582)

## [0.47.1] - 2026-12-29

- name a session the same in search as on home (#1569)

## [0.47.0] - 2026-12-27

- leave the outcome estimate off the peasant tui screens (#1565)
- draw the older session lists like the new home (#1567)

## [0.46.0] - 2026-12-27

- open the session page on the conversation (#1559)

## [0.45.0] - 2026-12-26

- write new references in lowercase (#1548)
- one line for each session at home, and one view menu (#1550)

## [0.44.0] - 2026-12-26

- show a change on one page (#1546)

## [0.43.1] - 2026-12-26

- count hidden details one way in every publish step (#1540)
- say less during a harvest, and only what is true (#1544)

## [0.43.0] - 2026-12-26

- say less in the terminal, and say who can read a push before it is confirmed (#1532)

## [0.42.2] - 2026-12-26

- fix the clear flaws in lists, search, broken links and setup (#1529)
- name a session the same in every list (#1536)

## [0.42.1] - 2026-12-25

- follow the terminal background and say what a stopped command did (#1522)

## [0.42.0] - 2026-12-25

- ask in plain words, keep a log of each store upgrade, and bring setup and the home tip in line with the canvas (#1500)
- open the current session without its id (#1499)
- show how far each project's import is (#1502)
- end every question at ctrl+c and at a terminate signal (#1506)
- list the newest sessions first in setup, and even out phone and settings spacing (#1507)
- say "log in" in every message, page and help text (#1511)
- say the store needs an upgrade instead of waiting unseen (#1512)
- open the label box beside its turn, and count files from sessions (#1515)
- find Cursor sessions in folders with a dot or a leading underscore (#1516)

## [0.41.0] - 2026-12-25

- say when sessions were last active in setup, and guide the empty, loading and logged-out pages (#1497)
- a page per project, a session next to your usual one, and a publish check measured from its start (#1489)

## [0.40.0] - 2026-12-25

- leave out the parts peasant can't read, and redact exports by default (#1484)

## [0.39.0] - 2026-12-25

- plain words, amber progress and working addresses on the changes page and code map (#1485)
- say who can read a transcript and why a login failed, and save the automatic publishing rule (#1491)
- change a feedback screenshot and its label together, and log why a list could not be served (#1490)

## [0.38.4] - 2026-12-24

- draw the code map and review for TypeScript in released builds (#1478)
- list the sessions whose project folder is gone, and say at once when a login can't work (#1481)

## [0.38.3] - 2026-12-24

- open the session list on the import, not on skip (#1474)

## [0.38.2] - 2026-12-24

- keep the text of Codex's completed items (#1470)
- keep a session's pictures when an import is cut short (#1471)

## [0.38.1] - 2026-12-24

- mark the optional setup step, and draw closed steps as plain text (#1463)
- draw and copy a session's tool calls (#1466)

## [0.38.0] - 2026-12-24

- keep the mark that a tool call failed (#1459)
- session overview, search, graphs, notes in the margin, and a metrics page (#1457)
- say when the disk is full, and don't count what wasn't stored (#1461)

## [0.37.0] - 2026-12-24

- ask who owns local sessions only when some have no owner (#1446)
- make the session list read like the approved boards (#1451)
- say plainly when a long session's new turns aren't counted (#1455)

## [0.36.0] - 2026-12-24

- keep publishes running in the background, stop them truthfully, and send large sessions in parts (#1432)
- say when the first import stopped, and rejoin one that runs (#1435)
- warn only about sessions a run could not repair (#1437)
- one project id in setup and harvest, and a full import count (#1438)
- fold the first-sessions list, and use fairtrade 0.11.0 in the sidebar (#1441)
- say a cancelled publish was stopped, not that it failed (#1444)
- roll back a stopped import instead of crashing (#1447)

## [0.35.0] - 2026-12-23

- set up peasant in three steps in the terminal (#1427)

## [0.34.0] - 2026-12-23

- re-pin fairtrade 0.9.1 and align home families to the compact disclosure (#1401)
- give feedback from a panel beside the page (#1411)

## [0.33.1] - 2026-12-23

- hide transcript text in screenshots for good, and keep names out of the issue link (#1417)
- keep left-out sessions out of later imports (#1419)

## [0.33.0] - 2026-12-23

- publish without a collective, and one list to choose from (#1409)
- run the web server in the foreground and end a failed login at once (#1408)
- say who can read an updated transcript, and publish only after every scan passed (#1414)
- set up peasant in three steps, then choose first sessions (#1410)

## [0.32.1] - 2026-12-15

- re-pin fairtrade 0.9.0 and follow its one horizontal transcript timeline (#1392)

## [0.32.0] - 2026-12-12

- project and show owner, author and producer on every local surface (#1387)

## [0.31.6] - 2026-12-12

- re-pin schema 0.71.2 and fairtrade 0.8.1 for zod 4.6.7 (#1388)

## [0.31.5] - 2026-12-12

- lift the web's vulnerable transitive packages to their patched releases (#1384)
- link the privacy notice from the publish popup (#1386)

## [0.31.4] - 2026-12-12

- run the web unit suite in a required job, and answer an out-of-range children page with the contract's code (#1381)
- bump fairtrade to 0.8.0 and read its --asb-page-pad in the claim card (#1383)

## [0.31.3] - 2026-12-11

- adopt fairtrade 0.7.9 so disabled buttons read as unavailable (#1378)

## [0.31.2] - 2026-12-11

- link home to publishing several sessions (#1375)
- re-pin schema 0.71.1 and fairtrade 0.7.8, read offset page queries through the contract, and keep the claim prompt inside the page margin (#1374)

## [0.31.1] - 2026-12-11

- re-read annotation authors after a day and advance the manifest on a confirming read (#1372)

## [0.31.0] - 2026-12-11

- skip annotation re-read on matching identity revision (#1336)
- add sessions grep to search entries across sessions (#813)
- name the license choice and link the privacy notice in push and kickstart (#364)
- read bulk pull content under bounded parallelism (#1334)

## [0.30.0] - 2026-12-11

- retry the session lock open when a concurrent creator wins on macOS (#1358)
- web claim controls for the local owner prompt (#1304)

## [0.29.2] - 2026-12-10

- disabled controls use fairtrade's unavailable state (#1350)
- remove the unreachable flat sync list and check grouped paging before the gather (#1346)
- reuse helper scopes, restart the chooser when the library moves, and gather once per read (#1353)

## [0.29.1] - 2026-12-10

- make disabled buttons read as unavailable in both themes (fairtrade 0.7.6) (#1341)
- word an over-cap size one way, and drop the scanned count when the review cannot read the scan (#1347)

## [0.29.0] - 2026-12-10

- wire Antigravity CLI defaults, config, and settings (#1311)
- add Antigravity CLI session adapter and transcript indexer (#1312)
- wire Antigravity CLI surfaces and layout docs (#1313)
- page the share chooser's grouped sync read through the contract (#1333)
- say why a publish scan failed, and stop the scan when the popup gives up (#1332)

## [0.28.2] - 2026-12-07

- unify GitHub issue form prefill, multi-capture flow, and text-only masking (#1317)
- unify session name candidates and preserve read detail fields (#1318)

## [0.28.1] - 2026-12-01

- serve subagent links on segment rows and load one lazy schema copy (#1300)

## [0.28.0] - 2026-11-30

- open long sessions with Fairtrade's progressive reader (#1292)
- open sessions from a metadata-only frame with progressive subagents and Download JSON (#1296)
- close progressive-read review gaps and show compaction boundaries by default (#1298)

## [0.27.0] - 2026-11-30

- serve Claude Code compaction details as native metadata (#1276)
- retry by default for an unset incomplete-settle policy, and cover every cause (#1277)
- report an already consolidated search index instead of asking for a re-run (#1279)
- roll child commits up through every parent level, with review follow-ups (#1283)
- keep the opening session frame under the browser limit (#1285)
- let a Codex session with a malformed own session_meta settle (#1284)
- serve metadata-only and progressive timeline reads for long sessions (#1286)

## [0.26.0] - 2026-11-30

- record commits per repository directory and roll child commits up (#1202)
- retry a Codex session whose parent rollout could not be read (#1274)

## [0.25.0] - 2026-11-29

- raise the upgrade size limits to 512 MiB (#1220)
- mask the publish dialog and project group rows precisely in feedback captures (#1224)
- give a malformed-record capture failure one remedy (#1157)
- report explicit annotate session outcomes in index profiles (#1172)
- run dry-run sessions through the bounded worker pool (#1174)
- make the dashboard readiness wait cancellable (#1156)
- print usage only for invocation errors and refuse unknown group subcommands (#1159)
- answer status plainly for a worktree's shared hooks directory (#1028)
- write per-run harvest warnings and errors to the state log directory (#1173)
- start the observation writer hold target once the lock is held (#1024)
- report sessions over the redaction input cap as too large to publish (#1018)
- bound the served transcript blob read at the publication cap (#1026)
- scope stored-session upkeep to the --source-harness of a native harvest (#1027)
- refuse a read-only data dir before harvest and verify --repair run (#1020)
- ingest a JSONL transcript that starts with a UTF-8 BOM (#1019)
- retry transient publish failures and use per-phase deadlines (#1022)
- serve mock sessions' turns on the transcript segment reads (#1012)
- maintenance writers take the harvest run lock (#1023)
- switch stored OpenCode v1 sessions to their migrated v2 copies (#1225)
- wire the session detail to the store and annotation types (#1015)
- write one session transcript to stdout with --stdout (#1011)
- wait for the clear in every Capture.Close call (#1235)
- keep Claude Code tool calls and results in sessions search (#1168)
- shrink the binary under the 0.23.0 upgrade limit and guard every release (#1237)
- stop retrying stored-content recovery for running OpenCode sessions (#1234)
- open a valid mock session in the visual scripts and read turns from segments (#1016)
- add --orphans to remove sync directories with no database row (#1152)
- let --source-harness scope the timer without --source-path (#1155)
- commit detection parses the captured transcript bytes (#1014)
- settle legacy-derived OpenCode sessions at their own index target on managed stores (#1248)
- give Claude Code and Codex compactions generated-summary provenance (#1233)
- re-anchor stale transcript-position mutations and gate them in CI (#1006)
- stop an unready forked server and harden the review follow-ups (#1158)
- compare the managed-generation lane against its own indexer version (#1025)
- limit the OpenCode managed adapter target to its stored origin (#1254)
- serve a running OpenCode session and stop the refused recovery (#1245)

## [0.24.0] - 2026-11-29

- preview a raw session while choosing sessions to import (#1144)
- install a context change by referencing the existing parsed generation (#1179)
- store every agent reply as one entry with its thinking and tool calls as children (#1094)
- preview review follow-ups and skip nested worktrees in the import boundary test (#1186)
- settle and reference OpenCode context-only refreshes without a parse (#1198)
- ingest OpenCode 2.4 split assistant parts (#1184)
- send the preview byte extent and served turn numbers, and draw the hollow minimap tail (#1196)
- add an in-app feedback button that opens a pre-filled GitHub issue (#1191)
- mask feedback captures at mount points and always mask the redaction review (#1206)
- local owner identity and claim log (#951)
- mask paths, branch names and settings data in feedback captures (#1210)
- feedback button tests for risky paths and review cleanups (#1212)
- feedback button polish from the final review (#1214)
- report a completed shutdown as stopped in web stop (#1211)

## [0.23.0] - 2026-11-21

- settle a context-only change after validating it instead of parsing (#1149)

## [0.22.0] - 2026-11-20

- return a failed commit instead of reporting success (#1134)
- rebuild the search index with a wider postings budget and estimate it in the upgrade plan (#1136)

## [0.21.3] - 2026-11-20

- take the SQLite writer before any store write reads (#1130)
- label an empty dry-run census as a forecast and tidy review follow-ups (#1132)

## [0.21.2] - 2026-11-20

- drop the empty forecast header and tidy progress follow-ups (#1126)
- let the sweep wait for the SQLite writer instead of failing as locked (#1127)

## [0.21.1] - 2026-11-19

- create the release draft and its assets in one command (#1103)
- annotate sessions whose duration lost a millisecond on save (#1104)

## [0.21.0] - 2026-11-18

- ask a validator before re-parsing an unproven managed refresh (#1088)
- name undeclared adapters and build the skip-budget measurement (#1093)

## [0.20.0] - 2026-11-18

- prove and settle unchanged managed generations without parsing (#1081)
- declare producers, plan refresh, and show session work in dry-run (#1083)

## [0.19.0] - 2026-11-18

- handle interactive consent read errors (#1069)
- complete the live import profile and clear the upgrade review follow-ups (#1071)
- settle a managed-generation metadata refresh without parsing (#1078)

## [0.18.2] - 2026-11-17

- cut a release (#1060)
- treat an already-gone web server as stopped (#1064)

## [0.18.1] - 2026-11-17

This version was tagged but never published as a GitHub release. Checksum
verification failed because the bare Windows `.exe` was not staged at its
checksummed name. Its changes shipped to users in 0.18.2.

- cut a release (#1057)

## [0.18.0] - 2026-11-16

This version was tagged but never published as a GitHub release. The
cross-repository schema-parity gate failed before any artifacts were created.
Its changes shipped to users in 0.18.2.

### Added
- `peasant migrate --schema-only` upgrades the store schema and stops before
  converting sessions.

### Changed
- Commands now show the store upgrade steps instead of running them silently.
  At a terminal, a quick upgrade runs without asking when disk space is not
  tight; an upgrade with a long step or tight free disk asks first.
- A git hook that encounters a long upgrade skips publishing and exits 0, so
  it does not block git. It names `peasant migrate --schema-only` to run in a
  terminal before pushing again. A script or CI run also skips a long upgrade
  and exits non-zero; `peasant migrate --schema-only --confirm` permits it
  without a prompt.
- The local web server refuses to start when the store needs an upgrade and
  names `peasant migrate --schema-only` to run in a terminal. Run
  `peasant web start` in a terminal to upgrade first and then start the server.
  An import the local web app starts, including the one its setup starts when
  it is saved, refuses a store that needs an upgrade the same way and changes
  nothing.
- `peasant migrate` runs the schema upgrade as its first phase, before its
  session conversion phases. `peasant migrate --dry-run` prints the upgrade
  plan for a store that needs it without changing anything.
- An import no longer rewrites a transcript file whose bytes did not change.
  For example, after an adapter version bump only the metadata file is
  rewritten. A session stored in the older index format is also not
  re-indexed when only its metadata changed. A session stored as a managed
  generation, which is most sessions, is still re-indexed after a
  metadata-only change, because the generation keeps a copy of that
  metadata. An indexer upgrade or an explicit re-index re-indexes every
  session.
- Unreferenced image files are collected once at the end of an import instead
  of after every session. If a run stops early, the next completed run retries
  the collection.
- Discovery shows how many files it has processed out of the total and how many
  required re-reading, for example:
  `discovering claude code sessions... (812/13631) · 219 required re-read`.
  The setup in the local web app shows the same file count while it scans.
- Every import keeps its timing profile: `peasant harvest`, the kickstart
  import and the imports started from the local web app (its import and its
  setup) each store it with the run's audit row. `harvest --profile-index` now
  only decides whether the profile is also printed. Each run also records one
  `refresh` row for every session it refreshed, with the reason.
- A session whose native source could not be read is recorded in the run audit
  as `adapter_capture_failed`. `adapter_refresh_unavailable` now names only the
  warning that a refresh could not run and the previous copy was kept.
- An import that is cancelled before it finishes records its run row and the
  stages it measured.

### Fixed
- A publishable partial capture with missing publication metadata is repaired
  by an ordinary harvest. Unchanged, unpublishable refusals remain settled.
- Pair-repair and publication-capture failures each report once, even when
  both concern the same unavailable source. Restoring the source permits a
  retry; a forced retry reports again.

### Database
- A store upgrade estimates the free disk it needs and refuses before the first
  step if available space is below that estimate. Actual usage can differ. If
  free space is unknown, it warns before a long step and continues. Ctrl-C rolls
  back the running step and keeps the finished steps; run
  `peasant migrate --schema-only` to resume.
- The turn count recount that 0.17.0 ran when it first opened the store is
  now a step of the store upgrade, right after migration 77, and the open no
  longer runs it. Its time grows with the number of stored sessions, so at a
  terminal the upgrade asks first, and a script or a git hook leaves it for
  `peasant migrate --schema-only`. A store whose 0.17.0 recount did not finish
  is behind until that command runs it.
- Migration 78 admits the Antigravity CLI and IDE in the stored harness set.
  It copies the sessions and daily summary tables, so its time and the free
  disk it asks for grow with the number of stored sessions (about half a
  second for 20,000 sessions in one synthetic run). Its estimate is twice the
  modeled tables and indexes, and the upgrade counts
  it as a long step on every store. Upgrading from 0.17.0 or earlier, a git
  hook skips publishing (git is not blocked) and a script refuses until
  `peasant migrate --schema-only` runs in a terminal.
- Migration 79 stores a profile of every import. `ingest_run_stages` holds one
  row per pipeline stage per run (duration, counts, bytes, time spent waiting
  for the write lane), kept for the latest 100 runs, and `index_log` gains
  `parse_ms`, `write_ms` and `bytes`. `ingest_run_outcomes` now holds a
  `reason_id` in place of the `kind` and `reason_code` text: the kinds and
  reasons live in `ingest_outcome_kinds` and `ingest_outcome_reasons`, each
  reason with a stable id. A query that read `kind` or `reason_code` must join
  those tables; `docs/harvest-audit.md` has the new queries. The upgrade
  rebuilds that one small table and keeps every row of the latest 100 runs.
- Migration 81 separates source-unavailability evidence by diagnostic lane.
  Existing reasons are retained in the stored-content lane. The rebuild is a
  long step when that ledger has rows and quick when it is empty.

## [0.17.0] - 2026-11-12

### Added
- Load-more boundaries in a long transcript, the scrubber ticks and the jump
  alert name conversation turn ranges, such as "turns 20–43 of 77", in place
  of segment and byte sizes.

### Changed
- Session lists, the transcript header, analytics and exports show a session's
  conversation turns: the user and assistant turns that hold text or an image.
  System and tool rows are no longer counted, so the number shown for a
  session can drop, for example from 69 to 60. In the API, `turnCount` again
  counts every folded turn and the new `conversationTurnCount` carries the
  conversation count. This requires a Village deployed with schema 0.51.0;
  deploy Village first.
- An assistant reply is typed by whether it holds prose, for cursor, opencode
  and Claude sessions (closes #959).

### Database
- Migration 77 recounts both turn counts of every stored session, once, the
  first time the store is opened after the upgrade. A session with no stored
  entries keeps the counts it had.

## [0.16.2] - 2026-11-12

### Fixed
- Search finds entries again after the 0.16.1 upgrade. The 0.16.1 store
  upgrade pointed the transcript-entry search triggers at a retired index, so
  entries written afterwards were missing from search, and an entry deleted
  afterwards could leave its words behind, where they could match an unrelated
  entry that later reused its row. Opening the store repairs this once: a store
  without leftover words only adds the missing entries, which takes moments; a
  store with leftover words rebuilds the whole search index once, which reads
  all stored text and can take several minutes.
- Only a command run in a terminal performs that one-time rebuild, and it
  prints a line before it starts. A git hook, a script, a CI job or the
  background web server that finds a store needing it skips its work and names
  the command to run: `peasant harvest` or `peasant web start` in a terminal.
  `village push` reports the run as nothing attempted, so a git hook never
  blocks the push; other commands exit non-zero. `peasant migrate` and
  `peasant reclaim` refuse it without a terminal unless `--confirm` is given,
  which runs the rebuild as the user's explicit choice.
- A failed transcript window load shows one alert, not two, with a retry.

### Database
- Migration 76 (`schema-76`) repairs the search index left by migration 75.
  Upgrading from 0.16.1: the first command you run in a terminal may rebuild
  the search index once, which needs free disk space for a new index. A store
  that never ran 0.16.0 or 0.16.1, including one upgraded straight from
  0.15.x, does not need this repair rebuild. The earlier migration 75 can still
  rebuild the search indexes while upgrading from 0.15.x; see 0.16.0 below.
  As a small-scale estimate, on 2026-11-12 a synthetic store containing 70 MiB
  of repetitive indexed text took about 0.9 seconds to repair. Real times vary
  with the amount and content of text, hardware and disk, and can be much longer.
- If an interrupted 0.16.0 or 0.16.1 upgrade left conversation turn counts at
  zero, `peasant harvest index --all` can rebuild them from the saved files.
  This forces a re-index of all saved sessions and can itself take a long time.

## [0.16.1] - 2026-11-11

This is the first published release containing the changes listed under
0.16.0. Its upgrade has the same store migration and refresh costs; see the
database notes below.

### Fixed
- The web provider display follows the complete schema inventory instead of a
  fixed count, and harvest help derives the list of supported sources from the
  adapter registry. Release validation also fixes source-root handling under
  `-trimpath` and pins the matching Village contract.

### Database
- **Upgrade from 0.15.x:** this release applies the 0.16.0 store migrations,
  including a turn-count backfill and a search-index rebuild over stored text.
  Discovery can re-read cached Claude sources, and the next harvest can also
  refresh and re-index older Claude and OpenCode sessions. The work grows with
  stored text and affected sessions; the store upgrade does not show
  step-by-step progress. Allow time and free disk space; the 0.16.0 notes below
  describe the individual changes.

## [0.16.0] - 2026-11-11

This version was tagged but never published as a GitHub release. Its changes
shipped to users in 0.16.1, with the additional fixes noted above.

### Added
- `harvest --session` and `harvest index --session` process the named sessions
  together with their child sessions and any ancestors that are not recorded
  yet. `--no-related` narrows the run to the named sessions themselves.
- `--harness` is accepted as an alias for `--source-harness` on `harvest` and
  `harvest index`; both names set the same filter.
- The transcript shows local images in order with text. Image bytes stay in the
  local content-addressed store; published transcripts report omitted images
  without uploading those bytes. Attachment control records have shape-only
  previews, and retained control payloads are capped at 256 KiB.
- `peasant layout list` and `peasant layout capture` describe observed session
  layouts for Grok Build, Devin Desktop, Cline, Kiro and Cursor. These probes
  do not add ingestion for the observed tools; their default reports omit
  transcript content and identifying metadata.

### Changed
- `open --session` no longer passes `--force`. An unchanged session is not
  re-extracted or re-indexed; opening it still refreshes that session's commits.
  `harvest` gains `--refresh-commits`, off by default, for the same refresh
  without opening the dashboard.
- `harvest --session <unknown>` now exits non-zero and prints the reason it
  could not use the session. It used to exit 0 and report the session as
  unchanged.
- A `--source-harness`/`--harness` or `--since` that excludes a named session is
  now an error naming the filter that excluded it. It used to be silent.
- The dashboard's one-session re-index now processes that session's related
  sessions too, matching `harvest --session`.
- `open --session` and `harvest --session` re-capture the named session's
  subagents as well, so `open` time grows with the session's subagent count.
- A named session that is recorded but can no longer be read keeps its stored
  transcript, receives the same store-side upkeep a full harvest gives it,
  exits 0, and prints one warning on stderr. `open` opens the stored copy and
  says so on stderr; `harvest index --session` names the saved pair it could
  not read instead of a source. It used to be silent.
- A plain `harvest index` now keeps the Codex rollout catalog current as it
  walks the Codex source for canonical facts. It used to walk Codex and write
  nothing, so a database maintained only through `harvest index` never gained
  the catalog.
- Home reads sessions in bounded pages, remembers its view and groups, and
  keeps the reader's place. Large transcripts load in segments, with more
  content read on demand; earlier history remains available on request.
- Conversation turn counts agree across the list, transcript, export and
  publication. The web remembers the system-entries toggle and shows a channel
  failure separately from the connection notice.

### Fixed
- A harvest that finds a stored transcript written by an older adapter revision
  now re-reads and republishes it once, then settles. This includes
  `harvest logs`, which has no database and used to keep the old projection
  forever, and rows that recorded no adapter revision at all. A retained latest
  attempt parsed at the current revision also advances the stored stamp, so the
  row is not re-read on every harvest.
- OpenCode idle markers are interpreted instead of reported as unknown;
  failed markers retain their failure text when available.
- A full web import applies the saved session selection instead of importing
  every discovered session. Claude subagents with API-request records that
  omit `isSidechain` are no longer left out solely for that reason.
- Transcript failures name their operation and remain local to the failed
  channel. Per-turn duplicate files-read panels are removed; the session-wide
  Files tab remains available.

### Database
- **Upgrade from 0.15.x:** migrations 70–75 (`schema-70`, `schema-71`,
  `schema-72`, `schema-73`, `schema-74`, `schema-75`) update the local store.
  The turn-count backfill folds stored sessions, and migration 75 rebuilds
  search indexes over stored text. Time and temporary disk use grow with the
  size of the store. The upgrade runs when a command opens the store; these
  versions do not show step-by-step progress during it.
- The next harvest may also re-read and re-index stored sessions. The OpenCode
  adapter targets increase (`opencode-adapter-4`, `opencode-adapter-5`), and
  the Claude indexer targets increase (`claude-indexer-24`,
  `claude-indexer-25`). Older or missing adapter stamps can also make sessions
  eligible for a one-time refresh. The cost grows with the number and size of
  affected sessions; harvest shows its normal import stages, not a prior
  estimate of all the work.
- Claude discovery may re-mine cached source files once as its identity proof
  changes, so discovery time can grow with the files it needs to read again.

## [0.15.0] - 2026-11-08

### Added
- `peasant sessions review` checks named sessions for what redaction leaves
  behind, in memory and writing nothing: credentials in formats no rule knows,
  passwords on a `mysql -p<password>` command line, tool calls that read or
  wrote a credential file, other people's email addresses in any message or
  tool call, link-shareable documents, and the redaction module's advisory
  hits. A finding shows a masked preview, never the matched text; an address
  keeps only its top-level domain and a tenant link host only its fixed suffix.
  It exits 4 on findings and 1 when a session could not be reviewed.
- Residue hits that ordinary git, go and build output triggers are advisory:
  `residue_base64_long`, `residue_hex_long`, `residue_go_import_path`,
  `residue_git_branch_output`, `residue_git_remote_ssh` and
  `residue_git_remote_https` are listed with `"advisory": true` and never change
  a session's status from `clean` or make the review exit 4, so ordinary coding
  sessions review clean. Every other residue rule blocks, `residue_bearer_token`
  and any rule added later included.
- Review credential coverage: line numbers a Read tool prints are removed and
  JSON tool output is decoded before the line patterns run; `.env.<name>`
  files (templates excepted) and `.kube/config` count as credential files,
  written through Write or Edit as well as read; and a value with symbols or
  no digit is caught when its name ends in `password`, `passwd`, `passphrase`,
  `secret` or `token`.
- `--sessions-from` accepts a `sessions review --json` document and takes only
  its clean sessions. Each session left out is a `session_refused` warning, and
  a document with no clean session is refused. Any object whose `status` is a
  review status is held to that rule whatever key names it, and a reshaped
  review is refused: a finding, a row without its status, conflicting id keys,
  a repeated key, or a key that differs from a known key only in case.
- `village share` offers transcripts you already published to collectives, named
  by UUID, page URL, `--session` or `--sessions-from`, without pushing again. It
  asks once; `--yes` confirms in advance, and with `--json` or no terminal and no
  `--yes` it refuses, exits 3 and shares nothing. A collective that already has a
  share, live, rejected or taken back, is not asked again. `--dry-run --json`
  prints the plan. It uploads nothing and changes no visibility or license. It
  exits 3 whenever it sent no share request, every target failing included,
  and 1 only when it sent one and something failed.
- `sessions search --tag` filters search results by tag, like `sessions list`.

### Changed
- Transcripts focus on conversation: empty top-level system entries no longer
  project, and system records carry their producer's control kind. Turn counts
  in transcript detail, export and publication exclude system turns.

### Fixed
- Grouped search uses the ranked page and its documented result cap. Search
  offsets above 5000 are refused instead of advertising an unusable next page.

## [0.14.0] - 2026-11-04

### Added
- Every publish to Village states which client built it: `client.name` is `peasant` and `client.version` is the running
  binary's version. A build whose version is not SemVer, such as a `dev`
  build, leaves `client` out. The field does not change a held transcript's
  fingerprint, so an upgrade does not make a published transcript look changed.
- `sessions list` selects sessions by what happened inside them. `--has` takes
  `subagent`, `skill`, `mcp`, `compact`, `clear`, `model-switch`, `background`
  and `partial`, and every named facet must hold. `--min-turns` and `--max-turns`
  bound the `turns` column. Each `--json` row now states `facets`.
- `sessions prompts <session-id>` prints only what the person typed in a
  session, with `--json`, `--max-chars` and `--include-commands`. It reads both
  stored representations, and it warns with `capture_bounded` when a session's
  stored text is a bounded preview.
- `peasant service install|status|uninstall` (Linux) manages a systemd user
  timer that runs `peasant harvest` and then `peasant redact --all` on a
  schedule (`--interval`, default 1h, or `--on-calendar`; `--randomized-delay`;
  `--no-redact` for harvest only). Scheduled runs are local and never publish.
  `--dry-run` prints the units. `uninstall` removes only the units peasant
  wrote. Redact runs as `ExecStopPost=`, so it runs after a failed harvest too.

### Changed
- **Exit code:** `peasant harvest --json` now exits 1 when a session fails,
  as the human output already did. Stdout is still one JSON document
  (`summary.Errors` counts the failures) and stderr gets
  `Error: N session(s) failed`. Scripts that treated exit 0 as "JSON was
  printed" should read `summary.Errors` or accept exit 1.
- Strike sessions holding lifecycle, control or metadata events
  (permissions, questions, child and team events, phases, verification,
  scheduling, retries, engine errors, selections and the `session.header`
  line) now capture complete instead of partial with retained unknown
  evidence. Teammate messages and steer guidance appear as user turns.
  A child Strike session links to its parent from the parent's `child.*`
  events when its sidecar names no parent, `leadSessionId` becomes the
  root session, `forkedFrom` becomes a `context_from` relationship, and
  prompt-cache read and write token counts are recorded. Existing Strike
  sessions re-extract and re-index on the next harvest.
- `sessions list` shows main sessions only by default, so a script that counts
  its rows now sees fewer. `--include-subagents` lists every session, and
  `--session <id>` still finds a subagent session. Each `--json` row now states
  `parentSessionId`, `parentUnresolved` and `rootSessionId`.
- `export sessions` exits 1 when it refuses any session, not only when it refuses all of them. The sessions it could export stay written. Its summary line counts refusals by reason, and `--json` carries the same counts in `refused` and `refusal_reasons`.
- The local web commands accept decimal TCP ports from 1 to 65535 and reject
  invalid values before starting a server. Base-prefixed values such as `0x50`
  are refused; `080` means port 80.
- `peasant harvest --json`: `Summary.Unchanged` no longer counts sessions
  the saved selection leaves out. They are counted in a new
  `Summary.ExcludedBySelection` key, and each such session in `Sessions`
  carries a new `excludedBySelection: true` key; its `status` stays
  `"unchanged"`, so readers of `status` see no change. Scripts that add up
  `Unchanged` to get the total must add `ExcludedBySelection`. The text
  summary and kickstart's completion screen show "N excluded by
  selection". The local web API's sync status is unchanged: its
  `unchanged` count still includes excluded sessions.
- `harvest --since`, `sessions list --since/--until` and `prune --before/--after`
  now share positive unsigned Go durations (such as `30m` and `1h30m`), integer
  calendar units `d`, `w`, `mo`, `y`, and `YYYY-MM-DD`/RFC3339 dates. Harvest
  formerly interpreted `m` as months; use `mo` for months. `prune` accepts
  relative values and `harvest --since` accepts dates for the first time.
  For `sessions list --until`, a date includes the whole UTC day, while an
  RFC3339 timestamp is the exact exclusive cutoff; timestamps previously had
  24 hours incorrectly added.

### Fixed
- Only one writing harvest runs at a time per data directory. Two harvests
  started together on one data dir used to race each other's index
  replacement. Now `peasant harvest`, `harvest logs`, `harvest index` and
  kickstart's import take a lock file (`harvest.lock` in the data
  directory). A second one waits for the first to finish: the CLI logs
  "another harvest is running on this data dir; waiting for it to finish",
  kickstart shows the same reason on its progress screen, and Ctrl+C stops
  the wait. The web server does not wait: after one 250ms attempt, its
  ingest and re-index routes refuse with "another harvest is running"
  (HTTP 409 `ingest_running` for re-indexing one session). A dry run takes
  no lock. Other commands that write the data directory, such as `prune`,
  `redact` and `kickstart --reset`, do not take this lock; do not run them
  during a harvest.
- A Claude subagent left out because another session's subagent has the same
  agent id now raises a `claude_agent_id_collision` warning naming both, in the
  summary and in `discoveryDiagnostics`. The subagent is still not stored.
- Claude discovery skips harness-injected `isMeta` notices when choosing session titles. Existing cached transcripts are read again once to refresh their titles.
- `harvest verify` checks every table of the current schema instead of a fixed
  list of 35, prints the expected and found schema versions, and `--content`
  fails on a missing table. A database that passed before can now fail.
- `harvest verify --content` now fails on content whose `sessions` row is gone
  and on saved transcripts that are deleted, truncated or no longer match the
  database, and it names each session with the command that repairs it.
- Two Claude or Codex source files that claim one session id now fail that
  session with a reason naming both files, instead of storing a row mixed from
  both while reporting 0 errors. Neither file is ingested until one is moved
  aside; a copy stored earlier stays as it was. `harvest` and `harvest
  --dry-run` count one error and exit 1, and a run scoped to another session
  is not affected.
- Claude Code main sessions keep their harness version when the transcript starts with a record that has no version.
- Claude Code entries stored as managed generations keep `rawByteLength`, and thinking blocks keep their thinking flag. The next harvest refreshes existing sessions; a session that is already published needs `peasant village push --force` to send the new values.
- A harvest now applies an adapter revision bump to a session whose stored row already has an older revision. Before, the refresh was skipped and the session stayed stale.
- A session `export sessions` or publication refuses now states the reason stored for its capture and the one command that repairs it, `peasant harvest index --session <id>`, or says that this build cannot lift the refusal. Damaged content names `peasant harvest index --force`, the only run that replaces it.
- `harvest --since` reports the stored sessions outside its window that still need index maintenance, which it used to skip without saying so. Run `peasant harvest index` to process them; this is what repairs sessions an older build stored as bounded previews.
- A stale session the index stage repairs is no longer reported, in the same run, as a capture that stays incomplete.
- `--data-dir` now keeps default transcript copies beside its database under
  `<data-dir>/peasant/peasant-sync`, including web publication and reindexing.
  A configured custom output path is preserved. Existing copies are not moved;
  installations that previously used `--data-dir` can run `harvest --force`
  with that same data directory once to recreate them in the corrected location.
- `peasant redact` now reads and redacts the transcript copies in
  `output.basePath` when the config sets one. Before, it reported those
  sessions "not ingested" and left the copies as recorded. Redact now writes
  the redacted transcript and metadata by rename, so an interrupted run never
  leaves a truncated file.

## [0.13.5] - 2026-10-29

### Fixed
- Transcript search highlights matches and reveals results inside nested output.
- Mermaid diagrams accept safe line breaks, and tool disclosures start their
  transitions from the beginning.
- Fixed-width readers adapt to the space available beside the sidebars.

## [0.13.4] - 2026-10-28

### Changed
- The transcript uses the shared bounded layout and identifies recorded pull
  requests as unverified evidence. Their source opens the recorded command and
  result without making a GitHub request or changing access.

## [0.13.3] - 2026-10-28

### Changed
- The local transcript moves to Fairtrade 0.0.48. Model actions appear once per
  user turn after the first prose, with the action list open and each output
  closed. Compact mode collapses the lists. Thinking has its own boxed output,
  and Bash input keeps one prompt without a repeated icon.

### Fixed
- Turn selection follows clicks and rapid keyboard navigation, the reading
  width stays where it was set, and the outline follows the reading position.
  System turns can be hidden with the filters. Action disclosures and sidebars
  retain their contents while closing, and the condensed header exchanges
  space with the timeline without a jump, respecting reduced motion.

## [0.13.2] - 2026-10-27

### Changed
- The local transcript moves to Fairtrade 0.0.47. A turn's work is its own row
  after the prose, opened from its summary line, and the tool and thinking
  lines are inline detail rather than a footer on the turn. The timeline reads
  amber for agent turns again, the reader centres in the space it has, and the
  publish action reads `publish` in every state.

### Fixed
- Zen takes the app's own sidebar with it. The transcript fills the window
  while zen is on, and the sidebar's collapse state is untouched, so leaving
  zen restores exactly what the reader had.

## [0.13.1] - 2026-10-26

### Changed
- The local transcript reads as a ledger on Fairtrade 0.0.46: each turn leads
  with its role, number, time and copy link, its tool calls gather into one work
  panel, and a system notice is one compact row. The session views and the
  search trigger sit in a bottom bar under the body, the shortcut hint and the
  position counter stay available there, and the reader can set the reading
  width, enter zen, and copy a turn's anchor from the head. Provider identity
  stays on the header's meta row.

## [0.13.0] - 2026-10-26

### Added
- The session read carries the commits a session produced and the pull
  requests its `gh pr create` calls detected, so the local web shows both
  under a session instead of leaving them to the git history alone. A pulled
  request is bound to the evidence that named it, an unknown-time commit stays
  unattributed, and the session read advances to schema 0.34.1.
- The local reads expose a recorded Claude teammate identity and its lineage.
  A session qualifies only when a stored Claude Code child and its stored
  parent both name the same team and agent, and the parent's recorded spawns
  name that pair; the relation is read from the existing evidence cache with
  no schema change, and the durable detail payload never carries it.
- A native OpenCode fork is recorded as a `context_from` relationship. The
  child already materialises the parent prefix, so the relation carries the
  native evidence and an anchor rather than a copied prefix, and the snapshot
  digest binds the pointer and the boundary.
- The command pull-request detector unwraps shell wrappers around
  `gh pr create`, so a request created through a wrapper script is detected and
  its branches have pinned handling.

### Changed
- The local web moves to Fairtrade 0.0.46 and the ledger reading surface: a
  turn reads as a role-led line, its tool calls group into one work panel, a
  system notice is one compact row, and the session views sit in a bottom bar
  with the reading-width control, zen, and the shared work grid.
- Pulling asks peasant online for pull contract 0.3.0. Each pull read (the
  list, a transcript's metadata, its annotations and its content) sends the
  `Peasant-Pull-Contract` header, so a peasant online that serves 0.2.0 by
  default serves this CLI the 0.3.0 envelope, where each person is shown as you
  may see them. The response names the envelope it carries in the same header
  and is read as exactly that envelope; any 0.3.x patch is read as 0.3.0. A
  peasant online that predates the header is read as before.
- When peasant online no longer serves the pull contract this CLI reads, it
  answers 406 and the pull stops with the "pull-contract incompatible" error,
  which says to upgrade the CLI. The same error stops a pull when peasant
  online serves an envelope this CLI does not read.

### Fixed
- A Claude Code VS Code prompt stays one user turn. The extension writes
  injected editor context and the typed prompt as two text blocks, and the
  decomposition turned the prompt into a subagent turn while repeating the
  context; a user record written as a content-block array now stores its whole
  text on the one depth-0 carrier, and empty system control turns with a source
  reference no longer render as empty headers.
- A one-session re-index that leaves the stored evidence refused says so. The
  response used to report done while the same stored copy stayed in place, so
  the publish popup offered the same repair again; it now names the step that
  is actually left.
- An intact pair whose source refuses is settled once instead of repeating on
  every ingest, and an unrepairable stored pair is settled rather than retried.

## [0.12.0] - 2026-10-24

### Changed
- Pulling reads pull contract 0.3.0, where peasant online shows each
  transcript owner and annotation author as you may see them: their public
  profile, or `anon` when they are not discoverable to you. Lists, tables and
  the `context` header print `anon` for such a person, `--user` never matches
  one, and the pull manifest and local index store none of their identity,
  nor the project name or repository targets beside an anonymous owner. A
  transcript pulled before its owner or an annotation author became anonymous
  to you, or before its owner was renamed, is re-pulled in full on the next
  pull, so the stored copy drops the identity too.
- **JSON output:** `village transcripts list --json` (remote) prints each
  `owner` as an object, `{"kind":"profile","id","username","display_name",
  "avatar_url"}` or `{"kind":"anonymous"}`; the `ownerUserId` and
  `ownerUsername` fields are gone. `list --local --json` keeps `owner`, and
  `context --json` keeps `ownerUsername`, as the stored username, or `null`
  for an anonymous owner.
- This CLI pulls from peasant online on pull contract 0.2.0 or 0.3.0: it
  accepts the envelope peasant online serves when that version is one it
  reads, decodes exactly that envelope, and records it in the pull manifest.
  Older CLIs read only 0.2.0, so once peasant online moves to 0.3.0 they stop
  pulling with the "pull-contract incompatible" error and must upgrade.
  Publishing and every other command keep working on older CLIs.

## [0.11.1] - 2026-10-23

### Changed
- The local web finishes its redesign on Fairtrade 0.0.40. The sidebar puts
  search, the docs, community (soon) and the collectives link that opens online
  on top, the app's pages under them, and the account, a settings gear and the
  theme toggle in its footer, at the same width as online. Online leaves the
  section nav and the app switcher; the online page stays at `/village`,
  reached by its address like analytics, changes and the code map.
- Every local page sits in one page frame with one title size. Settings carry
  one "settings" title above their section bar, and each section's name heads
  its column. Nothing on the map, its rail or the project lists is smaller than
  14px, and every control is 44px tall on a touch screen.
- How-to lives in the docs: each task links to its docs section instead of
  being taught in the app, and pages and settings drop their explainer
  sentences and provenance chips.
- Plainer copy: the link to the hosted app reads "dashboard", the account row
  reads "signed in to peasant online with github" and names the server only
  when it is not the default one, the CLI and terminal UI call the hosted app
  "peasant online", and a publication reads "published to N collectives",
  "needs update" or "published".
- The publish popup re-indexes a session whose local index is stale, only when
  asked and only that session, names each check step, and says in one line
  what stopped a re-index, with the reason behind details.
- Re-pin Fairtrade to 0.0.40.

### Fixed
- A project link that cannot be opened shows a designed "project not found" or
  "couldn't open" page instead of the failed request, and `/review` lists the
  projects instead of one line of text.
- A recorded session with no indexed turns says so and offers a re-index, and
  the page reads a session again after a re-index instead of keeping an empty
  transcript.
- A session's local detail carries its stored token and duration totals, so
  the transcript header no longer shows "0 tokens".
- Session titles on Home, in the session heading and in the map rail drop
  Cursor's `<user_query>` wrapper, and the transcript shows Cursor prompts
  without it.
- Home's filters name projects by their short name, its status cell sits on
  the row's baseline, and an empty analytics page shows the nothing-recorded
  state instead of empty charts.
- One Claude Code record with an unreadable payload (a lone surrogate escape,
  a duplicate key or invalid UTF-8) no longer fails the share scan, export and
  publication of the whole session: the payload is kept only when the strict
  evidence reader accepts it. Claude Code sessions re-index once, on the first
  harvest after upgrading.
- A Cursor session whose project path has a component starting with "-" is
  filed under its own project, not a parent folder.

## [0.11.0] - 2026-10-23

### Added
- Scoped collective observations: `peasant village collectives fetch`, `list`,
  `track` and `untrack`, and `peasant village contributions list`, record the
  metadata of the collectives a signed-in account can see and dated evidence of
  its contributions, guarded against a credential change mid-command. The local
  web shows the saved observations offline on its online page (`/village`)
  (#637).

### Changed
- The local web is redesigned on Fairtrade 0.0.32. Fairtrade's sidebar replaces
  the one-row header: the registry's sections, a collectives link that opens
  online, search (still on ⌘K), the theme toggle, an app switcher that opens
  online and the docs and, when signed in, the account; on a phone it is a top
  bar with a drawer. Home is a session table with search, a filters menu (status
  and project) and a browse-by menu that keeps the project, helper-thread and
  every-session views. Settings open one section at a time (account, automatic
  publishing, redaction, projects, sources, advanced), and redaction leads with
  the four categories and the label each one prints. Pages and settings sections
  ease into view, and nothing moves for a reader who asks for reduced motion.
- The local web calls the hosted app "peasant online" (or "online") in its own
  copy, and the publish wizard says "publish" where it said "contribute" and
  "submit". CLI commands, routes and API paths keep their names.
- The offline notice sits at the top of the page column, pinned there on a
  roomy screen, and the page keeps the reader's place when it appears.
- Home loads its sessions through shared forward pages.
- Re-pin Fairtrade to 0.0.32.

### Fixed
- Home stays available when a recorded project directory is not a Git
  checkout (#640).

## [0.10.0] - 2026-10-16

### Added
- `peasant migrate` converts file-backed sessions to the harmonized content
  model in place, with a dry-run, resumable batches, and per-session verification
  before old data is removed. `peasant harvest verify --content` checks content
  and search integrity; `--repair` marks damaged content for repair (#586).
- Village transcript listing and bulk pull accept repeatable `--collective`
  selections, page through the union, and de-duplicate transcripts. Bulk pull
  shows live progress and supports cancellation while retaining completed pulls.
  `--user <username>` filters listing and bulk pull by contributor, including
  offline `list --local --user` over stored owner names (#631).
- Session thinking level and its changes are captured from Claude Code, Codex,
  OpenCode, and Pi evidence and carried through storage, session detail, export,
  and publication (#620).
- Harvest audits retain best-effort per-session outcomes and validated reason
  codes for the latest 100 runs, without copying transcript content, raw error
  messages, or filesystem locations. `docs/harvest-audit.md` explains their
  limits and read-only inspection; a harvest-audit skill documents the workflow
  (#601, #607, #610).

### Changed
- The harmonized content model gives each content string one storage home,
  unifies search, and bounds write batches by bytes and session count through
  `write.*` configuration. Session detail, publication transcript, and
  authoritative publication metadata documents share a 128 MiB limit; retained
  unknown payloads keep their separate 8 MiB limit (#586).
- Managed generations use one builder contract, including Claude Code format 2.
  A newer capture with unaccounted missing content is kept beside the last-good
  full copy: previews show the newer partial attempt, while normal full export
  and publication refuse rather than silently sending the older copy. Explicit
  `peasant export sessions --last-good` and hand-run
  `peasant village push --last-good` remain available; automatic publishing never
  substitutes the last-good copy (#627).
- The first harvest after the indexer and origin-rule updates may take longer
  while affected sessions are refreshed (#604, #620, #627).
- Re-pin Fairtrade to 0.0.29 and the browser Schema package to 0.29.1, using
  canonical typed redaction category bindings in both publication review paths.

### Fixed
- Home preserves parent relationships and groups subagents. Expanded children
  now occupy their own rows with their own project, turns, duration, time, and
  publication state (#619).
- Command-palette session-ID and project-hash matches display session/project
  identities instead of empty snippet rows (#544).
- Claude fork, agent-file, and continuation transcripts are accepted on verified
  structural ownership evidence; corrupt cached identities are re-mined rather
  than trusted (#604, #608, #609).
- Harvest recovers inherited-pair Codex results, retains native Codex delivery
  records, accepts successful Cursor turn endings, and preserves OpenCode's
  last-good authority during incomplete refreshes (#591, #595).
- Unavailable native sources no longer repeat repair warnings on every run;
  locator failures do not incorrectly mark a source unavailable (#600, #606).
- The retained kickstart publication path opens managed-session readers using
  the configured output location, so consented publication can read imported
  managed sessions without changing onboarding defaults.
- Invalid redaction review data blocks continuation and publication, while
  prerequisite recovery stays separate from publication retries (#634).
- Home keeps its existing search and load-more controls, with all supplied
  parent and child rows visible without an extra table pager or height cap.

### Documentation
- The experimental feature register clarifies that file familiarity /
  understanding coverage is incomplete, not a shipped end-to-end app feature;
  completion and an opt-in flag remain deferred (#630).

## [0.9.0] - 2026-10-07

### Added
- Native **Windows amd64** support: Peasant builds, passes CI, discovers and ingests
  Claude Code desktop sessions, serves the dashboard, and self-upgrades on Windows.
  Each release publishes a `peasant_<version>_windows_amd64.zip` (carrying
  `peasant.exe`, `LICENSE`, `README.md`, and `THIRD_PARTY_NOTICES`) and the bare
  `peasant_<version>_windows_amd64.exe` that `peasant upgrade` replaces in place;
  Windows arm64 is not published. Linux and macOS behavior is unchanged. The install
  guide is `docs/install/windows.md`; the maintainer guide is `docs/cross-platform.md`
  (#480, #563).
- `peasant reclaim`: a maintenance command that deletes superseded managed
  generations. It offers a dry-run that lists the sessions, generations, rows, and
  bytes it would reclaim and a resumable `--limit` batch mode; the destructive path
  requires consent or `--confirm` and prints the offline `VACUUM` step (#559).

### Performance
- The durable full-content writer prepares its manifest and chunk inserts once per
  transaction and re-binds them per row instead of preparing a statement for every
  row. A large full-content write dropped 24–28% in time and about half its
  allocations (#556).
- The managed-generation install prepares its per-row inserts once per install and
  re-binds them per row. A fresh-session install dropped 12–14% in time and about 38%
  of its allocations (#558).

### Fixed
- Publication repair selects only recoverable captures, and the pair-repair pass now
  owns pair-damaged maintenance candidates, settling missing-pair churn (#557).
- The IPv6-loopback refusal test verifies its bind-exclusivity premise and retries the
  rebind, so a parallel test that grabs the same port number no longer fails it
  spuriously while a genuinely leaked listener still does (#561).

### CI
- The local↔CI podman parity floor moved to 5.8.x, tracking the runner image.

## [0.8.2] - 2026-10-04

### Changed
- Managed-generation staging writes content blobs without a per-file sync and
  verifies every blob when a binding re-reads it, while the manifest and the
  directory stay durable. Staging a 1000-blob generation dropped from 1.40 s to
  0.067 s at 16 writers (19.09 s to 0.078 s at one writer), and a blob torn by
  a power loss refuses recovery instead of activating unservable content (#554).

### Fixed
- `peasant harvest index --dry-run` resolves the same managed-generation
  harness targets a real run uses. On a store upgraded to managed generations
  the forecast previously reported the retained baseline, planned a different
  set of sessions than the real run, and emitted false "stored producer
  revision is newer than this indexer's revision" refusals (#551).
- The stale-index pass at the end of a harvest reports the stored sessions the
  run's session selection left at an older index, or with an unfinished repair,
  with the remedy. A selected-mode kickstart run previously left thousands of
  stored sessions behind while the report showed only an "unchanged" total
  (#552).
- Publication readiness compares a stored capture's metadata schema version
  against the declared refresh-free set instead of exact equality, so a schema
  bump that adds no required field no longer marks every bound capture as
  needing a re-ingest. An ordinary harvest previously re-extracted and
  re-indexed thousands of unchanged sessions after the 10→11 bump (#555).

## [0.8.1] - 2026-10-04

### Changed
- Managed-generation staging and commits: candidates prepare their content
  files in parallel with bounded blob writers, each candidate commits through
  the serialized writer lane as its own staging completes, and the INDEX
  progress advances per committed session instead of per batch. A large
  OpenCode re-index no longer stalls behind one session's file writes (#546).
- FILTER maintenance passes run their per-session work through the bounded
  worker pool, read session locations in one bulk query per pass, and no longer
  rescan the whole output tree when the database already records a location.
  The stale-adapter and pair-repair inventories no longer take minutes on a
  large store (#547).

### Fixed
- OpenCode sessions refused with "transcript checksum does not match committed
  metadata": the staging arena released byte spans out of allocation order, so
  a later batch could recycle bytes a parser was still reading. Arena releases
  now advance the tail only over the contiguous released prefix (#548).
- Codex subagent sessions refused with "captured metadata is not
  self-consistent with the captured identity": a subagent rollout embeds the
  parent thread's envelope in a later `session_meta` record, and the parser
  re-checked every record. The first decodable metadata envelope now owns
  identity and context (#549).

## [0.8.0] - 2026-10-03

### Added
- Publishing from the transcript page: a publish bar and one popup replace the
  trip through the multi-session wizard. The popup mounts every state (not
  published, publishing, up to date, new turns, auto-publish on, outside the
  saved lists, connect, waiting, scanning, scan failed, not in a collective,
  stopped, waits for approval), counts new turns from the stored `publishedAt`,
  keeps the redaction scan cache across navigation, and opens from
  `/share?sessionId=<id>` on that transcript (#498, #536).
- Collective targets in the local API: list collectives and their linked
  repositories, add and remove shares, and serve publication state from the
  stored receipt with `outsideSelection` for sessions the saved selection
  leaves out. `/sync/push` accepts typed `collectives {add, remove}` and reports
  one result per step. A collective publish opens private and sends no license;
  removing a collective revokes its access (#497, #521).
- Automatic publishing: `hooks.yaml` binds a folder glob or a git remote to
  collectives, and a managed hook applies the binding on push. `peasant village
  auto` adds a rule for the repository and installs the hook; a bound push
  publishes private and shares only with the rule's collectives; a transcript
  that is public on Village is not updated. Installs are explicit, refuse
  unrecorded repositories, and keep foreign hooks intact with their remedy
  (#503, #530).
- Kickstart's one auto-publish question: "publish automatically?" records
  `push.autoPublishIntent` (with `push.sharePreference: share-later`), installs
  nothing, and lets the first publish popup offer automatic setup later (#9,
  #539).
- The local settings API: `GET /settings` returns every yaml-backed key with
  per-key metadata (`inPeasantConfig` derived from the terminal editor's
  registry); `PATCH /settings` accepts one key, validates the whole
  configuration, saves atomically, and applies the change live. Credentials are
  never returned (#501, #532).
- The local settings page: grouped rows with pending and settled feedback, a
  failed write restored with the API reason, the "not in peasant config" tag,
  explicit hook installation with per-repository disclosure, and rule editing
  that keeps every event (#502, #538).
- Home as a sessions-first page: a stats strip computed from the existing
  topics, search with turn-level matches, and one session list with a
  publish-state column, the all / not published / published / auto filters, a
  load-more control, and a link from every row into its project's review view.
  Selection notices and recovery are retained (#500, #537).
- A quiet local shell: a one-row header (`peasant`, search, settings, theme),
  fairtrade's offline notice with the start command and retry when the local
  server stops, route-only sections reachable by URL, and the tour unmounted
  (#499, #523).
- `peasant open` records one session and opens its transcript in the local web
  (#509).
- C4 architecture diagrams and call sequences in the documentation (#475), and
  the home-first local section registry documented (#511).

### Changed
- A web update keeps the audience of a published transcript: a collective-only
  transcript stays collective-only (#510).
- The local dashboard is served on loopback only and refuses requests that do
  not come from it (#508).
- Test-gate and CI performance work: a two-pass race-on budget gate, waits on
  signals and deadlines instead of fixed sleeps, a golden-template cache and
  store-open seam, the arm64 subset lane on releases only, and the GitHub Go
  cache skipped on the self-hosted pool (#522, #528, #534, #535).

### Fixed
- SQLite callback ownership is preserved across connection reuse (#541).
- Claude Code workflow subagent transcripts are ingested (#529).
- The staging arena wrap gap is released with its copy (#527).
- Code-map search short-circuits on a raw session id or project hash (#476).

## [0.7.0] - 2026-09-27

### Added
- Unknown harness data is retained under a per-harness record-kind registry. A
  well-formed kind this build does not recognize resolves to redacted opaque
  retained evidence instead of being dropped; refused kinds are aggregated by
  harness and kind in the harvest text and JSON reports; a generated
  `docs/record-kinds.md` documents the registry, and the retained evidence is
  certified through export and publication exactly when a placeholder accounts
  for it (#412, #455).
- Native repair activation through the harvester registry: a harness whose
  effective target is a managed generation is built, staged, and activated
  through the store instead of replacing bare entries, so repaired sessions keep
  their captured content and prior evidence; a store that cannot persist a
  managed generation keeps the retained baseline (#426).
- The generation activation records the publication-capture agreement in the
  same transaction as the managed-generation install, so a session repaired from
  a stale index is publishable immediately. An uncertifiable provenance kind
  records nothing and leaves stored provenance unchanged; an unchanged capture
  never moves; a changed capture advances its revision once; a disagreement
  refuses the activation (#429).
- Published payloads carry durable session provenance — relationships and their
  public anchors, the root session, the purpose, the input-submission count
  (including a measured zero), and retained earlier history — through the
  snapshot-first publish path, with the consent overlay and the metadata mirrors
  the receiver requires (#428).
- Mounted session navigation on the new detail surface: a stored context link
  opens the exact stored target, current-parent links navigate, and the retained
  earlier-history disclosure restores on Back, reload, and copied links without
  moving the stream position (#432).
- Grouped local browse and share: grouped local session lists on the home
  picker, grouped search and share flows, and a share chooser that selects
  explicit helper members (#426).
- `peasant push` scans payloads offline and negotiates receiver capabilities
  freshly before publishing (#426), and matches the prompt-request hint against
  either the base or the fork remote a request names (#461).
- The web app includes an inspect and feedback tool, development-gated and
  app-local (#422).
- `peasant -v` and `peasant --version` print the same version line as
  `peasant version` (#285, #442).

### Changed
- The durable session detail no longer carries the read-only navigation field;
  the viewer receives it as an adapter option, so sessions with relationships
  cook correctly (#432).
- The projects home no longer embeds the change graph (#425).
- The `changes` visual regression baselines were re-blessed (#427).

### Fixed
- A stored session origin is read past leading harness scaffolding, so a
  repaired-session origin is not misread from an unrecognized record (#452).
- Repair eligibility survives an interrupted pair install, so a session
  interrupted mid-repair is retried instead of being left settled incorrectly
  (#454).
- Session summaries and child-reference start times are emitted as UTC
  instants, so the grouped and flat session lists and the sync chooser decode
  against the Z-only wire contract on non-UTC hosts (#460).
- Review and upload read the committed publication inputs rather than a
  re-derived snapshot, so a published payload matches what was committed (#456).
- Published payloads derive the metadata publication mirrors — the
  input-submission count and the graph identity (root session, purpose,
  relationships) — from the same active generation snapshot as the durable
  detail; previously the metadata part could omit or diverge from those values,
  so a receiver could refuse an otherwise valid publish with a mirror
  disagreement (#433).
- Pi publications keep their recorded duration when publishing through the
  snapshot path; previously the duration was emitted as zero (#428).
- The generated Homebrew cask carries the frozen string literal comment, so the
  cask passes `brew style` (#477).

### Performance
- `peasant push` shares one lookup client and resolves the pushed repository
  once per run instead of twice (#453).

### CI
- CI calls the shared runner router, pulls the e2e images and the
  release-validate matrix from the project mirrors and publisher registries, and
  runs the Go suite on the self-hosted pool with a dedicated arm64 lane
  (#441, #445, #451, #474).
- The harvester version guard is routed to the runner pool, and the post-merge
  `make check` is skipped only with proven pull-request evidence (#473, #440).
- Release tooling: the release-PR gate re-runs only with a clear delta and
  passing evidence (#419); partial re-runs of a failed release are documented
  (#416); the release gate no longer runs the race detector (#414).
- The full-stack e2e harness runs RustFS as its S3-compatible object store in
  place of MinIO, whose official images were withdrawn from Docker Hub and Quay
  (#485).

### Dependencies
- Contract pins: schema `v0.24.0`, redact `v0.1.6`, fairtrade `0.0.20`. The
  full-stack e2e gate provisions the matching Village revision, so the release
  gate exercises provenance publication against a receiver that advertises the
  session-graph capability.

## [0.7.0-rc1] - 2026-09-16

### Added
- Native repair activation through the harvester registry: a harness whose
  effective target is a managed generation is built, staged, and activated
  through the store instead of replacing bare entries, so repaired sessions keep
  their captured content and prior evidence; a store that cannot persist a
  managed generation keeps the retained baseline (#426).
- The generation activation records the publication-capture agreement in the
  same transaction as the managed-generation install, so a session repaired from
  a stale index is publishable immediately. An uncertifiable provenance kind
  records nothing and leaves stored provenance unchanged; an unchanged capture
  never moves; a changed capture advances its revision once; a disagreement
  refuses the activation (#429).
- Published payloads carry durable session provenance — relationships and their
  public anchors, the root session, the purpose, the input-submission count
  (including a measured zero), and retained earlier history — through the
  snapshot-first publish path, with the consent overlay and the metadata mirrors
  the receiver requires (#428).
- Mounted session navigation on the new detail surface: a stored context link
  opens the exact stored target, current-parent links navigate, and the retained
  earlier-history disclosure restores on Back, reload, and copied links without
  moving the stream position (#432).
- Grouped local browse and share: grouped local session lists on the home
  picker, grouped search and share flows, and a share chooser that selects
  explicit helper members (#426).
- `peasant push` scans payloads offline and negotiates receiver capabilities
  freshly before publishing (#426).
- The web app includes an inspect and feedback tool, development-gated and
  app-local (#422).

### Changed
- The durable session detail no longer carries the read-only navigation field;
  the viewer receives it as an adapter option, so sessions with relationships
  cook correctly (#432).
- The projects home no longer embeds the change graph (#425).
- Release tooling: the release-PR gate re-runs only with a clear delta and
  passing evidence (#419); partial re-runs of a failed release are documented
  (#416); the release gate no longer runs the race detector (#414); x86_64 and
  architecture-neutral CI jobs run on the self-hosted runner pool (#424).
- The `changes` visual regression baselines were re-blessed (#427).
- The schema contract module is re-pinned to v0.22.0 and the full-stack e2e gate
  provisions the matching Village revision, so the release gate exercises
  provenance publication against a receiver that advertises the session-graph
  capability.

### Fixed
- Published payloads derive the metadata publication mirrors — the
  input-submission count and the graph identity (root session, purpose,
  relationships) — from the same active generation snapshot as the durable
  detail; previously the metadata part could omit or diverge from those values,
  so a receiver could refuse an otherwise valid publish with a mirror
  disagreement (#433).
- Pi publications keep their recorded duration when publishing through the
  snapshot path; previously the duration was emitted as zero (#428).

## [0.6.0] - 2026-09-14

### Added
- `peasant sessions list` accepts `--session <id>`, and its JSON output carries
  `projectHash`, so harness integrations such as the `/peasant` Claude Code
  plugin can record the current session and open its transcript deep link
  (#345).
- Pi Coding Agent sessions are discovered, indexed, redacted, exported, and
  published through the existing harvest and push paths (#329).
- Kickstart local import animates a progress bar for every stage, shows live
  per-stage timings and estimates, and quits on `q` or Ctrl+C (#303).
- `peasant village push` offers opt-in stage profiling and redaction metrics
  through `--profile-output` and `--profile-trace` (#315).
- Harvest reports measured index coverage, including sessions that indexed
  nothing and sessions that failed but kept prior entries, in the summary and
  JSON output (#394).
- Claude Code control records such as attachments, compaction boundaries,
  permission-mode changes, agent settings, PR links, cost snapshots, and titles
  are represented with their payloads instead of refused, so those sessions
  certify for export and publication (#411).
- Codex sessions keep their native content provenance and session hierarchy:
  block origin, actor, and ownership come from native evidence, and root,
  parent, and helper relationships are preserved instead of inferred from
  wrapper text (#401).
- Skill and slash-command invocations recorded at ingest are emitted on the
  wire as the turn's `Command` in session detail, export, and push (#362).

### Changed
- Each harness carries its own adapter, indexer, and index-format version, so
  a change to one harness re-indexes only that harness. Claude Code sessions
  re-index once after this upgrade (#343, #411).
- SQLite is the source of truth for saved sessions and publication metadata.
  Complete recorded text, tool inputs and outputs, and structured metadata
  persist in the database, and push, dry-run, wizard previews, and Share no
  longer need generated `metadata.json` files (#337, #338, #343).
- Active sessions are ingested by default, and repeated runs compare captured
  source evidence so unchanged sessions are skipped (#331).
- Explicit republication of a changed session updates the same Village
  transcript through its receipt without `--force` (#331).
- Publication eligibility validation is explicit at each consumer: the push
  pipeline, the wizard preview, and the Share redaction scan (#344).
- Transcript records up to 256 MiB are read whole; larger records are omitted
  with a diagnostic and a stored placeholder, and served detail stays under the
  contract cap (#343).

### Fixed
- Historical commit admission is preserved: the ingest-time branch
  reachability filter was reverted so a rewritten branch does not discard
  still-discoverable commits before ledger insertion (#334).
- OpenCode v2 and mixed v1/v2 stores ingest again, with native message
  decoding and live-session discovery across both layouts (#310).
- Harvest cancellation stops in-flight ingest and diff work, and harvest and
  kickstart share one progress model (#316).
- Kickstart shows filesystem paths for remote-less projects, drops the empty
  branch level for branchless projects, and unblocks selection there. Branch
  re-selection no longer narrows an unrestricted harness (#378, #391).
- Forced rebuilds no longer refuse intact sessions on a false checksum
  mismatch; transcript and metadata are read as one validated pair (#395).
- `--dry-run` opens the analytics database read-only instead of loading the
  whole file into memory (#406).
- Sessions stored before publication captures existed, including every
  session a v0.5.0 database holds, are captured again by an ordinary `peasant
  ingest` and can publish. The harvest previously settled such a session from
  its retained transcript pair, which cannot bind a capture, so `push` kept
  asking for an ingest that changed nothing (#413).

### Database
- Store migrations V50 through V61: captured-source fingerprints and
  source-proven capture provenance (V50, V51; #331, #337), durable prose
  separated from bounded previews (V52; #338), Pi harness admission (V53;
  #329), index representation, adapter output, input proofs, annotation
  retirement, and the closed `capture_format` column (V54 through V59; #343),
  and the managed-generation catalog with reverse logical-target indexes (V60,
  V61; #401).

### Build
- Release archives, `.deb`, `.rpm`, and the AUR PKGBUILD ship
  `THIRD_PARTY_NOTICES`, and CI guards dependency licenses (#366).
- Final releases publish the Homebrew cask to `peasant-labs/homebrew-tap`,
  verified by a macOS cask smoke job (#354).
- The Homebrew cask clears the download quarantine attribute through
  Homebrew's declarative `postflight_steps` stanza, which current `brew style`
  requires in place of a `postflight` block (#413).

### Tests
- End-to-end runs reap orphaned test containers whose owner process has exited
  and enforce a local memory cap (#331, #347).
- The Pi round-trip e2e test compiles against the schema v0.20.0 entry-ref
  type (#413).

### CI
- The release e2e gates check out the Village peer at a revision that pins the
  same schema contract, v0.20.0 (#413).
- The full-stack e2e pulls MinIO from Quay by digest, since the Docker Hub
  image is no longer served (#413).

### Dependencies
- Contract pins: schema `v0.20.0` (Village API 0.18.0, Local API 0.13.0,
  Types 0.20.0), redact `v0.1.6`, fairtrade `0.0.19` (#329, #361, #392).

## [0.5.0] - 2026-09-01

### Added
- `peasant upgrade` installs newer release artifacts from GitHub, protects raw
  archive installs with an explicit confirmation step, and reports safe
  downgrade guidance (#17, #269, #270).

### Changed
- Push sends repository labels and git remotes by default while keeping project
  paths as a fallback, and the push wizard and kickstart privacy guide use the
  same user-facing consent language (#224).
- The web transcript viewer now uses the shared Fairtrade transcript graph and
  helper components (#228).

### Fixed
- Harvest progress, OpenCode injected-turn classification, Claude meta-turn
  handling, and discovery filtering now match the intended recorded-session
  model (#217, #231, #253, #284).

### Performance
- Harvest indexing, annotation skip checks, and annotation persistence avoid
  repeated transcript and store work on warm runs (#230, #250, #255, #256,
  #273).

### Database
- Store migrations V47 through V49 add warm-index state, annotation run state,
  and durable annotation target anchors (#250, #254).

### Build
- Web build and validation now use Node.js 26 with pnpm workspace catalog
  policy (#235).

### CI
- Release packaging validation now runs only through release flows, and final
  releases no longer require a same-version release candidate (#280, #289).

### Dependencies
- Contract pins: schema `v0.1.3` (Village API 0.14.0, Local API 0.9.0,
  Types 0.14.0), redact `v0.1.5`, fairtrade `0.0.18` (#290).

## [0.5.0-rc3] - 2026-09-01

### Build
- Web build and validation now use Node.js 26 with pnpm workspace catalog
  policy, keeping frontend dependency resolution aligned with the release
  environment (#235).

### CI
- Release automation can cut a final release without first requiring a
  same-version release candidate, while keeping the existing guard, e2e, and
  package-validation gates (#289).

### Dependencies
- Contract pins: schema `v0.1.3` (Village API 0.14.0, Local API 0.9.0,
  Types 0.14.0) (#290).

## [0.5.0-rc2] - 2026-08-31

### Added
- `peasant upgrade` installs newer release artifacts from GitHub, refuses to
  replace a raw archive install until the user confirms it, and compares
  source-build versions with ordered development stamps (#17, #270).

### Fixed
- Upgrade refuses targets older than the current binary and recommends the
  latest stable release when it needs to show a safe downgrade command (#269,
  #270).
- OpenCode background-task result messages whose parts are all synthetic now
  ingest as system entries. Mixed messages with user-authored text stay user
  entries (#253).
- `peasant harvest` now shows live DIFF and FILTER progress, renders the
  progress block through Bubble Tea without flicker or leaked terminal replies,
  and prints a quieter summary with explicit duration and no unchanged detail
  rows (#284).

### Performance
- Annotation run-state skip checks now read the entry hash, compute version,
  metrics, and run state through one store lookup (#256).
- Annotation persistence batches writes, prefetches active annotations for
  deduplication, and keeps SQLite work behind one writer while COMPUTE and
  ANNOTATE can start as INDEX sessions finish (#255, #273).

### Database
- Store migration V49 adds `annotation_target_anchors`, so repaired annotation
  targets stay durable and unresolved targets fail closed instead of pointing at
  the wrong transcript entry (#254).

### CI
- Release packaging validation now runs through release flows only, so ordinary
  pull requests do not start snapshot packaging jobs while release PRs and rc
  tags still validate packages (#280).

## [0.5.0-rc1] - 2026-08-29

### Changed
- Push now sends the repository label (`host:owner/repo`, derived from the
  recorded git remote) and the git remote URL by default; the project path is
  sent only as a fallback for a project with no recognizable remote, in its
  canonical `/<PATH>/<project>` form, and is never paired with a label on the
  same publish. The three `push.fields` keys that gate this (`gitRemote`,
  `projectPath`, `projectName`) are now tri-state: an absent key defaults on,
  and an explicit `true` or `false` is kept exactly as written. `gitBranch` and
  `hostSlug` remain plain booleans defaulting off. `project.hash` is unaffected
  and remains always sent. The push wizard's consent screen and the kickstart
  privacy guide share one sentence describing this (#224).
- The web transcript viewer imports the shared transcript graph and helper
  components from fairtrade 0.0.18, so Peasant no longer keeps a separate graph
  engine path for transcript rendering (#228).

### Fixed
- Claude Code user entries marked `isMeta` are now treated as harness-injected
  turns during ingest, so they do not become user-visible transcript prompts
  (#217).
- Discovery lists hide sessions that have metadata but are not indexed yet. A
  direct session link still opens after the session is indexed (#231).

### Performance
- `peasant harvest index --all` parses INDEX work in parallel, streams eligible
  sessions from `drainLoop` into INDEX workers, keeps SQLite writes serialized,
  and avoids the transient SQLite lock storm seen on large copied corpora (#230,
  #250).
- Warm harvest runs skip unchanged `session_entries` rewrites with
  `sessions.session_entries_hash`, skip unchanged classifier annotation work with
  `annotation_run_state`, and batch classifier annotation writes (#250).
- `--profile-index` reports INDEX queue shape, write causes, stage timings, and
  annotation detail, and `docs/benchmarks/harvest-optimizations.md` records the
  copied-corpus benchmark method and results (#250).

### Database
- Store migrations V47 (`sessions.session_entries_hash`) and V48
  (`annotation_run_state`) support warm INDEX and annotation skip state (#250).

### Dependencies
- Contract pins: schema `v0.1.2` (Local API 0.9.0, Types 0.13.0), redact
  `v0.1.5`, fairtrade `0.0.18`.

## [0.4.0] - 2026-08-26

### Added
- Peasant decides at import who drove each recorded session (`user`, `agent`,
  or `unknown`) from evidence in the transcript, stores the verdict, and
  declares it on the wire as `sessionOrigin`. Agent-driven sessions (workers,
  reviewers, teammates, subagents) are hidden from discovery lists and from the
  kickstart picker, where a visible parent shows its child-session count. A
  direct link to a hidden session still opens it; hiding is discovery scope,
  never access control (#194, closes #71).
- Teammate sessions are re-parented to the session that spawned them when the
  identity pairing is unique, so a parent push carries its whole tree (#194).
- `GET /api/v1/session-summaries?ids=` resolves session links without any
  discovery scope (#194).
- OpenCode ingestion selects one canonical projection per session when the same
  session exists as JSON, legacy SQLite, and current SQLite (current, then
  legacy, then JSON). Discovery unions all three, freshness reads only the
  selected projection, and parents are emitted before children (#157, closes
  #127, #128, #179).

### Changed
- Project labels use the full host form (`github.com:owner/repo` instead of
  `github:owner/repo`) and are rendered by the shared schema rule, so peasant
  and village show byte-identical labels. Self-hosted forges keep their
  hostname (#195).
- The transcript session header condenses to its breadcrumb and actions row
  while the trace is scrolled, and restores at the top (fairtrade 0.0.16;
  #177, #181).
- Contract pins: schema `v0.1.2` (Local API 0.9.0, Types 0.13.0), redact
  `v0.1.3`, fairtrade `0.0.16`.

### Fixed
- Annotation broadcasts are drained on server shutdown, and closing the store is
  idempotent and race-safe. A background broadcast can no longer dereference a
  closed pool (#180, closes #178).
- Session titles now skip five more harness-injected first turns: the Codex
  plugin catalog and review-action envelope, a Claude Code agent message, the
  "Another Claude session sent a message:" turn that delivers one, and the
  "[Request interrupted by user" turn. A recompute of stored titles picks the
  change up (redact v0.1.3).
- A session title is taken from the first user turn that holds real user prose.
  A leading harness-injected turn (a slash command wrapper, local command output,
  a system reminder, an environment context block, or a skill body) is skipped,
  and a turn whose markup cannot be cleaned safely is never shown raw. This
  applies to the published title, the local display title, and the session
  heading in the web viewer, which now shows a plain placeholder when a session
  has no title yet (#175).

### Database
- Store migrations V45 (the OpenCode event-sequence change cursor) and V46
  (`sessions.session_origin` with a closed CHECK set, plus the origin evidence
  cache). Existing sessions receive an origin verdict on the next import.

## [0.3.0] - 2026-08-21

### Added
- Kickstart previews any discovered session before it is imported. The preview
  reads the harness transcript in place and writes nothing to disk or to the
  store (#160).
- The step tab strip scrolls to keep the active tab visible and marks overflow on
  each clipped side (#161).
- Kickstart shows the village login URL in the connecting spinner and in the
  standalone login, so a user without a browser on the machine can open it
  elsewhere (#151).
- The push wizard shows each transcript as it will be published, redacted at
  the configured level, in the selection preview (#164).

### Changed
- The village push wizard is rebuilt on the TUI kit: kit confirm prompts that
  open on `no`, the kit tree and preview split for selection, a scrollable
  consent panel, and a receipt that states what is pushed and that nothing is
  removed from this machine (#164).
- Terminal layout is centralized in the TUI kit. Panels paint their background
  behind every cell, so surfaces no longer end in ragged lines (#161).
- The kickstart privacy step uses lowercase example headings, a split pane with
  the examples beside the control, and wrapped option descriptions (#145).
- The kickstart final review groups settings under headed sections and shows a
  continue cue (#150).
- The village connect and login prompt is a heading with bullets (#149).
- The shared redaction scope sentence reads "known patterns" in sentence case
  on every surface (#164).

### Deprecated
- `peasant tui` is deprecated. Use `peasant web` for the dashboard, sessions,
  and trends, and `peasant annotate` for annotations. The command still runs and
  prints a notice. It will be removed after one release carries the notice
  (#167).

### Fixed
- Redaction placeholders such as `<EMAIL>` stay visible in rendered transcript
  previews. Markdown read them as HTML tags and dropped them (#170).
- The kickstart source-preview goldens follow the scrolled tab strip (#168).

### Performance
- Claude discovery caches the teammate evidence it mines from each transcript,
  keyed on path, size, and modification time. A rescan over unchanged
  transcripts reads no transcript content (#159).

## [0.2.1] - 2026-08-19

- OpenCode SQLite ingestion: safe source probing, legacy and current SQLite
  sessions.
- Kickstart first-run UX: interruptible village login, clearer selection step,
  explicit keep-local publication preference with a no-publish guard.
- Web UI update.

See the [v0.2.1 release](https://github.com/peasant-labs/peasant/releases/tag/v0.2.1).

## [0.2.0] - 2026-08-14

Second public release. See the
[v0.2.0 release](https://github.com/peasant-labs/peasant/releases/tag/v0.2.0).

## [0.1.0] - 2026-08-04

Initial public release. See the
[v0.1.0 release](https://github.com/peasant-labs/peasant/releases/tag/v0.1.0).

[0.18.1]: https://github.com/peasant-labs/peasant/tree/v0.18.1
[0.18.0]: https://github.com/peasant-labs/peasant/tree/v0.18.0
[0.17.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.17.0
[0.16.2]: https://github.com/peasant-labs/peasant/releases/tag/v0.16.2
[0.16.1]: https://github.com/peasant-labs/peasant/releases/tag/v0.16.1
[0.16.0]: https://github.com/peasant-labs/peasant/tree/v0.16.0
[0.15.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.15.0
[0.14.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.14.0
[0.13.5]: https://github.com/peasant-labs/peasant/releases/tag/v0.13.5
[0.13.4]: https://github.com/peasant-labs/peasant/releases/tag/v0.13.4
[0.13.3]: https://github.com/peasant-labs/peasant/releases/tag/v0.13.3
[0.11.1]: https://github.com/peasant-labs/peasant/releases/tag/v0.11.1
[0.11.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.11.0
[0.10.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.10.0
[0.9.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.9.0
[0.8.2]: https://github.com/peasant-labs/peasant/releases/tag/v0.8.2
[0.8.1]: https://github.com/peasant-labs/peasant/releases/tag/v0.8.1
[0.8.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.8.0
[0.7.0-rc1]: https://github.com/peasant-labs/peasant/releases/tag/v0.7.0-rc1
[0.6.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.6.0
[0.5.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.5.0
[0.5.0-rc3]: https://github.com/peasant-labs/peasant/releases/tag/v0.5.0-rc3
[0.5.0-rc2]: https://github.com/peasant-labs/peasant/releases/tag/v0.5.0-rc2
[0.5.0-rc1]: https://github.com/peasant-labs/peasant/releases/tag/v0.5.0-rc1
[0.4.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.4.0
[0.3.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.3.0
[0.2.1]: https://github.com/peasant-labs/peasant/releases/tag/v0.2.1
[0.2.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.2.0
[0.1.0]: https://github.com/peasant-labs/peasant/releases/tag/v0.1.0
