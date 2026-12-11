# Local Profile JSON v1

Peasant's local profiling (`village push` and `village pull`) writes a local
diagnostic JSON document. It is versioned for repeatable tests and local
evidence. It is not a schema-module wire contract. One format serves both
command surfaces; each surface populates the shared shape with its own root
stage, metadata, and counters (see Surfaces below).

## Shape

Top-level keys:

| Key | Required | Content |
| --- | --- | --- |
| `formatVersion` | yes | Integer format version. The first version is `1`. |
| `producer` | yes | App, command, app version, and profile API version. |
| `run` | yes | Safe run metadata, timestamps, duration, subject, selection mode, session count, and concurrency limit. |
| `summaries` | yes | Stage distributions and top bottleneck hints. |
| `spans` | yes | Per-run and per-session spans with safe identifiers. |
| `counters` | yes | Structural counters with typed units and safe attributes. |
| `resources` | yes | DB read count, HTTP request count, retry count, byte counts, optional allocation bytes, and concurrency high water. |
| `redaction` | yes | Entries scanned, bytes scanned, finding counts by category, rule counts, and failure count. |
| `errors` | yes | Privacy-safe errors with code, stage, safe message, and retryability. |
| `traceFile` | no | Opaque logical reference `profile-trace` when the CLI successfully writes the optional JSONL trace. Never a basename or path; the actual destination is announced only in the human stderr summary (unless quiet). |

Unavailable optional resource values use `null`. Do not write a misleading zero
when the measurement was not collected.

## Surfaces

Both command surfaces emit this one format; they differ in root stage, run
metadata, and where their headline metrics live.

| Surface | Root stage | Producer command | Subject tokens |
| --- | --- | --- | --- |
| `village push` | `push.run` | `village push` | `session:<sha256(session id)>` |
| `village pull` | `pull.run` | `village pull` | `transcript:<sha256(transcript id)>` |

Subject tokens are stable SHA-256 hashes of the surface's identifier, never raw
session or transcript identifiers. The hash preserves stable grouping (per
session, per transcript) without exposing which local sessions or transcripts a
shared profile touched.

### Per-surface fields

- `push.run` populates the full run metadata: `runId`, timestamps, duration,
  `profiledSubject: "push"`, `selectionMode`, `sessionCount`, and
  `concurrencyLimit`.
- `pull.run` populates `runId`, timestamps, duration,
  `profiledSubject: "pull"`, and `selectionMode` (one coarse label of the
  selection: `transcript`, `collectives`, `collectives+user`, or `user` — never
  the references themselves). A bulk pull (`--collective` / `--user`) records
  its resolved `--concurrency` as `concurrencyLimit`; a single-transcript pull
  reads one transcript and omits it. Pull never populates `sessionCount`.
  Omitted keys are absent, not zero.
- `resources` is push-shaped: `dbReads`, `httpRequests` (push and pull transport
  counters both feed it; a run records only one surface's set), `httpRetries`,
  `payloadBytes`, `responseBytes` (either surface's transport counter), and
  `concurrencyHighWater`. `allocBytes` is always `null` in this version.
- Pull's headline durability and transfer metrics are NOT first-class
  `resources` fields in this version. They live in `counters`:
  `pull.fsyncs` (install-path durability barriers, counted-as-attempted on
  Windows where directory syncs are no-ops), `pull.blob.hashes` and
  `pull.blob.hash.bytes` (complete blob read+hash passes over transcript
  content and the bytes they consumed), `pull.http.requests` /
  `pull.http.responses` / `pull.response.bytes` (the pull transport boundary),
  and the typed outcomes `pull.transcripts.listed` / `pulled` / `up_to_date` /
  `failed`. A first-class `resources` slot for fsyncs and hash passes is a
  future formatVersion 2 change, not this version.
- `redaction` is push-only in this version: pull mounts no text redactor, so a
  pull profile reports zeroed redaction metrics. Treat them as unmeasured, not
  as evidence of no findings.

## Stage Summary Rules

Each stage summary includes:

- `stage`;
- `count`;
- `totalMs`;
- `minMs`;
- `maxMs`;
- `p50Ms`;
- `p95Ms`;
- `p99Ms`;
- `errors`;
- `outcomes`.

Tests should compare these values with an injected clock or fixed fixture data.
They must not require a hard wall-clock threshold.

`topBottlenecks` excludes the whole-run wrapper (`push.run` / `pull.run`) and
ranks up to five child stages by descending inclusive `totalMs`, breaking ties
by stage identifier. `shareOfRun` is that total divided by the duration of the
single root run span of the surface (`push.run` or `pull.run` — a run span with
no parent), never by the sum of stage totals. If there is no unique
root, the reducer uses `run.durationMs`, derived from run timestamps when needed.
Concurrent samples can produce a share greater than `1`: this means aggregate
inclusive stage time exceeds elapsed run time, not that the measurement is
clamped or that each stage is independent work. Do not add nested stage shares.

A measured zero root duration takes precedence over metadata. With a zero or
unavailable denominator, `topBottlenecks` is empty rather than reporting invented
shares; stage distributions are still retained. A root-only run likewise has no
child bottleneck hints. With a positive denominator, a measured zero-duration
child has a real zero share.

## Push Measurement Boundaries

- The CLI owns one `push.run` span across transcript and annotation work. Session
  stages are nested under `push.session`; early failures end their active stage
  as failed. A failed-open negotiation is skipped, not a successful handshake.
- Session subjects are stable SHA-256 tokens, not raw session identifiers.
  Transport request, byte, response and retry-decision events carry the same
  subject, so counters can be grouped per session as well as per operation.
- `push.db.reads` counts each invoked store read, including failed reads,
  preflight re-reads, per-provider queries, and annotation queries. It does not
  estimate SQL statements inside a store method. Writes are not reads.
- `push.http.requests` counts calls at the HTTP `RoundTripper` boundary, including
  redirects. `push.http.responses` counts returned responses by status class.
  These do not measure TCP packets or replay attempts internal to a transport.
- Payload bytes count request-body bytes consumed by the transport, including
  multipart framing. Response bytes count bytes consumed by the client decoder,
  subject to its existing read limits. Neither counter copies body content.
- The client has no application retry loop. `push.http.retries` is explicitly
  zero for observed requests. On remote failure, `push.retry` records a skipped
  retry decision; safe error retryability describes eligibility, not an attempt.
- Annotation requests include manifest GETs and batch POSTs, distinguished by
  the `operation` attribute. Visibility requests count owner visibility PATCHes.
- Published totals count only terminal successes; a dry-run forecast is not a
  publication. Selected sessions not reached after preflight or connection abort
  count as skipped, without changing the ordinary command result.
- Concurrency high water is the observed overlap of real session work. It can
  vary with scheduling. Tests use barriers, not time thresholds, to prove it.
- Payload construction includes whole-document redaction performed inside the
  existing builders. Coarse redaction spans isolate metadata and entry redaction;
  decorator metrics describe combined application calls separately. Inclusive
  parent and child durations must not be added as independent elapsed work.

## Pull Measurement Boundaries

- The CLI owns one `pull.run` span across the negotiation, listing, skip-gate,
  and per-transcript work. The bulk driver's stages (`pull.negotiate`,
  `pull.list`, `pull.skip-gate`) and each `pull.transcript` container hang under
  it; the pipeline's stages hang under the transcript container.
- Transcript subjects are stable SHA-256 tokens (`transcript:<sha256(id)>`), not
  raw transcript identifiers, for the same reason push hashes session ids.
- `pull.http.requests` counts calls at the HTTP `RoundTripper` boundary for the
  pull transport, including the negotiate, listing, skip-gate, and content GETs.
- `pull.fsyncs` counts every durability barrier the install protocol takes:
  the staged-file flushes, the journal file/rename flushes, the publish-move
  flushes, and the run-wide ancestor-chain flush (taken once per run, not per
  transcript). The count is recorded before each barrier executes, so a failed
  barrier is still counted as attempted work; on Windows, directory syncs are
  no-ops (no portable directory flush), yet the barrier is still counted — read
  the counter as "durability points the protocol took, counted-as-attempted on
  Windows".
- `pull.blob.hashes` counts complete read+hash passes over transcript content:
  staged-set digests, published-set digests, prior-set digests, and skip-gate
  digests. A forced re-pull legitimately pays more passes than a cold install.
- The outcome counters (`pull.transcripts.pulled` / `up_to_date` / `failed`) are
  the typed per-transcript results of the run, matching the command's exit
  tally; `pull.transcripts.listed` counts listings read.
- The `pull.install` span is INCLUSIVE of its nested `pull.recover` and
  `pull.db-tx` child spans. Its total overlaps theirs; stage shares must not be
  added across that boundary, and pull-vs-push comparisons should compare
  disjoint stages only. The stderr profile summary states the same caveat.

## Redaction Measurement Boundary

Push attaches a run-scoped decorator to its existing `ingest.TextRedactor`.
It calls the same engine methods and retains the existing fail-closed document
validation. Disabled profiling does not wrap the engine or read its report.

| Measurement | Meaning and limits |
| --- | --- |
| `redaction.apply` | Combined engine-call duration. The `operation` is `metadata_scan_apply` or `json_scan_apply`. It includes detection and application, not replacement-only time. An `ok` outcome means the call returned; subsequent document validation can still refuse publication. |
| `entriesScanned` | Stored entries submitted to the entry-redaction boundary, once per session. It is not the count of strings or repeated copies in assembled documents. |
| `bytesScanned` | UTF-8 bytes in decoded JSON **string values** submitted to `RedactJSON`, across all passes. Keys, JSON syntax, numeric scalars and metadata-specific field normalization are excluded. Repeated passes count again. Failed document validation does not undo the submitted-byte count. |
| `rulesMatched` | Run delta of the engine's cumulative built-in and configured custom rule match counts. These are not exact replacements: overlapping matches and matches that rewrite an existing placeholder can be counted. |
| `findingsByCategory` | The same match deltas grouped by the engine's validated rule categories. Labels come from `Category.String()`: `CREDENTIAL`, `PII`, `PATH`, `INTERNAL`. Existing raw-category tokens remain readable by the recorder for compatibility. |
| `failures` | Document-boundary and aggregate-report validation failures. Counter `operation` attributes distinguish `entries_validation`, `metadata_validation`, `transcript_validation`, and `report_validation`. A report validation failure withholds profile counts; it does not change the push result. A document validation failure still stops publication. |

The current seam does **not** expose separate scan-only, per-rule evaluation, or
replacement-only durations. Therefore push does not emit `redaction.scan`,
`redaction.rule.evaluate`, or `redaction.replacements`. It also cannot count
contextual metadata replacements or recover engine-internal fallback failures.
Those metrics need an upstream engine contract, not a second scan or a guess.

Rule/category counts use validated reports taken before the run and after its
concurrent sessions join. Earlier use of the engine is subtracted. Counts are
run-level, not attributed to individual sessions. Do not share the same engine
with unrelated concurrent runs: the cumulative report cannot separate them.

Rule IDs from `redact.Rules`, the exact engine-generated IDs
`xdg_data_home`, `xdg_config_home`, and `xdg_state_home`, and validated configured
custom IDs can enter a profile.
`redact.NewRedactor` generates these three runtime rules from `XDGPaths`, outside
the static catalogue. Their category is `CategoryPaths`, displayed as `PATH`.
Their patterns and replacements depend on the paths; their IDs do not. No path
or replacement text enters a profile. An ID prefix alone never grants eligibility.

If the XDG directories share a matching prefix, all three rules can count a
match at the same location. These are rule **matches**, not distinct replacements;
overlaps are not deduplicated by the profiler.

Configured custom IDs are intentionally reportable diagnostic metadata, including
names such as `secret_token` or `private.pii-rule`; choose IDs suitable for sharing.
They must pass the recorder's existing lowercase diagnostic-token grammar
(`^[a-z0-9][a-z0-9_.:-]*$`) unchanged. Paths, remotes, whitespace, control characters,
and other malformed IDs are not accepted or silently normalized. Regex values,
replacements, matched content and raw config conversion errors are never reported.
The catalogue uses the same validated config conversion as engine construction.

When multiple rules use the same ID and category, their match counts are combined
under that ID, including built-in/custom and custom/custom collisions. No distinct
origin or replacement count is claimed. If the same ID maps to conflicting
categories, exact category attribution is impossible: any report containing that
ID withholds all finding/rule counts with `redaction_report_custom_collision`.
Rename the colliding custom rules to obtain attributable totals.
Production construction uses the same custom-pattern config for the engine and
pipeline. Injected engines must honor that requirement; the report alone cannot
verify undisclosed custom patterns or their categories.

Unknown/unconfigured IDs (including unconfigured XDG-prefixed names), unsafe IDs,
invalid custom config, conflicting-category ID collisions,
unknown/inconsistent categories, nonpositive or overflowing counts, inconsistent
totals, or decreasing reports withhold
the whole run's finding/rule counts and produce a safe `report_validation`
failure. The engine still runs unchanged. Implementations without `Report()`
retain timing and volume metrics but emit a `report_unavailable` error and no
finding/rule counts. Empty maps in either case mean **unavailable**, not proof of
no findings; consult the errors and operation attributes.

Report match text and residue warnings are never forwarded, even through the
general error sanitizer. Safe errors use fixed local descriptions and classified
codes: `redaction_report_unknown_rule`, `redaction_report_custom_collision`,
`redaction_report_unsafe_rule`, `redaction_report_config`,
`redaction_report_category`, `redaction_report_count`, `redaction_report_total`,
and `redaction_report_decreasing`. These explain that counts were withheld, not
publication, and give recovery guidance without naming the offending input.
Missing reports use `redaction_report_unavailable`. Document failures use
`redaction_entries_validation`, `redaction_metadata_validation`, or
`redaction_transcript_validation` and explain that publication was refused.

## Sorting Rules

Profile output must be deterministic:

- stages sort by stage identifier;
- spans sort by stage, safe subject identifier, then recorded order where needed;
- counters sort by counter name and safe attributes;
- error lists sort by stage and code; errors do not carry a safe subject identifier.

## Safe Evidence Rules

Allowed data:

- closed stage identifiers;
- counter names;
- outcome tokens;
- units;
- safe run identifiers;
- safe session identifiers;
- byte counts;
- request counts;
- retry counts;
- category counts;
- rule identifiers;
- privacy-safe error codes and recovery text.

Forbidden data:

- transcript text;
- matched redaction text;
- raw local filesystem paths;
- raw git remotes;
- branch output;
- raw logs;
- annotation values;
- private project history;
- full inventories of redacted values.

If a field could contain unsafe data, the profile writer must drop it, replace it
with a safe code, or fail closed before writing the profile.

Generic errors always produce fixed recovery text. Their `Error()` prose is
never copied, even when it contains no recognizable path, credential, or other
pattern. Only the explicit `perf.SafeDiagnostic` interface (implemented by
`perf.SafeError`) can supply recovery text, code, and retryability. Its caller
must supply locally authored, privacy-safe constants, never dependency error
text, transcript content, or user input. The sanitizer reads that diagnostic
through wrapped errors without copying wrapper prose. Codes are trimmed and
lowercased, then must match `[a-z0-9][a-z0-9_-]*` and pass the unsafe-value check.
Invalid codes become `profile_error`, not a transformed copy of arbitrary text.
Empty, overlong, or recognizably unsafe trusted messages use the fixed fallback
as defense in depth.
The pattern check does not certify arbitrary prose as safe.

## Future Village Stage Names

Peasant reserves this naming shape for later Village-side profiling. These names
are not emitted by Peasant's local profiling until Village adopts the same local
diagnostic shape.

| Reserved stage | Meaning |
| --- | --- |
| `village.publish.multipart_read` | Read the incoming publish body. |
| `village.publish.schema_validate` | Validate the published transcript shape. |
| `village.publish.preservation_scan` | Check preservation and safety rules. |
| `village.publish.hash` | Compute content hashes. |
| `village.publish.encrypt` | Encrypt content before storage. |
| `village.publish.object_upload` | Upload content to object storage. |
| `village.publish.db_transaction` | Persist registry state. |
| `village.publish.advisory_lock_wait` | Wait for per-transcript lock ownership. |
| `village.publish.response_build` | Build the HTTP response. |

## Fixture Families

Profile tests should use the shared fixture loader families in
`internal/testutil`:

- profile contract cases;
- village push cases;
- village pull cases;
- redaction cases;
- CLI cases.

Each family has a name-only manifest. Adding, removing, or renaming a case must
update the manifest by case name. Do not protect cases with a bare integer count.
