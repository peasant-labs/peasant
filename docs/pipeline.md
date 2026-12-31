# Pipeline

## Summary

Peasant’s ingest pipeline discovers provider transcripts, normalizes metadata,
writes transcript artifacts into `peasant-sync/`, populates the SQLite analytics
store, indexes entries, computes metrics, and annotates sessions. The transcript
file on disk stays in the provider source format (`.jsonl` or `.json`); the
canonical display format is produced later from the DB-backed transcript model.

The pipeline uses a staging directory so each file lands atomically. It writes
into a temp tree first, then renames the files into the final session directory,
transcript first and metadata last, with no file sync and no lock.

## Architecture

### Ingest data flow

```mermaid
flowchart TD
  A[Provider transcript source] --> B[Discover sessions]
  B --> C[Diff against stored state and metadata fallback]
  C --> D[Filter active/unchanged sessions]
  D --> E[Read raw transcript bytes]
  E --> F[Keep transcript bytes as recorded, not redacted]
  F --> G[Write transcript into temp dir]
  G --> H[Copy debug artifacts into temp dir]
  H --> I[Compute content + metadata hashes]
  I --> J[Rename temp files into peasant-sync/{hostSlug}/{sessionId}/, transcript first, metadata last]
  J --> K[DB insert / upsert session state in one batched transaction: the durability point]
  K --> L[Upsert current commits + durable association ledger when observed]
  L --> N[Index transcript entries]
  N --> O[Compute metrics + insights]
  O --> P[Prepare and flush classifier annotations]
  P --> Q[Cleanup + report + audit]
```

### Publish boundary

```mermaid
flowchart LR
  subgraph Stage["Staging directory"]
    T1["{sessionId}--transcript.{jsonl|json}"]
    T2[debug/]
  end

  subgraph Final["Final session directory"]
    F1["{sessionId}--transcript.{jsonl|json}"]
    F2[debug/]
    F3["{sessionId}--metadata.json"]
  end

  T1 -->|recursive copy| F1
  T2 -->|recursive copy| F2
  Stage -->|renameDir: copy + remove| Final
```

### Transcript layers

```mermaid
flowchart TD
  A[Raw transcript file in peasant-sync/] --> B[Transcript indexer]
  B --> C[session_entries table]
  C --> D[EntriesToTurns]
  D --> E[SessionToDetail]
  E --> F[SessionDetailPayload]
```

### Pipeline stages

The ingest command reports a ten-stage progress pipeline:

1. **DISCOVER** - ask each enabled adapter to enumerate sessions.
2. **DIFF** - classify sessions as new, updated, unchanged, or active.
3. **FILTER** - skip sessions excluded by flags or selection criteria.
4. **EXTRACT+WRITE** - read, stage, and store the transcript plus debug data.
   The transcript is stored as recorded. Harvest does not redact it.
   A saved copy that `peasant redact` rewrote is not read over the recorded text in the
   database, unless the database has only the start of a message. The harness's own file
   is always read.
5. **DB INSERT** - upsert session state into SQLite, including the current Git
   commit projection and durable association ledger when commit detection found
   observed commits.
6. **INDEX** - parse the on-disk transcript into `session_entries`.
7. **COMPUTE** - derive metrics from indexed entries.
8. **ANNOTATE** - run local classifiers and persist session and entry
   annotations. The rule-based classifiers are switched off, so this stage
   writes nothing now; see [ANNOTATE fast paths](#annotate-fast-paths).
9. **CLEANUP** - remove orphan `.tmp-*` directories and orphan project rows.
10. **REPORT** - return the final pipeline summary.

The first four stages are the file-facing ingest path. The middle stages are
DB-backed, and the last two are cleanup plus reporting. Opt-in index profiling
also records profile-only timing rows for **PREPARE**, **INDEX LOG**, and
**AUDIT**. Those rows explain where time went, but they are not shown as normal
progress stages.

### Commit observations and rewritten branches

Commit detection uses the existing history query with a three-day lookback and
lookahead around the session, filters by the configured author email when
available, and checks readable transcripts for Git activity. The transcript
check is coarse: one recognized Git command admits all remaining candidates;
it does not prove a relationship between each commit and the session. Missing
email or unavailable transcript evidence uses the existing diagnostic fallback.

The ingest-time branch reachability filter has been reverted. Current refs do
not establish session-era branch membership: after a squash or rebase, original
commits may remain discoverable through another checked-out ref even though the
recorded branch no longer contains them. Those candidates can reach storage
under the restored heuristics. Re-ingestion replaces `session_commits` but
retains existing observations and their stable IDs in
`session_commit_associations`.

This restores the risk of attributing nearby same-author commits to the wrong
session. Stored observations are not definitive proof of PR relevance. Ingest
does not recover hashes absent from the initial history query or infer a
successor after a rewrite; historical capture and supported successor mapping
remain distinct concerns.

## Write Flow

The ingest implementation follows this sequence:

1. Read the source transcript bytes from the provider path.
2. Keep the bytes as recorded. Harvest does not redact them; redaction runs when
   you publish or export, and when you run `peasant redact`.
3. Write the transcript to a temp directory under the output base.
4. Copy any provider debug artifacts into the same temp directory.
5. Compute transcript and metadata hashes from the final bytes.
6. Rename the temp files into `peasant-sync/{hostSlug}/{sessionId}/`, transcript
   first, metadata last. Each file is one rename; there is no file sync and no
   lock.
7. Insert the database rows in one batched transaction; this commit is the
   durability point. This includes replacing the mutable `session_commits`
   projection and ensuring durable `session_commit_associations` rows exist for
   every observed commit.
8. Stream DB-visible sessions to INDEX, where bounded parser workers parse
   entries and one SQLite writer flushes entry batches.
9. Compute metrics for sessions that were indexed successfully.
10. Prepare classifier annotations in parallel, then flush annotation batches
    through one serial SQLite writer.
11. Clean up, report, and write the ingest audit row best effort.

The temp directory is intentionally placed under the output base so the final
publish step stays on the same filesystem. The implementation does not try to
stream directly into the final session directory.

### ASCII fallback

```text
source transcript
   │
   ▼
keep bytes as recorded (no redaction)
   │
   ▼
write tmpDir/{sessionId}--transcript.{jsonl|json}
   │
   ├── copy debug/
   ├── compute hashes
   ▼
publish into peasant-sync/{hostSlug}/{sessionId}/
   │
   ├── DB insert / update
   └── write metadata.json
       │
       ▼
INDEX -> COMPUTE -> ANNOTATE -> CLEANUP -> REPORT
```

## DB-Backed Pipeline

The DB-backed stages are split on purpose. Each stage has a bounded job:

- **DB INSERT** writes session identity, metadata-derived state, current commit
  projections, durable commit association rows, and OpenCode change cursors.
- **INDEX** converts transcripts into `session_entries`. Parser work is parallel;
  SQLite writes are serial and batched with per-session savepoints.
- **COMPUTE** derives metrics and daily insight rows only for sessions whose
  entries were indexed successfully.
- **ANNOTATE** applies local classifiers to computed sessions. Preparation is
  parallel; SQLite persistence is serial and batched.

The split gives the user two important properties. First, expensive CPU-bound
work can overlap without letting concurrent SQLite writers fight each other.
Second, each best-effort stage can fail for one session without hiding the rest
of the ingest result.

### INDEX fast paths

INDEX stores a `session_entries_hash` for each session. On a later run, if the
hash still matches, derived entry tables match, and entry-target annotation spans
still point at the same entries, INDEX skips rewriting that session. If old data
has no stored hash, INDEX falls back to comparing stored entries and writes the
hash when the entries already match.

When INDEX must rewrite entries, it first carries entry-target annotation rows,
deletes the old entry projection, writes the replacement entries, then remaps the
carried annotation targets. If remapping would detach existing entry annotations,
the rewrite is refused and logged as a warning instead of corrupting annotation
targets.

### Managed generations and the latest attempt

A store that can persist and read a managed generation replaces the relational
format-1 projection with one immutable format-2 generation per session. The
generation owns its metadata, content records and completeness; the session row
records the generation identity, the producer revision and the verified pair
identity that produced it.

One case is deliberately not a replacement. A managed write whose assessed
capture is an unaccounted source omission — the stored metadata records that a
source record was left out, and the stored transcript carries no stand-in for it
— over a session that already holds a full read authority is **retained** as the
session's latest attempt instead of installed:

- The active authority is untouched: its generation, content, certificate and
  stamps stay byte-identical, and the write never enters repair.
- The attempt is recorded on the session row (`latest_attempt_*`) with its own
  generation, producer revision, adapter revision and producer stats. An attempt
  that changes the pair, the producer target or the adapter target replaces the
  previous attempt; an identical repeat is a true no-op.
- The durable report is the existing `skipped` outcome with the held reason and
  a literal zero entry count, so the harvest counts no indexed session.
- The mounted reads (`ReadSessionAvailable`, the kickstart pane, the share-wizard
  preview) and the preview-snapshot detail serve the latest attempt's own
  entries, capture and counts, with partial diagnostics. The full read and the
  export refuse with the latest-attempt sentinel instead of serving either
  generation blended.
- The explicit last-good selection (`--last-good`,
  `SessionReadSelection{LastGood}`) serves the active full authority. It is
  refused when the active authority is itself only a preview.
- Publication readiness refuses while the attempt is retained, naming the
  coexistence in the actionable reason.

The attempt settles once the pair, the producer target and the adapter target
all match the recorded facets. A newer complete generation, an explicit rebuild,
or a skip/repair finalization clears the latest-attempt pointer in the same
transaction; the ordinary sweep keeps the latest attempt's rows until then.

### ANNOTATE fast paths

The five rule-based classifiers (`quality.session_outcome`,
`quality.user_frustration`, `quality.frustration_signal`,
`quality.resolution_evidence` and `metadata.session_scope`) are switched off.
The switch is `defaults.AutomaticAnnotations` in `internal/defaults/annotations.go`.
While it is off, harvest, kickstart and the dashboard's sync run without a
classifier. Annotations that are already stored stay, and so do the rules, their
types and their tests. An import never retires the stored ones, because retiring
is part of a classifier pass. The rest of this section applies when the switch
is on.

ANNOTATE records an `annotation_run_state` row after a successful classifier pass.
The row stores the `session_entries_hash`, compute version, classifier version,
and annotation time. On a later run, a single bounded lookup joins the session,
metrics, and run-state inputs. If all versions and hashes still match, ANNOTATE
skips loading entries and skips classifier execution for that session.

When annotations are needed, the classifier prepares writes in parallel worker
goroutines. A single writer goroutine flushes prepared session batches when any
of these limits is reached:

- `256` sessions are pending.
- `4096` annotation writes are pending.
- `500ms` has elapsed since the last timed flush.

The store persists multi-session annotation batches in one transaction, while
each classifier result still uses a savepoint. Good annotation writes can commit
even when another result in the same batch is invalid. Annotation failures remain
best effort: they are warnings, and a later ingest can recompute the missing
work.

## Performance Shape

The current pipeline is optimized around the measured large-corpus bottlenecks:

- Discovery reuses cached Claude teammate evidence instead of re-reading every
  unchanged transcript.
- DB INSERT, streaming INDEX, and INDEX writes overlap instead of waiting for a
  full ingest batch to finish.
- INDEX writes skip unchanged entry projections by hash and batch real writes.
- ANNOTATE skips sessions whose run state is current, combines the state lookup,
  and buffers annotation writes behind one serial SQLite writer.

A representative copied-corpus profile that previously took about 20 minutes now
finishes in about 5 to 6 minutes when annotations must be created. A warm run
where most sessions are already current can finish in about 2 minutes because the
pipeline mostly validates hashes and run state instead of rewriting rows.

## Why Staging Exists

The pipeline does not write straight to the final session directory. It stages
the transcript and debug files first, then publishes the directory once the
session output is complete.

That gives two properties:

1. A session directory appears complete instead of partially written.
2. The on-disk transcript tree and the SQLite state stay ordered within a run.

The tradeoff is extra filesystem work. That is intentional. The pipeline
chooses a safe publish boundary over a direct write into the final directory.

The same pattern exists on the pull path, where docs explicitly call out the
staging/publish boundary and the copy-plus-remove implementation.

## Commit Association Ledger

Commit detection is a source-fact producer. When it supplies observed commits for
a session, ingest updates two related store surfaces:

1. `session_commits` is the current projection. Re-ingest replaces it so map and
   review surfaces can reflect the session's latest observed commit set.
2. `session_commit_associations` is the durable ledger. It allocates or replays a
   stable association ID for each `(session_id, observed_commit_hash)` pair before
   replacing the current projection.

The ledger is append-only for a session's lifetime and intentionally separate
from annotations. Commit detection creates ledger rows only for the commits it
observes, while the V40 migration backfills legacy `session_commits` rows. Normal
ingest and migration backfill create association ledger rows only; they do not
create association-target annotations. Such annotations are semantic/provenance-
bearing records and must be written by an explicit eligible local producer, for
example a human label, an annotator/miner/classifier, or an intentional local
import. Pulled foreign annotations and data are one-way and never become local
push or re-push candidates. An automatic "association exists" annotation would
duplicate the ledger fact and add noise to the network annotation path.

Upgrade behavior follows the same rule. The migration that backfills durable
association IDs for pre-existing `session_commits` rows marks only affected,
already-pushed sessions as ordinary push candidates once. That sends the missing
Village association anchors before any later association-target annotation batch,
without requiring users to discover `--force`.

## Claude Discovery Evidence Cache

Claude Code does not record which teammate session belongs to which parent
session. Discovery mines that link from the transcripts themselves: it reads a
root transcript and collects the identity the session declares and the teammates
the session spawned. A link is accepted only when exactly one child and exactly
one parent share one complete identity.

Mining reads a whole transcript and parses every line, so the cost used to grow
with the total transcript bytes on disk on EVERY scan. The `claude_transcript_evidence`
table now holds the mined result of each transcript, keyed on the source path and
stamped with the size and the modification time of the file that produced it.

Rules:

- Discovery stats each transcript, then reuses the cached record when the scope,
  the size, and the modification time all agree, the origin is present, and the
  structural proof version matches this build.
- A new or changed transcript is mined again, and the fresh record replaces the
  cached one. The ambiguity rule is unchanged.
- One read now produces every content fact discovery needs: the conversation
  check, the teammate identity, the spawn records, the display hints, and the
  structural identity proof. The proof stores recorded session IDs, UUID/parent
  coordinates, record kinds/subtypes, agent IDs, sidechain flags, correlated
  native spawn IDs, and the captured content digest; it stores no message text.
- Legacy or prior-version structural proof is re-mined once even when the file
  stat is unchanged. After a successful cache write, the next unchanged discovery
  reads the recovered proof without reading the transcript. Malformed stored
  identity records are skipped and recovered the same way. Recorded session IDs
  are validated before writing; an invalid ID rolls back the entire cache update.
- Cached proof helps discovery select ownership, but does not authorize
  extraction: the adapter verifies the actual captured bytes. Managed captures
  can retain previously proved relationships after native files rotate only
  under the retained-transcript identity and digest checks.
- A discovery evidence version change invalidates cached hints as well as identity
  proof. After a title interpretation fix, the next discovery reads each cached
  Claude transcript once; unchanged files then reuse the cache. Switching between
  builds with different proof versions re-reads those files on each switch.
- Discovery deletes the records of transcripts that are gone, but only under the
  source paths that the run walked.
- The cache is best effort. A missing or failing cache makes discovery mine every
  transcript again, which is slower and always correct.

Both discovery paths use it. The ingest pipeline passes the local store to the
Claude adapter, and the kickstart scan opens the same store for the recorded
session index and for this cache.

## Failure Modes

The temp tree is also a cleanup boundary:

- `.tmp-*` directories are scanned and removed as orphans on later runs.
- If transcript writing fails, the temp tree is removed and the session is not
  published.
- If the recursive publish step fails, the temp tree is removed and the final
  session directory is left untouched or re-created on the next run.
- Debug file copy failures are non-fatal; they are recorded in diagnostics and
  the session is marked partial.

The recursive publish helper is portable across the real filesystem and the
test filesystem abstraction. In this codebase it is not a single OS rename of a
directory tree; it is a recursive copy followed by removal of the staging tree.

## Canonical Transcript Format

Peasant has a separate normalized transcript view for consumers:

- `session_entries` in SQLite stores the normalized entry tree.
- `EntriesToTurns` folds those rows into display-ready turns.
- `SessionToDetail` wraps the turns into `SessionDetailPayload`.

That is the canonical transcript format for the API and export surfaces. It is
derived from stored transcript data, not written directly to `peasant-sync/`.

## Related Docs

- [README](../README.md) for the top-level ingest layout.
- [Network Boundary Reference](NETWORK.md) for what association anchors and
  association-target annotations send over the Village push boundary.
- [Village Pull Architecture](pull.md) for the analogous staged publish flow.
- [Sessions](sessions.md) for the DB-backed transcript representation.
- [CLI `harvest logs`](cli/peasant_harvest_logs.md) for the user-facing
  extraction command.
