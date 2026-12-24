# Local end-to-end harness — transcript + annotation skip-gate

This harness proves the **transcript + annotation skip-gate**, **retraction**, and
**server-side redaction scan** end-to-end against a **real village server**, real
**Postgres**, and real **RustFS (S3)** — all provisioned ephemerally — driven
through the **real peasant CLI**. It is the live demonstration for the full-stack
skip-gate and pull contracts.

> **See also:** [`TESTING.md`](../TESTING.md) — WebSocket E2E patterns, the
> always-on committed-fixture meta-tests (`make check`), and how this podman
> harness fits alongside them. Fixture provenance and edit checklists:
> [`docs/e2e-fixture.md`](e2e-fixture.md).

> For the architecture and authorization model this harness exercises, see
> [Village Pull Architecture](pull.md) and the [Peasant ↔ Village Auth
> Model](auth.md).

## What it does (`TestSkipGateE2E`)

1. **Sandbox** rooted at the resolved `XDG_STATE_HOME` (OS-compliant default, NOT
   hardcoded): `SANDBOX = <state>/peasant/test/e2e/<unix-ts>`. Every peasant
   subprocess runs with `XDG_{DATA,CONFIG,STATE}_HOME` under it. Startup prunes
   stale sandboxes at start; `t.Cleanup` removes the sandbox.
2. **Ephemeral infra** via `podman`: Postgres (`sslmode=disable`) + RustFS (random
   ports; bucket created and health-gated on a real S3 operation through the
   in-process S3 client) + the **real village `./cmd/server`** subprocess wired `S3 → RustFS`,
   `DB → Postgres`, with a strong JWT.
3. **`village-setup-demo --local`** mints a demo user + API key → `credentials.json`
   in the sandbox config dir.
4. **A sandbox `config.yaml`** enables `claude-code`, `codex`, and `cursor` (each
   pointed at its own committed fixture), disables opencode, and sets
   `output.basePath` under the sandbox — so ingest reads ONLY the three fixtures
   and writes ONLY under the sandbox (the real `~/.claude`, `~/.codex`,
   `~/.cursor`, and `~/.local/share/peasant` are never touched). The codex source
   path is the fixture's `sessions/` dir ITSELF (`CodexFixtureSourcePath()`),
   since the codex adapter does a strict depth-4 `{root}/YYYY/MM/DD/rollout-*.jsonl`
   walk.
5. **`peasant ingest`** includes active sessions by default. The harness may still
   pass `--include-active` as a deprecated compatibility flag; fresh fixture
   mtimes do not exclude sessions. The committed fixtures become exactly the total
   pinned by `ExpectedTranscriptCount` in `internal/e2e/fixture.go`
   (`ExpectedClaudeTranscripts` + `ExpectedCodexTranscripts` +
   `ExpectedCursorTranscripts`). **`peasant annotate create`** adds a system-origin
   annotation per session; ingest's COMPUTE stage also generates system metric
   annotations.
6. **`peasant village push` ×3** — a **mixed claude+codex+cursor** manifest in
   one cycle:
   - push#1 → **ExpectedPushTranscriptCount transcripts + K annotations** (K derived
     from the CLI's report, not hardcoded). Cursor fixture sessions count toward
     `ExpectedTranscriptCount` but are held by the push `ErrNoModel` gate because
     they omit `message.model`,
   - push#2 → **0 transcripts + 0 annotations** (K skipped via the server manifest),
   - supersede one annotation locally → push → **exactly 1 retracted**.
7. **Village-scan** (direct multipart POST, bypassing client redaction): a clean
   `transcript_file` → 2xx; one carrying a planted secret → **422** whose body is
   `scanner.FormatScanErrors`.
8. **Guards**: the state-dir invariant and resolved DB path under the sandbox in the
   subprocess env) and the **real data dir asserted unchanged** (dir + `peasant.db`
   existence/mtime) setup→teardown.

Plus `TestFixture_MaximumDifferential` (untagged, in `make check`): redaction at
Standard leaves the claude fixture's code block in place and runs the rules over
it, so structure and the pinned identifier both survive and matched tokens are
replaced; Maximum additionally AST-anonymizes the identifier.

## Pull round-trip + pollution gate (`TestPullRoundTripE2E`)

A second `e2e`-tagged harness reuses the same provisioning machinery
(podman Postgres + RustFS + the real village `./cmd/server` + the real peasant CLI
in throwaway XDG sandboxes) and adds a **second village user** to prove the
auth-gated `peasant village transcripts {pull,list,context}` +
`village annotations sync` surface end-to-end. The second user is minted by the
**sibling-mint path** (`internal/e2e/village_users.go`): `users` + `api_keys`
rows inserted directly into ephemeral Postgres through `database/sql` and the pgx
stdlib driver, with every value carried by a `$N` bind parameter. The API key uses
the exact Village production format
(`peasant_`+hex(32), sha256 hash, 8-char prefix) so the village's
`AuthRequired`/`GetAPIKeyByHash` accepts it identically. **DRIFT WARNING:** this
format duplicates the village's `auth.GenerateAPIKey` (a separate, non-importable
module); if the village ever changes its key prefix/length/hash, `generateVillageAPIKey`
must be updated in lockstep — otherwise `AuthRequired` silently 401s every minted key
and the pull/sync/list phases fail at the village boundary (a 401, not an obvious
format error). A mint-time format assertion guards against accidental local drift.
The sibling Village checkout is never modified. Group sharing and the public
visibility seed both drive the real authenticated Village API as the transcript
owner; after each visibility mutation, the harness reads the trigger-written
governance event and asserts `visibility_changed`, the resulting visibility, and
`changed_by` equal to the owner's UUID. The one governed direct-SQL exception is
the pre-envelope legacy transcript that the current publish API cannot represent;
it runs in an owner-attributed transaction and has its audit actor asserted. Group
sharing must happen before user2 annotates because `CreateTranscriptAnnotation`
gates on `canViewTranscript`.

It drives the anchored validation set through the real CLI in two sandboxes:

- **logged-out** pull / remote list / annotations sync ⇒ non-zero exit + an
  actionable error naming `peasant village login`, NOTHING written locally;
  `list --local` and `context` WORK offline;
- **unauthenticated** raw API ⇒ **401** on each `/api/v1/pull` route;
- **pull by bare UUID and by pasted web URL** ⇒ `village-pulls/{host}/{id}/`
  (transcript + metadata + pull-manifest) + the V34 `pulled_transcripts` /
  `pulled_annotations` rows; **re-pull** ⇒ `up-to-date` with no content rewrite;
  **--force** re-downloads; group-shared pull succeeds; a **PUBLIC-but-unshared**
  transcript ⇒ not-found, no local writes (MVP excludes public from pull);
- **annotations sync** surfaces user2's annotation on user1's transcript,
  foreign-marked WITH author identity, EXCLUDING user1's own;
- the **pollution gate** (table-level): user1's `sessions` / `session_entries` /
  `session_metrics` / `annotations` are row-identical before/after all pulls, the
  `peasant-sync/` tree is byte-identical, and `push --dry-run`'s candidate set is
  unchanged — pulled artifacts never re-enter ingest/analytics/push;
- **sandbox isolation** asserted (local harness and XDG directories untouched).

It runs as part of `make e2e` (same build tag, same prereqs).

The historical association case constructs a V39 database, opens it through the
current CLI to apply migrations, then runs normal ingest over the retained
fixture source. Migration alone cannot recover a missing publication metadata
snapshot. The test checks that ingest preserves the migrated association ID and
its annotation before the ordinary, non-force publication replay.

## Warm-stack refresh (`TestHarnessRefreshE2E`)

The refresh regression publishes into a non-empty harness-owned Postgres and
RustFS stack, resets mutable application state, restarts Village, and publishes
again. It proves refresh preserves migration-owned reference data such as the
license and governance-event menus while clearing transcript rows and objects.
`internal/e2e/villagetables` classifies every table, and the refresh fails closed on
one it doesn't know. `make e2e-village-tables` checks the same list against the
pinned Village's migrations on every pull request.

## Native Pi preservation (`TestPiRoundTripE2E`)

This backend test reuses the native `active-history` ingestion fixture, with named YAML
usage variants and a required-name manifest. It runs the actual CLI in disposable HOME
and XDG directories, against independently provisioned Village/Postgres/RustFS services.
A pass checks:

- Native harvest, SQLite reopen, and matching local API/export projections.
- Complete accounting with and without recorded cost, partial-with-zero, and cost-only
  assistant accounting, plus distinct absent tool and summary owners; exact source/owner
  refs and recorded cost strings.
- Thinking once, visible context and summaries, four image placeholders, and extension
  state preserved as metadata rather than conversation text.
- Zero HTTP requests during push dry-run, including negotiation and upload; real
  capability negotiation before the actual CLI upload.
- Both captured multipart surfaces validated by the published Schema contract, without
  private carrier fields or image bytes.
- Real encrypted objects and served/pulled content retaining turns and native metadata.
- A second authenticated publication of the producer's detail in the supported bare
  compatibility shape, with its content hash recomputed from those exact bytes. The first
  read must install a new encrypted canonical object; subsequent reads must not rewrite
  again. The test does not manufacture ciphertext or claim that changing a database
  version marker exercises a shape-based migration.
- Duplicate escaped keys and oversized metadata rejected with unchanged transcript rows,
  encryption descriptors, governance audit counts, and object counts.

The test is included in `make e2e`. It builds the real backend CLI through the existing
E2E helper; it does **not** validate the embedded browser bundle or replace the required
full `make build` and mounted browser review. Pi's current UI limitations
are recorded in [Pi recordings](pi.md).

The staged pull flow, the idempotency/304 fast-paths, and the
compensation/cache doctrine this harness asserts are documented in
[Village Pull Architecture](pull.md) (§2–§4, §6.3 storage invariants); the
logged-out/offline auth-gate cells and the `canPullTranscript` divergences are in
the [Peasant ↔ Village Auth Model](auth.md) (§3, §4).

## Prerequisites

- **podman** on `PATH` (`t.Skip`s with guidance if absent).
- A **village checkout** providing `./cmd/server` + `./cmd/village-setup-demo`
  (a separate Go module — run as subprocess binaries). `t.Skip`s if absent/unbuilt.
- Network access to pull the `quay.io/peasant-labs/postgres` and `ghcr.io/rustfs/rustfs` images. (S3 operations
  run in-process via the **minio-go** S3 client — no `mc` container is pulled.)

## Running

```bash
make e2e    # asserted: skip-gate, pull round-trip, and warm-stack refresh
make demo   # TestSkipGateDemo only, unasserted and verbose
```

Both are **out of `make check`** (build-tagged `e2e`), but the **always-on
fixture meta-tests** over ALL committed fixtures (claude, codex, **and cursor**)
DO run in `make check` — see [`TESTING.md` → Committed fixture meta-tests](../TESTING.md#committed-fixture-meta-tests-make-check).

### Crash cleanup and CI concurrency

The joined-hook isolation guard hashes developer state before and after the run.
It streams file contents through a 32 KiB buffer, including large local databases;
it does not load each complete file into memory. The guard still checks file
contents and metadata and excludes only the harness's own sandbox subtree.
The `TestPathFingerprintBoundedMemory` regression runs in `make check` without
containers. It uses a synthetic sparse file to verify bounded allocation and
detects content-only changes even when file size and modification time match.

> **Counter regression note.** An earlier version of this
> doc claimed "per-run **uniqueness** — not the reaper — is the flake fix." That
> was **wrong**. The actual failure was a **counter bug**: the seeded-baseline
> S3 count line-counted `mc`'s `CombinedOutput()` (stdout **+ stderr**), and the
> then-CI podman 4.9.3 emitted ~8 cgroup-manager stderr warnings per `podman run`,
> so an empty bucket counted as 8 and `assertSeededBaselineBeforePush` failed (want 0).
> It was fixed by counting via the in-process **S3 client** (typed
> `ObjectInfo`, no text parsing) — see [Podman version parity](#podman-version-parity-local--ci).
> Per-run uniqueness, the Go reaper, and the Pdeathsig/killpg village teardown are
> **orthogonal hygiene** (real leftover/orphan protection) — independently correct,
> but they neither caused nor fixed this flake.

Per-run **uniqueness** remains load-bearing hygiene: every run gets a unique
sandbox path and S3 bucket/container name, so a live sibling run does not share
state with this run. The Go reaper is a garbage collector for old terminal
containers and running containers whose owner PID (embedded in the generated
name) no longer exists. This covers hard-crashed test processes whose `t.Cleanup`
callbacks could not run; it must never be the mechanism that makes active runs
safe.

The Go reaper has two deletion branches, neither based on PR number or workflow
run ID. Terminal containers (`created`, `configured`, `exited`, `dead`, or
`removing`) are eligible only after the timestamp in their generated name is
older than `staleE2ETTL` (24h). Running containers bypass that age gate only when
the owner PID encoded in the generated name no longer exists. Thus a newly
created or configured sibling is protected within the TTL, while an old one is
removable. PR/run scoping is the wrong axis because stale containers can outlive
the run that created them, while an unrelated live run can briefly create a
same-prefix container.

The bash workflow cleanup intentionally implements only its terminal
`exited`/`stopped` branch (NOT `dead` — podman rejects that Docker-only
state, which broke the cleanup; see Podman version parity below). Duplicating the
Go reaper's timestamp and PID policy in bash would create a second cleanup
contract.

The owner-PID check assumes the test process and Podman harness use the same host
and PID namespace. PID reuse conservatively retains the container because the
reaper cannot prove that the live process is a different owner. Platforms that
cannot safely probe process liveness also retain running containers; normal test
cleanup remains responsible for them. These conservative cases may leave
garbage, but they do not risk deleting an active sibling run.

### Podman version parity (local ↔ CI)

The CI driver is pinned to the amd64 Blacksmith runner
(`blacksmith-4vcpu-ubuntu-2404`, Ubuntu 24.04), which runs **podman 5.8.x**. It is
deliberately **not** routed to the self-hosted container pool the other x86_64
jobs use: rootless podman and the disposable Village stack do not come up inside
those pool containers, so a pool landing leaves the harness `t.Skip()`ing and the
fail-closed assertion step blocking the gate with no coverage. The e2e workflow
**pins** podman with a `Verify and pin podman version` step that hard-fails if the
runner's podman major.minor drifts from `5.8` — forcing a lockstep update of this
doc when the runner image changes. The warm stack is amd64-only, so the pinned
label must never be an arm64 one.

The counter bug and the `status=dead` filter break were both shaped by the older
runner image: podman 4.9.x emitted ~8 cgroup-manager **stderr** warning lines per
`podman run` (rootless, no systemd user session). The original
`transcriptBucketObjectCount` line-counted `mc`'s `CombinedOutput()` (stdout **+
stderr**), so an empty bucket counted as 8 and the seeded baseline failed (want 0).
Podman 5.x emits none of those lines, so it counted 0 and passed — the exact
false-confidence (10× green locally) that hid the bug, and the reason the CI podman
major.minor is pinned rather than assumed. The real fixes are version-immune: the
count is the in-process **S3 client** (typed `ObjectInfo`, no text parsing) and the
cleanup uses only terminal `exited`/`stopped`. The pin is the backstop so a future
CI-only divergence is reproducible locally instead of only on a view-only Blacksmith
console.

**One-command local repro at CI parity** (run from the repo root; substitute your
village checkout). It fails fast if your local podman is not 5.8.x:

```bash
podman version --format '{{.Client.Version}}' | grep -q '^5\.8\.' \
  && VILLAGE_REPO=/path/to/village make e2e \
  || echo "local podman is not 5.8.x; install podman 5.8.x to match the CI podman shape"
```

Install a matching podman with your distribution packages or a container image; 5.8.x
is the shape the pinned runner ships. The in-process S3 count is stderr-immune
regardless of podman version, so the focused
`TestTranscriptBucketObjectCountMatchesKnownPuts` and the seeded baseline stay green
on any supported podman.

### Memory budget

Local `make e2e` and `make demo` require Linux cgroup v2 and a working systemd
user manager. The wrapper refuses to start tests if setup or limit read-back fails;
it never falls back to an unbounded local run. A same-user runtime-directory lock
rejects overlapping wrapper invocations across worktrees. Direct `go test` bypasses
this hard protection: use Make or `bash scripts/e2e-budget.sh <command>` instead.

Defaults are **8 GiB MemoryMax**, **6 GiB MemoryHigh**, **zero swap** for the
runner, builds, CLI children, and Village process together. Limits are read back
from the actual cgroup before the command starts. On normal exit (including test
failure), the wrapper prints `memory.peak` and `memory.events`. A whole-scope kill
can prevent that final report; inspect the systemd/kernel journal in that case.
The Go target is **2 GiB per process**, not a hard RSS limit: race-detector/C
allocations are not covered by GOMEMLIMIT. The staging arena is **64 MiB** in the
test process and inherited CLI environments. These are test budgets, not a claim
that child allocations explain historical parent `e2e.test` RSS.

Set `E2E_MEMORY_MAX` and `E2E_MEMORY_HIGH` in bytes to change the hard budget.
`GOMEMLIMIT`, `PEASANT_INGEST_ARENA_BYTES`, `GOMAXPROCS`, and
`E2E_BUILD_PARALLELISM` (default 2, inherited by child Go builds) are configurable.
Scheduler concurrency uses Go's CPU/container-aware default unless the caller
sets `GOMAXPROCS`, for example `GOMAXPROCS=8 make e2e`. Memory limits are independent
of this scheduler setting. Run `make check`, `make build`, and the full-stack gate
sequentially. A memory-limit termination is a failed gate, not a passing test.
Tests retain `-race` and use `-parallel=1`. For a focused run:

```bash
make e2e E2E_TEST_FLAGS='-v -run ^TestSkipGateE2E$'
```

Podman service scopes can escape the runner cgroup. Each harness-created Postgres
and RustFS container therefore has a separate **1 GiB memory/no-swap** limit.
Budget up to **10 GiB total** for one runner plus these two services, plus host
overhead; pre-existing or externally supplied services are not changed. Smaller
machines must lower the runner budget or use a suitably sized isolated runner.

CI without a systemd user session and non-systemd platforms must explicitly use
`E2E_MEMORY_MODE=external make e2e` **under an outer runner/container hard limit**.
The CI workflow uses its isolated runner boundary. This mode keeps portable soft
defaults and scheduling but does not install or verify an OS hard limit. Do not
use it as a desktop fallback. Direct tagged test invocations still get the small
arena and Go soft target from TestMain, but no cgroup or scheduling protection.

### Environment overrides

| Variable | Default | Meaning |
|----------|---------|---------|
| `VILLAGE_REPO` | auto-discovered sibling checkout, otherwise unset | Village checkout; the harness builds `backend/./cmd/{server,village-setup-demo}`. It searches nearby `village/` and `village/develop` sibling checkouts; if none exist, it `t.Skipf`s with guidance. Set this explicitly on machines with a different layout. |
| `VILLAGE_BACKEND_DIR` | _(unset)_ | Direct path to the village `backend/` module. Useful when the checkout layout is not `<repo>/backend`. |
| `VILLAGE_BIN` + `SETUP_DEMO_BIN` | _(unset)_ | Pre-built binaries; both set skips the in-harness build (the checkout is still needed for the village-scan contract fixtures). |

## Notes / scope

- **Verified green** on a full-stack box (podman 5.8.2): mixed claude+codex+cursor
  batch to the object store, K system annotations, push#2 skip, retraction=1, village-scan
  422 + clean 2xx, plus an unknown-harness direct publish rejected by schema.
- Fixture bytes and provenance — see [`docs/e2e-fixture.md`](e2e-fixture.md). The
  **claude** fixture is fully synthetic; the other provider-shaped samples are
  sanitized and guarded against secrets and personal paths.
- CI runs all three asserted E2E tests against the pinned Village checkout and
  fails if any asserted test skips or lacks a positive PASS line.
