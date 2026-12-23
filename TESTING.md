# Testing Patterns

Code examples and strategies for testing the Peasant web dashboard and WebSocket protocol.
See [`AGENTS.md`](AGENTS.md) for the test and fixture writing rules and
[`README.md`](README.md#package-map) for the package map; the documentation map below links each
test layer to its entry point.

### Tests never read your git configuration

Executable fixtures written by tests use `internal/testkit/executable.Write`,
which prevents Go forks from inheriting their writable descriptors. The
`no-unsafe-executable-write` ast-grep rule catches octal, hexadecimal, and
binary literal execute modes in test files and e2e support; decimal literals,
digit separators, variable modes, and wrapper functions require manual review.
An inert file may retain `os.WriteFile` with a `not executed:`
explanation and a rule-specific suppression.

A test result must not depend on the machine. Every package whose tests start a
process (git, a shell script, `go`) has a `TestMain` that calls
`gitconfig.RunWithIsolatedGitConfig` (`internal/testkit/gitconfig/gitconfig.go`). Goroutine-leak-checked packages pass `gitconfig.WithGoleak(m)` as the runner. Before any test runs it sets `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_NOSYSTEM=1`,
and unsets `GIT_CONFIG_COUNT`, `GIT_CONFIG_PARAMETERS` and the repository
location variables (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`,
`GIT_COMMON_DIR`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`)
that a hook or `rebase -x` exports. A global `commit.gpgsign`, a
`url.*.insteadOf` rewrite or injected `GIT_CONFIG_*` values therefore never
reach a child, and a test's git never acts on an outer repository.
`GIT_CONFIG_GLOBAL` needs git 2.32 or newer; older git ignores it. Do not add
per-call `-c commit.gpgsign=false` or `GIT_CONFIG_GLOBAL` workarounds. Set the
commit identity per call (`GIT_AUTHOR_*`, `GIT_COMMITTER_*`), as the existing
helpers do.

`TestEveryPackageThatStartsProcessesIsolatesGitConfig` scans test files that
import `os/exec`. Their package must have an unconstrained `TestMain` ending in
`os.Exit(gitconfig.RunWithIsolatedGitConfig(...))`, with no other `m.Run`,
`goleak.VerifyTestMain`, `os.Exit`, or isolation-helper call. Setup before the
exit is allowed. The helper's own package instead calls unexported
`isolateGitConfig` in a top-level `if err := isolateGitConfig(); err != nil`
that exits nonzero, then ends with `os.Exit(m.Run())`, without a competing
runner, exit, or isolation call. It runs independently so a broken helper
cannot skip its own tests. The fixture corpus is
`internal/testkit/gitconfig/testdata/git_isolation_scanner.yaml`.
`TestIsolatedChildGitReadsNoHostileSource` runs a real child git under every
hostile source and checks that it reads none of them once isolated.

The guard cannot see:

- a test that starts git only through non-test code (it checks `_test.go`
  imports only);
- a process started without `os/exec` (`os.StartProcess`, `syscall.Exec`);
- git run by a dependency outside the module;
- a `TestMain` that calls the helper on only some paths;
- a child whose environment a test rebuilds from scratch without the isolation
  variables.

### E2E documentation map

| Layer | Runs in | Entry point |
|-------|---------|-------------|
| WebSocket hub E2E | `make check` | [Go WebSocket E2E](#go-websocket-e2e-verified) (below) |
| Committed transcript fixtures (`internal/e2e/testdata/`) | `make check` | [Fixture meta-tests](#committed-fixture-meta-tests-make-check) + [`docs/e2e-fixture.md`](docs/e2e-fixture.md) |
| Full-stack skip-gate + pull round-trip (podman + village + real CLI) | `make e2e` only | [Full-stack e2e](#full-stack-e2e-verified) + [`docs/e2e.md`](docs/e2e.md) |

## Test gate

The Linux container-pool gate may have UID 0. Its command uses the image's
`setpriv` to remove `CAP_DAC_OVERRIDE` and `CAP_DAC_READ_SEARCH` from bounding,
inheritable and ambient sets, with `no_new_privs`, before `make check` starts.
This only reduces the gate child process's privileges; it changes no runner user,
image, service or global directory. Non-root runners execute the same gate directly.
Permission fixtures still require a real `os.Open` permission denial on the
search-only ancestor before exercising production code. A root invocation that
retains DAC bypass capabilities fails that assertion rather than skipping or
claiming permission evidence. Test selection, race policy and budgets are unchanged.

`make check` runs the Go suite through `cmd/testgate`. The gate exists to move
the suite's expensive non-race work out of the race pass **without dropping it**,
and to prove that every test still runs exactly once across the passes.

### Two passes, one registry

- **`no-race-partition.yaml`** (committed at the repo root) is the admission
  record. Its `partition` entries run in the **no-race pass** and are excluded
  from the race pass; its `protected` entries are pinned into the race pass and
  must never be registered as partition members.
- With the race pass on (`-race`; `make check` passes the flag explicitly,
  deriving it from its `RACE` make variable, which CI sets to `0`) the gate
  runs a
  **race pass** (every listed test minus the
  partition members) and a **no-race pass** (exactly the partition members).
  The no-race pass runs one invocation at a time, so each partition test's
  CPU is attributable.
  With the flag off (the default) it runs a **single no-race pass** over every
  test, with packages invoked concurrently, but still computes the plan and
  applies the screen. The gate computes the plan from `go test -list`, so
  `cmd/testgate plan` prints the plan and runs nothing.

### Pre-test steps

The measured `make check` pre-test steps are fmt, lint, the ast-grep scan,
unstring, the ast-grep key gate, and the two tagged projection mutation proofs.
Each is measured as its own unit so the pre-test wall stays separate from the
test wall. The frozen step set lives in
`internal/testkit/testgate/class.go` and is mirrored by
`internal/testkit/testgate/testdata/pretest_steps.yaml`, which a test resolves
against the Makefile so a dropped or reordered recipe line fails loudly. The
workflow policy check is a separate `make check-workflows` target, not a
pre-test step; the fixture pins its exact recipe line separately.

Lint declares opt-in build tags in `scripts/vet-go.sh` and fails if owned Go sources, including
untracked files, contain an undeclared custom tag. It runs `go vet` for each tag and compiles its
tagged tests without executing them. Platform, toolchain, and `ignore` constraints are not opt-in
tags; testdata and third-party code are excluded. Vet selects files for its target platform; the
Windows cross-vet step in `.github/workflows/tests.yml` also vets Windows-specific files. Tags are
vetted individually, not in combinations that may be required by a build constraint.

The two `projection-negative-*` steps run the build-tagged negative builds in
`internal/transcript` with a scoped `-run`. Each build replaces the production
seed policy with a deliberately wrong one and asserts that exactly the designated
fixture cases fail, so a regression in the seed policy is caught. The scoped
`-run` matters: a plain `go test -tags=projection_negative_seed
./internal/transcript/` also runs the default production-path tests, which the
wrong policy fails by design.

### Subset runs (`-pkgs`)

`run` and `plan` take `-pkgs`, a comma-separated list of repo-relative package
patterns that defaults to `./...`:

```bash
go run ./cmd/testgate run -pkgs ./internal/testkit/coveragemap,./cmd/testgate -race=false
```

Only the named patterns are listed, planned, and executed, so the gate can be
checked end to end in seconds instead of the whole 13–15 minute suite. A subset
run is **not** a full-suite gate result and says so:

- it prints a `SUBSET RUN` header naming the patterns and the package count;
- the four-rule screen's **registered liveness** rule (rule 3) requires events
  only for registered packages the plan contains, so a registered package the
  subset deliberately excluded does not fail the screen — while a planned
  registered package that emits no events still does;
- the whole-suite budget is **not applicable**: the gate prints
  `budget: not applicable (subset run: N of M packages)` and never compares a
  subset wall against the committed 120s bar.

A full run (`-pkgs ./...`, the default) plans the whole
registry; the budget verdict follows the committed `enforcement` mode (warn
demotes a miss, blocking fails on it — see below). `profile`'s existing
single-package `-pkg` is separate and unchanged.

### Timing mode

`cmd/testgate timing` summarizes an arbitrary `go test -json` stream with the
gate's own stream library:

```bash
go test -race -json ./internal/ingest/... | go run ./cmd/testgate timing -top 40
go run ./cmd/testgate timing -top 40 < ingest.json
```

It takes `-top N` (rows per section, default 25), `-family-re RE` (regroup by a
capture-group regexp), `-no-families` (skip the per-family section), and
`-warn-pct PCT` (mark tests over that share). With no file argument it reads
stdin. The report and the gate's merged-pass report come from the same renderer,
so a hand measurement and a gate measurement are the same measurement. A failing
test exits non-zero.

### Admission — all four criteria

A registry entry is admitted only when it carries:

1. `class` from the closed set `single-threaded-bytes` · `subprocess` ·
   `static-analysis` · `toolchain`;
2. `evidence`, a `#<testName>` anchor that resolves to a test declared in the
   named test's own file (the file is implied by `package`/`test`, so a line
   offset cannot drift it);
3. an observed `cost` pair (`wall_ms`, `cpu_ms`) from a committed measurement;
4. for `subprocess`, `build_flags` resolved against the referenced
   `exec_command_site`, a `<file>#<funcName>#<fragment>` anchor that locates the
   `exec.Command` call inside the named function by a required source fragment —
   a partition child must be built **without** `-race`.
   `TestOpenCodeNativeCLI` is pinned in `protected` as the counter-example: its
   `go build` child uses `nativeCLIRaceFlag`, which is `-race=true` under the
   `race` build tag.

`internal/testkit/testgate/registry_test.go` validates the committed registry against the
tree and runs named negative cases from `testdata/registry_cases.yaml`; moving the
counter-example into `partition` fails the test.

### The four-rule exactly-once screen

The screen merges the passes and checks, in both race modes (`-race` on and
`-race=false`):

1. **exactly-once** — a test that ran in more than one pass is a double-run (FAIL);
2. **partition containment** — a partition member must not run in the race pass (FAIL);
3. **registered liveness** — a registered package with no test events, a partition
   member that did not run, or a protected test that did not run (FAIL);
4. **unregistered liveness** — a planned unregistered package with no events is
   **reported only** (REPORT).

The screen records no baseline and compares nothing across time. Any test failure,
screen FAIL, or invocation error makes the gate exit non-zero.

### Per-invocation records and run classes

Each `go test` invocation is a recordable unit with a `{unit, class, wall, user,
system}` record. The race pass records one unit per package (class `race`); the
race-mode no-race pass records one unit per partition test, carrying that entry's
class. `user`/`system` come from `getrusage(RUSAGE_CHILDREN)`; under concurrency
the counter is process-global, so per-unit CPU is best-effort while **wall is
always exact**.

Run classes (keep them separate):

- **truth / budget (profile-free):** `-race -count=1 -timeout=0 -json -fullpath
  -outputdir <d>`. This is the only quotable wall.
- **attribution (profiles ON; wall not quotable):** add `-blockprofile`,
  `-mutexprofile`, `-cpuprofile`, `-trace`. `-cpuprofile` does not profile child
  processes, so it is for intra-binary attribution only. `testgate profile`
  additionally re-profiles the 10 slowest top-level tests with a per-test
  `-cpuprofile` by default (`-cpuprofile-top N`, `0` disables); the re-runs are
  semaphore-limited to the batch count and do not observe one another.
- **interactive debug:** `-v -fullpath -run <target>`.

Do not pin `-parallel`: it defaults to `GOMAXPROCS` (cgroup-aware) and pinning
changes the packing ceiling being measured. The gate prints the effective `-p`,
`-parallel`, `-count`, and `GOMAXPROCS`.

### Budget and calibration surface

`budget.yaml` at the repository root carries the committed budget for the whole
suite: the gate normalises the combined test wall by the calibration factor `L`
and compares it to the bar. What a miss *does* is decided by the committed
`enforcement` field, a closed set of `blocking` (miss fails the gate) and
`warn` (miss prints an unmissable `WARN (non-blocking)` line and leaves the
exit code green). An absent field defaults to `blocking`; any other value fails
closed. `CHECK_START_NS` is stamped by `make check` and the gate reports the
pre-test wall (`test-start - CHECK_START_NS`) separately from the test wall. The
calibration factor `L` is the gate's fixed CPU probe over the committed reference;
`L > 4` is reported INCONCLUSIVE and does not fail the gate. When no fixture is
present the gate reads `TEST_BUDGET` (seconds, always blocking) from the
environment and otherwise prints raw walls only. `report.json` records the mode
(`budget_enforcement`) and whether a miss was demoted (`budget_warn`).

Use `warn` while the suite is known-over-budget and the bar is a target being
worked toward: the miss stays visible on every run without red-denied landings.
Use `blocking` once the suite sustainably meets the bar, so a regression fails
the gate. The switch is a one-line `enforcement` change in `budget.yaml`.

### Current status

The committed budget is **120s** under **`enforcement: warn`**, and the suite
does **not** meet it, so `make check` prints a `WARN (non-blocking)` budget
line **by construction** and stays green. Final consolidated measurement over
the substantive tree (2026-09-29, head `fc7d9c95`): race pass **13m43s**
(823.1s), no-race pass
**2m10s** (129.6s), combined **15m53s** (952.9s), L-normalised **16m42s** at
`L` 0.951. Against the pre-epoch base `da7abd7f` (race 19m53s, no-race 1m00s,
combined 20m53s, L-normalised 21m49s at `L` 0.957) the combined wall fell
**24%** and the race pass **31%**; the no-race pass grew from 7 to 19 tests as
twelve detector-taxed tests moved into it. The branch head `c6789de7` was
re-gated after the two follow-up commits, which touch documentation and comment
text only: `make check RACE=1` exited 0, the four-rule screen printed the same
`all four rules passed`, and the gate printed `testgate: PASS`. The head run
measured combined **16m8s** (968.9s) at `L` 0.953, L-normalised **16m56.987s**
(capture `.agents.local/testgate/20260929T233304Z/`).
Per-class (focused, Class A): T3 DB-setup
conversion 946.7s → 563.9s over 22 tests; T1 no-race partition 171.2s race →
78.7s no-race over 12 moved entries; T2 SQL/seed 79.6s → 74.0s; T4 payload
shares reduce no fixture invariant; T6 packing `internal/api` 102.2s → 96.3s
(the helper-group listing 14.4s → 8.0s). The combined CPU numerator is 3353.0s
(race 2999.9s), a 32-core floor of 104.8s. The per-test before/after pairs, the
gate captures, and every L companion are in
[`docs/testing/perf/`](docs/testing/perf/) — `slow-test-taxonomy.md` (cost
drivers and fix classes) and `evidence.md` (before/after evidence).

The binding constraint and the remaining levers, measured rather than assumed:

- the largest single test — `TestUnknownLocalRetentionBeyondTransferBudget` in
  `internal/ingest` — costs **210.1s** focused and alone after its store-open
  conversion (229.9s measured at the base; 243.6s carried prior reference), so no
  batching or sharding can put the suite below it until that test's cost falls
  further;
- no cost class carries a material positive `wall − CPU` gap (the largest is
  +0.27s on the toolchain class), so there is no blocked time left to reclaim;
  the remaining work is *fewer CPU seconds under instrumentation*;
- achieved packing still leaves headroom: per-package CPU/wall in the final race
  pass is ~7.0× (`internal/api`), ~6.4× (`internal/store`), ~3.6×
  (`internal/ingest`) of the 32 hardware threads.

Do not close a budget miss by raising the value. The
bar is a target and the miss is the measurement; while the suite is over it the
committed `enforcement: warn` keeps the miss visible without blocking landings,
and the return to `blocking` waits until the suite sustainably meets the bar.

### Counting-method rule

Every count in a report must carry the exact command that produced it and the SHA
it was run at, or be explicitly labelled **"carried, not re-verified"**. No relayed
number may be restated without re-running it.

### Frozen contract

The gate's exported shape is a frozen contract: the per-invocation record, the
report document, the registry and budget schemas, the class and pre-test closed
sets, the shared stream library path, and the CLI and environment surface.
`internal/testkit/testgate/contract_test.go` and `internal/testkit/teststream/contract_test.go`
pin the shapes against `testdata/contract_shapes.yaml`; the
`contract_compile_test.go` files break the build on a rename, removal, or retype;
and `cmd/testgate/main_test.go` pins the usage text, the exit codes, and the
budget/env precedence. Each frozen axis carries a mutation case that must be
detected, so the freeze is tested rather than asserted. Update the fixture only
when a contract change is deliberate and the consumers are re-pinned.

## Test-support filesystem decorators

The suite's test filesystem decorators wrap an `ingest.FileSystem` to count and
fault an operation, hold an operation, or bound it. The shared contract is
declared once in `internal/testkit/fsdecorator`, a standard-library-only leaf package.

- `CountingFS` (`internal/testutil/counting_fs.go`) is the path-keyed fault and
  count capability.
- `fsdecorator.GatedFS` is the blocking gate: `Arm` holds one operation on one
  path, `Reached` closes when the held operation is entered, and `Release` lets it
  proceed.
- `fsdecorator.BoundedFS` is the bound and read-only case: `Limit` bounds one
  operation on a path, `ReadOnly` refuses every mutating operation.

`fsdecorator.FileSystem` mirrors `ingest.FileSystem`; a contract test asserts the
two are identical, so a decorator held as `GatedFS` or `BoundedFS` is also an
`ingest.FileSystem`.

### Two owners, no import cycle

`internal/testutil` imports `internal/ingest`, so a white-box `package ingest`
test cannot import `internal/testutil` (that would be an import cycle). The
decorators therefore have two owners:

- `internal/testutil` implements the non-white-box decorators.
- `internal/ingest/fsfault_test.go` (`package ingest`) implements the white-box
  decorators, which need the package's unexported internals.

Both import `internal/testkit/fsdecorator`, which imports nothing from `internal/ingest`,
so the same capability can be implemented on either side. Because Go interfaces
are structural, a decorator also satisfies the interface without naming it, and a
consumer can take `fsdecorator.GatedFS`/`BoundedFS` and pass the value to
production code that expects `ingest.FileSystem`.
`internal/testkit/fsdecorator/testdata/decorator_classification.yaml` records, per
decorator type, its capability, owner, and declaring file:line, so each
migration's owner is explicit before any code moves; a test asserts every entry
resolves to a real declaration and the required-name manifest matches both ways.

## Waiting in tests

A test wait has to end for a reason: **a test wait names its wake source or carries a deadline.** A
fixed wait instead assumes an idle machine — it sleeps for a guessed window that a loaded machine
can outlast, and the race detector widens every window. Prefer an explicit signal, or a bound taken
from the test's own deadline.

### Decision tree

```
       does the test start all of its goroutines and
       touch no file, process, or network?
                         |
          +--------------+---------------+
          | yes                          | no
          v                              v
   run it in a synctest bubble     can a channel signal
   (fake clock, durable block)     report the condition?
          |                              |
          |                       +------+------+
          |                       | yes         | no
          |                       v             v
          |                 wait on the    wait with the
          |                 signal         test deadline
          |                       |             |
          +-----------------------+-------------+
                                  |
                                  v
                        the wait has a wake
                        source or a bound
```

### The three tools

- **A channel signal from a double.** Use it when the test owns the code that produces the
  condition. Close a channel once to report "reached" (`blockingParallelIndexer.entered`), or send
  a buffered value per item to report each event (`serialIndexStore.wrote`). The double owns the
  signal; the test reads it.
- **`internal/testkit/testwait`.** Use it to bound a wait on something the test cannot signal, such
  as a real child process. `testwait.Context(t)` returns a context that ends at the bound;
  `testwait.Receive(t, ch, what)` returns the next value or fails; `testwait.Until(t, what, cond)`
  returns once the condition holds. The bound is the test's deadline less a margin of
  `min(5 s, remaining/2)`, so a stuck wait reports itself before the timeout panic; a deadline
  already in the past clamps the bound to now, and with no deadline (`go test -timeout=0`) it is a
  one-minute fallback. These helpers take a `*testing.T` only (`*testing.B` and `*testing.F` have
  no `Deadline`), they call `t.Deadline()` so they are never used inside a bubble, and
  `testwait.Context` is created once per wait scope, not once per loop iteration (its cancel is
  registered with `t.Cleanup`).
- **`testing/synctest`.** Use it when the test starts all of its own goroutines and touches no
  file, process, or network. `synctest.Test(t, func(t *testing.T) { … })` runs the body in a bubble
  whose fake clock advances only when every goroutine in the bubble is durably blocked;
  `synctest.Wait()` blocks until that point. Waits on channels, timers, and tickers created inside
  the bubble are durable, and a goroutine still blocked when the bubble returns fails the test with
  a deadlock report instead of a timeout arm. The gated-filesystem bubble is the worked example.

### Negative assertions

To assert that something did *not* happen, reach a positive barrier first — a signal, a parked
queue, or `synctest.Wait()` — then make the check without blocking. The write-lane test
(`TestStreamingIndex_StoreWriteLaneSerializesDownstreamWrites`) is the reference case: it waits
until the competing write is parked in the lane queue, and only then reads the concurrency counter.
A negative check with no barrier before it can pass by accident.

### Proving an event wake

Inside a bubble, act, call `synctest.Wait()`, and assert the outcome with `time.Since(start) == 0`.
Fake time does not advance while the root goroutine is inside `synctest.Wait()`, so a zero elapsed
time proves the wake came from an event, not a timer or a poll. The staging-buffer backpressure
bubbles (`TestStagingBuffer_BoundedBackoff` and its neighbours in `internal/ingest/parallel_test.go`)
use this shape.

### Pull-only state

Some state is a pull model with no push signal, such as `ProgressState`. Wait for it with
`testwait.Until`, and name at the call site why there is no signal to wait on. Do not add
production hooks just so a test can wait.

### Keep list

These waits stay real, each for a stated reason:

- `internal/filelock` (`flock_*.go`, `filelock_test.go`) — the holder is another process, so only a
  real lock poll observes it; the wait is deadline-bounded (`DefaultWait`).
- `internal/store/session_lock_test.go` — cross-process lock contention.
- `internal/store/claude_evidence_contention_test.go` — a real SQLite writer
  lock and a bounded timer exercise the evidence writer's busy wait and release.
- `internal/githooks/script_test.go` — the kernel reports `ETXTBSY` on a freshly written
  executable, and only a later retry observes it cleared; the pacing is kept, the bound is the
  test deadline.
- `internal/village/client_timing_test.go`, `internal/perf/perf_test.go` — simulated server latency
  is the subject under test.
- `internal/api/server.go` — a deliberate response flush delay in production.
- `cmd/peasant/cmd_play.go` — the hidden demo command; its pacing is the user-visible behavior.
- `cmd/peasant/ingest_progress_test.go` `TestHarvestInterruptMounted` — the subject is a real child
  process (its readiness text and its OS-level exit); the 10 ms poll pacing is kept, and the wait
  bounds come from the test deadline. It is not deleted or made cancellable; the harvest-interrupt
  entry keeps its pacing and takes the test-deadline bound.

### Real waits outside this policy

Two real waits are named here and otherwise untouched:

- `cmd/peasant/web_capabilities_matrix_test.go` `pollCapabilities` — waits on a real, detached
  `peasant web` child's HTTP route (30 s bound, 50 ms interval).
- `internal/e2e/village_procdeath_linux_test.go` — polls until the kernel reports the grandchild
  reaped (10 s bound, 50 ms interval).

### Simulated latency inside doubles

A sleep inside a double (for example a 10 ms write body) models duration; it is part of the
behavior the test exercises, not an event wait. Keep it.

### Fake-clock traps

1. Inside a bubble `time.Now()` starts at 2000-01-01 00:00 UTC. `MemFS` modification times use it,
   while OS files carry real mtimes, so a freshness or mtime test stays out of a bubble.
2. The fake clock advances only when *every* bubble goroutine is durably blocked. A spinning
   goroutine never blocks durably, so `synctest.Wait()` never returns — under `-timeout=0` an
   unbounded hang bounded only by the CI job budget. Put code in a bubble only when its waits block
   on channels or timers.
3. Only channels, timers, and tickers created inside the bubble block durably. Create buffers,
   gates, and contexts inside, and pass the inner `t.Context()`. A `select` that also watches a
   channel from outside the bubble is not durable.
4. Waiting on a `sync.Mutex`, a syscall, file I/O, or network I/O is not durable. A bubble has no
   network and no external process.
5. A package-level `sync.WaitGroup` cannot join a bubble.
6. Do not call `t.Run`, `t.Parallel`, or `t.Deadline` inside the bubble. Call `t.Parallel()` on the
   outer test first. `testwait` calls `t.Deadline()`, so it is not used in bubbles.
7. A goroutine still blocked when the bubble returns makes `synctest.Test` fail with a deadlock
   report; use that in place of a timeout arm.
8. While the root goroutine is inside `synctest.Wait()`, fake time does not advance, so
   `time.Since(start) == 0` after `Wait` proves the wake was an event, not a timer.

## Coverage map for the consolidation

The consolidation records every moved, deleted, retained, or deferred name in a
coverage map, closed against an inventory generated when the consolidation's
branch was cut:

- `internal/testkit/coveragemap` declares `Inventory` and `CoverageMap`, the destination
  closed set (`retained-in-place`, `moved:<file>`, `deleted:<rationale-ref>`,
  `followup:<task-id>`), strict loaders, and the validators.
- The inventory's `frozen_from` is the branch-point commit; the validator refuses
  anything that is not a commit-shaped value, so a plan-time inventory is not
  admissible.
- Every inventory name appears in the map exactly once, a `moved` target must
  exist, and a `deleted` or `followup` entry must name its rationale or task. An
  entry is written by the change that performs the move, in the same commit.

## Test performance: keeping `cmd/peasant` fast (and parallel)

`cmd/peasant` is the CLI integration package — each test stands up SQLite + the
cobra command tree + (sometimes) `httptest`/the filesystem. It is the slowest
package by far, so it is the one to watch. The suite was profiled and reduced
from **86.9s → 19.6s under `-race` (−77%, 4.4×)**. This section records what we
measured, why, and the rules that keep it fast.

### Measured progression (`go test -race ./cmd/peasant`)

| Stage | Time | Lever |
|-------|------|-------|
| baseline | **86.9s** | — |
| pool size | 55.1s | `store.Open` opened a fixed **10-connection** pool every call (sqlitex default), each re-parsing the 33-migration schema. Tests need **1** → `store.WithPoolSize` + `PEASANT_DB_POOL_SIZE`, set to `1` in `cmd/peasant`'s `TestMain`. |
| parallelize | 40.2s | The suite ran **fully serial** — tests isolated via process-global `t.Setenv(XDG_*)`, which forbids `t.Parallel()`. Replaced with per-invocation flag injection (below). |
| `$HOME` isolation | 30.1s | Tests resolved local default transcript stores instead of isolated fixtures. `TestMain` points `HOME`+`XDG_*` at a throwaway temp dir. |
| skip-migrate on golden copies | ~30s (store 22.4→20.7s) | `storetest.Open` copies a freshly-migrated golden DB, then re-ran the migration check on every copy → a skip option on the copy. Since removed: `store.Open` no longer migrates a store that holds data, so a golden copy opens current with no option. |
| deeper DI (creds/sync/state) | **19.6s** | The last serial cohort (push credentials/timing, redact file-writing) was blocked by *production* helpers reading env directly; made them override-aware. |

Other packages for reference (uncached `-race`): `internal/store` ~20–26s,
`internal/ingest` ~12s; most others 1–8s.

### How the time was profiled (reproduce before optimizing)

- **Per-test distribution + serial proof** — `go test -race -v ./cmd/peasant`,
  then sum the `--- PASS: … (Ns)` durations. **sum-of-per-test ≈ wall-clock ⇒
  the suite is serial** (no `t.Parallel`). This is how we proved parallelism was
  the lever, not "more shared setup".
- **`-race` multiplier** — same suite with and without `-race`: 16.8s → 86.9s
  (~5×). The race detector tax is real and unavoidable; it multiplies whatever
  base cost exists, so shrinking the base matters.
- **Where the base goes** — `go test -cpuprofile=cpu.prof ./cmd/peasant` +
  `go tool pprof -top -cum`. This is how we found `store.Open` = **38% of CPU**
  (within it: `sqlitex.NewPool` 20%, schema parse 27%, `sqlitemigration.Migrate`
  16%) and confirmed the 10-vs-1 connection cost (benchmarked: 0.8ms vs 5.8ms
  per open).
- **Default-path isolation** — compare a suspect test under a populated local
  home and an empty one. `TestFtueDiscover_EmptyOnMissingConfig` previously
  traversed local session history instead of testing the empty case it claimed
  to cover.

### Attributes of the slowest tests (what to avoid)

1. **Opening the store many times** under the default pool — the dominant
   per-test fixed cost. Use the golden DB (`storetest`) and a 1-connection pool.
2. **Process-global env isolation** (`t.Setenv("XDG_*", …)`) — correct but
   **forbids `t.Parallel()`**, forcing the whole package serial.
3. **Reading local user data** — any test that resolves a default path
   (`~/.claude`, `~/.local/share/peasant`) can walk local session history; this is
   slow, non-deterministic, and often not testing what the case claims.
4. **Real sleeps/backoff** — e.g. an HTTP client's retry backoff against a 500.
   Inject a zero/short backoff (the models test uses `bestiary.WithRetries(0)`:
   4.17s → 0.22s). When the subject instead waits for a concurrent condition, name
   a wake source or carry a deadline; see [Waiting in tests](#waiting-in-tests).

### The parallel-safe pattern (use this for new `cmd/peasant` tests)

Commands take their directories from **explicit flags**, not process env, so
tests inject per-invocation dirs and run concurrently:

- Persistent flags `--data-dir`, `--config-dir`, `--state-dir` override
  `XDG_{DATA,CONFIG,STATE}_HOME`; resolved via `defaults.Resolve*PathWith(...)`,
  `auth.LoadCredentialsFrom(...)`, `resolveOutputSyncDir(cmd)` — all fall back to
  env when unset (back-compat).
- The shared helper **`executeWithDataDir(t, sub, dir, args)`** (in
  `helpers_test.go`) runs a subcommand under a root carrying all three flags set
  to one `dir := t.TempDir()`. Each per-command helper delegates to it.
- `TestMain` (`main_test.go`) sets `PEASANT_DB_POOL_SIZE=1` and isolates
  `HOME`+`XDG_*` to a throwaway dir (via **`os.Setenv`, not `t.Setenv`**, so it
  does not mark tests non-parallel).

```go
func executeMetricsCmd(t *testing.T, dir string, args []string) (string, error) {
    return executeWithDataDir(t, BuildMetricsCommand(), dir, args)
}

func TestMetricsCompute_EmptyStore(t *testing.T) {
    t.Parallel()                 // <- the win; incompatible with t.Setenv
    dir := t.TempDir()
    out, err := executeMetricsCmd(t, dir, []string{"compute"})
    // ...
}
```

**Rules of thumb**
- `t.Parallel()` as the first line; **never** `t.Setenv` for path isolation —
  pass `dir` through `executeWithDataDir` instead.
- **Seed where the command reads**: compute seed paths with
  `defaults.ResolveDBFilePathWith(dir)` / `ResolveDataDirPathWith(dir)` (and
  `ResolveConfigDirPathWith(dir)` for credentials), so the seed and the command
  agree on `<dir>/peasant/...`.
- A test may stay serial only when it genuinely needs process-global state
  (e.g. mutating `os.Stdin`, or deliberately exercising real default-dir
  discovery). Document why in-file.

## Test memory: the staging-arena trap (and the `-race` OOM)

The full-stack E2E harness has a separate memory-sensitive path: the joined-hook
developer-state isolation guard fingerprints local files. It streams these files
through a 32 KiB buffer. Loading a multi-gigabyte local database with `os.ReadFile`
previously made the E2E test process grow with the database size; the race detector
amplified that allocation. `TestPathFingerprintBoundedMemory` checks this exact
shared helper with a 64 MiB sparse file and a 1 MiB allocation ceiling, including
content-only mutation and sandbox-exclusion cases. It runs without the `e2e` tag,
so the ordinary quality gate protects the full-stack harness from this regression.

Separately from time, the suite's **peak memory** was profiled after CI flakily
**OOM-SIGTERM'd** `go test -race ./...` (exit 143) on the small 2-core/7 GB
GitHub runner. The cause was a *single allocation*, and the lesson generalizes:
**a test binary's peak RSS is `concurrency × per-test footprint`, and `-race`
only matters once that footprint is already large.**

**Profiling result.** `cmd/peasant` and `internal/ingest` peaked **4–6 GB under `-race`**
(every other package <100 MB). `-alloc_space` pinned it: **99.6 % of allocation
was `ingest.NewStagingBuffer`** — the harvest/pipeline tests each allocated the
production **2 GiB** arena (`DefaultArenaSizeBytes`). With `t.Parallel` at
`GOMAXPROCS=2`, two live 2 GiB arenas ≈ 4 GiB; on a 4-vcpu runner ≈ 8 GiB.

**Regression coverage.** Ordinary tests use a 64 MiB arena. The `cmd/peasant` and
`internal/api` test binaries set `PEASANT_INGEST_ARENA_BYTES` in `TestMain`.
The `internal/e2e` binary sets it if unset and passes it to CLI children.
`internal/ingest` and every other package do not set this environment variable
in `TestMain`. The ingest tests inject the size per pipeline instead.
The earlier result was `cmd/peasant -race` 2173–6267 MB →
**240 MB**, `ingest` 6185 → **274 MB**. The memory result stands; the time claim
that followed it did not. The ~26s once stated here was stale: at the point the
race/no-race partition landed, a full `make check -race` on a 32-thread box
measured **26m23.8s** for the race pass, **30.4s** for the no-race pass, and
**14.6s** of pre-test steps (calibration L=0.96). The gate prints the current
wall on every run, so read that output rather than a figure fixed here — the
suite is still being optimised, and a hardcoded number ages. Whether a 2-vcpu
runner can hold the per-PR job is a separate CI question and is not settled by
this paragraph.

### Rules for a test that runs the ingest pipeline

- In `internal/ingest` external tests, use `newTestPipeline` from
  `test_options_helpers_test.go`. It injects `testIngestArenaBytes`.
- In white-box tests, pass `WithArenaSizeBytes(testIngestArenaBytes)`. The
  white-box constant lives in `test_options_helpers_internal_test.go`.
  In other packages, such as `internal/store` and `internal/push`, pass
  `ingest.WithArenaSizeBytes(...)`. Use 64 MiB unless the test needs more, and
  say why if it does.
- Do not call `ingest.NewPipeline` in a test without a bounded arena. Pass the
  option inline, not in a slice variable. The
  `ingest-test-arena` and `ingest-package-test-arena` rules in
  `ast-grep/ingest-test-arena.yml` run in `make check`. See that file for the
  exemptions and their reasons. The rule is a lint, not a proof: it cannot see
  a pipeline built through a wrapper in another package.
- A test that deliberately checks the production default, such as
  `TestStagingArenaSizeKeepsTheEnvironmentDefault`, must not run a pipeline at
  that size.

Measurement harnesses use the production-sized arena: the opt-in
import-profiler harness in `internal/ingest`, and `cmd/skip-budget`. They
measure production-scale staging, not test-sized runs.

A fresh process may leave the 2 GiB arena's untouched pages non-resident.
Inside a long test binary, Go zeroes recycled heap on reuse, which makes those
pages resident. A test can pass alone at about 300 MB yet add about 2 GB per
pipeline run in the full binary. In [issue #1115](https://github.com/peasant-labs/peasant/issues/1115),
`TestManagedMetricsDurationRoundtrip` added 4.08 GB in a serial run. The full
ingest binary's peak fell from 6,402,308 kB to 1,773,228 kB after the fix.
At `-test.parallel=1`, the fixed binary peaked at 769,780 kB.

### How memory was profiled (different tools than time)

- **Peak RSS** — sample `/proc/<pid>/VmHWM` of the test binary. **Not**
  `-memprofile`: it sees only the live Go heap (12 MB here at end — the arenas
  are freed by then), missing the transient/`-race`-shadow pages. `go help
  testflag` even notes `-benchmem` does not count C/off-heap allocations.
- **Pin `GOMAXPROCS` to the target runner's core count.** Peak RSS scales with
  `t.Parallel` concurrency (defaults to `GOMAXPROCS`), so an unpinned dev box
  (many cores) wildly overstates it. We measured at `=2` and `=4`.
- **Attribute it** with `-memprofile` + `go tool pprof -alloc_space -top` (names
  the dominant allocator). `GOMEMLIMIT` could *not* reclaim the 4 GB — it is
  *live* during the run (the arena is in use), not garbage.
- To find the test responsible for a peak, run the test binary with
  `-test.parallel=1 -test.v=test2json`. Sample `/proc/<pid>/status` `VmRSS`
  every 50 ms and attribute each new peak to the test running at that moment.
  Then run that test with `-memprofile` and inspect allocation totals with
  `go tool pprof -sample_index=alloc_space -top`. The allocation profile names
  the allocator; it does not measure the resident pages.
- A counterintuitive tell we chased down: `-race` sometimes showed *less* peak
  than no-race for `cmd/peasant`, because `-race` serializes execution so fewer
  2 GiB arenas overlap at the peak instant (a 2.2–6.3 GB run-to-run swing).

**Rule.** An ordinary test that drives the ingest pipeline — or any production code that
pre-allocates a large buffer/pool sized for *throughput* — must inject a
**test-sized** value, not the production default. Use Go's `-memprofile` and
`pprof` commands above when investigating a regression locally; do not commit
machine-specific profiling captures.

### Test env-var overrides

The pool and arena knobs are **production** config env vars. Some test binaries
set them in `TestMain` with `os.Setenv`, which does not mark tests non-parallel.
The production code reads the same values, so there is **no test-only code
path**. Both fall back to the production default when unset.

| Env var | Constant | Production default | Test value | Why |
|---------|----------|--------------------|------------|-----|
| `PEASANT_DB_POOL_SIZE` | `store.EnvPoolSize` | `10` (`store.DefaultPoolSize`) | `1` cmd/peasant · `2` store | Avoid the default 10-connection pool (each re-parsing the schema) per `store.Open`. `internal/store` uses **2**, not 1 — pool=1 deadlocks its tests that take a 2nd connection while holding the 1st. |
| `PEASANT_INGEST_ARENA_BYTES` | `ingest.EnvArenaSizeBytes` | 2 GiB (`ingest.DefaultArenaSizeBytes`) | 64 MiB in `cmd/peasant` and `internal/api`; `internal/e2e` defaults to 64 MiB when unset; `internal/ingest`: n/a (injected per pipeline) | Avoid allocating the 2 GiB staging arena per pipeline run (the `-race` OOM). |
| `PEASANT_STORETEST_TMPDIR` | `storetest.EnvStoretestTmpDir` | (unset → `t.TempDir()` copies) | (unset) | Opt-in: route golden copies through a managed root (e.g. a macOS hdiutil RAM disk) with per-process shelves and dead-owner sweeping. `TMPDIR` already routes the default copies — `t.TempDir()` and `os.MkdirTemp("")` resolve through `os.TempDir()`, so `TMPDIR` alone moves every default copy. This override **additionally** scopes cleanup to storetest-owned `pid-*` shelves: they sit under a per-user, scheme-versioned managed root and a dead-owner sweep reclaims them on first use. The default `t.TempDir()` showed no measured copy-speed difference (the copy micro-measurement: 100 copies 36.6 ms vs 44.8 ms tmpfs — noise). |

Set in `cmd/peasant/main_test.go` (`PEASANT_DB_POOL_SIZE=1`, arena),
`internal/store/store_test.go` (`PEASANT_DB_POOL_SIZE=2`),
`internal/api/main_test.go` (arena), and `internal/e2e/main_test.go` (arena
default). The resolvers (`store.resolvePoolSize`,
`ingest.resolveArenaSizeBytes`) take the env override only when it parses as a
positive integer, else the default.

The golden-template cache stamp keys on the schema version and a fingerprint of
the migration SQL. Connection pragmas, the salt-table DDL, and the Go-driven
migration phase (`schema_v23.go`) are outside that fingerprint, so after editing
one of them on a branch, delete `.testcache/` (or bump `cacheScheme` in the
helper) to keep a stale template from being reused.

## Go WebSocket E2E (verified)

The project uses `github.com/coder/websocket` for Go E2E tests. Tests stand up a real `Hub` +
`httptest.Server`, connect via WebSocket, subscribe using `ChannelSubscription` structs, and
assert on the JSON payloads.

```go
// E2E test pattern — see internal/api/websocket_e2e_test.go for real examples
func TestHub_E2E_WebSocket(t *testing.T) {
    provider := &mockDataProvider{ /* ... */ }

    hub := NewHub(provider)
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    go hub.Run(ctx)

    server := httptest.NewServer(http.HandlerFunc(hub.HandleUpgrade))
    defer server.Close()

    // Connect via WebSocket
    wsURL := "ws://" + server.Listener.Addr().String()
    conn, _, err := websocket.Dial(ctx, wsURL, nil)
    require.NoError(t, err)
    defer conn.CloseNow()

    // Read "connected" message
    _, data, _ := conn.Read(ctx)

    // Subscribe using ChannelSubscription (typed struct, not bare channel name)
    conn.Write(ctx, websocket.MessageText, mustJSON(ClientMessage{
        Type: MsgSubscribe,
        Channels: []ChannelSubscription{
            {Topic: TopicQuality},
            {Topic: TopicAnnotations, Axis: AxisSession, ID: "session-123"},
        },
    }))
    _, data, _ = conn.Read(ctx)
    // Verify snapshot payload
}
```

Existing E2E tests in `internal/api/websocket_e2e_test.go`:
- `TestValidateSubscription` — fixture-driven cases loaded through the public schema module's `LoadAnnotationFixtures`
- `TestHub_Quality_EffectiveAnnotations` — quality channel round-trip asserting `effectiveAnnotations` wire format
- `TestHub_Annotations_InvalidSubscription` — error path for missing axis/id

## Committed fixture meta-tests (`make check`)

`internal/e2e/testdata/` holds synthetic, scrubbed transcript fixtures for Claude,
Codex, and Cursor. They are not copied from developer environments or user
transcripts. Each harness directory carries a `fixture-index.yaml` that declares
sessions, scrub pins, and (where applicable) slug-decode expectations.
Adding a new harness fixture is **data-first**: commit bytes + index YAML; the
generic meta-tests pick it up without new assertion helpers.

These tests are **untagged** — they run in `make check` on every build:

| Test | What it guards |
|------|----------------|
| `TestFixture_NoSecrets` | No tokens, emails, or non-synthetic home paths in any committed fixture file |
| `TestNoSecretsGate_DetectsKnownSecrets` | The no-secrets patterns are not vacuous |
| `TestFixture_StructureSanity` | Each `fixture-index.yaml` is complete; declared session files exist and match harness-specific shape pins |
| `TestFixtureIndex_CoverageFloors` | All three harnesses (`claude-code`, `codex`, `cursor`) and declared session kinds are represented |
| `TestFixture_SlugDecodeInvariants` | `fixture-index.yaml` `slug:` pins match `DecodeClaudeSlug` / `DecodeCursorSlug` |
| `TestFixture_CursorDiscover` | `CursorAdapter.Discover` on committed fixture bytes finds both sessions |
| `TestFixture_CursorIndexer` | Root session indexes with `tool_use` child entries |
| `TestFixture_MaximumDifferential` | Claude fixture: Standard leaves the code block in place and redacts inside it; Maximum additionally anonymizes the pinned identifier |

```bash
go test -race ./internal/e2e/ -run TestFixture   # all fixture meta-tests
```

**Cursor fixture note:** `cursor-fixture/` is covered by the meta-tests above
(including ingest bridge tests on committed bytes). It is also ingested in the
podman skip-gate harness (`make e2e`) alongside claude and codex. Provenance and
edit checklists: [`docs/e2e-fixture.md`](docs/e2e-fixture.md).

Harness-specific parsing (slug variants, tool-name casing, malformed-line skip)
stays in `internal/ingest` tests — not here.

## Cross-repo contract tests + gate-faithful expectations

When you change behavior that crosses the Peasant ↔
`github.com/peasant-labs/schema` ↔ Village contract (see
[`AGENTS.md`](AGENTS.md#data-and-contract-invariants)),
the tests must match the **system's real policy** and **couple the two repos** so they
can't drift. Lessons from prior end-to-end regressions:

- **Pin expectations to the gate, never fabricate data to hit a number.** The skip-gate
  e2e expects `push#1 == ExpectedPushTranscriptCount` (claude + codex = 4), **not** the
  ingest total (6): two cursor fixtures carry no `model`, so the client `ErrNoModel`
  gate correctly **holds** them. Giving them a placeholder model to force a "6" would
  *circumvent* the very gate the test should prove. Encode gate semantics in a **named
  constant** in `internal/e2e/fixture.go`, and **assert the held sessions are held for
  the right reason** (`assertCursorSessionsHeldForNoModel` checks the no-model error),
  not merely that the count dropped.

- **Couple cross-repo assertions on the error body, not just the status.** Two different
  rejections can share a status: the secret-scan 422 (`scanner.FormatScanErrors`) and a
  schema/enum 422 are both `422`. A peasant verdict that asserts only `http_status: 422`
  cannot tell them apart, so a regression that returns the *wrong* 422 still passes. Pin
  the peasant verdict's `error_contains` to the **exact** body string the village
  returns (e.g. `"value must be one of"`) — that one string is what keeps the producer
  test and the server behavior from drifting apart.

- **Don't `t.Skip` the safety net.** A test that `t.Skip`s when its validator/dependency
  is absent **self-disables exactly when the protection is gone**, and the skip reads as
  green. If the dependency is expected to exist in the test env (e.g. a `go:embed`-backed
  OpenAPI validator), `t.Fatal`/fail-closed instead, so a misconfiguration fails loudly.

- **Prove the test goes RED on the pre-fix tree.** An assertion can guard a *different*
  invariant than the bug you think it covers. (`assertAllSessionsHaveMetrics` guards
  "ingested ⇒ has metrics" — a real invariant, but the cursor sessions *did* get metrics;
  they were held later by the client `ErrNoModel` gate, so that assertion would **not**
  go red on a revert. The real regression guard was the `push#1` count + the held-reason
  assertion.) Revert the fix locally and confirm the new test fails before trusting it.

- **Reuse the existing fixture structure.** Add new expected values as named constants in
  `internal/e2e/fixture.go` / `fixture-index.yaml`; the generic meta-tests pick them up
  without new assertion helpers. Do not inline literals across test files.

## The publish-verdict corpus is canonical

The public `github.com/peasant-labs/schema` module embeds the single canonical
publish-verdict corpus and exposes it through `LoadPublishVerdictFixtures`. Each
case carries the request body, acceptance verdict, and the pinned error substring
for rejections. The module's own gates prove parity between generated and runtime
validation. Peasant's skip-gate end-to-end test consumes named cases through
`CaseByName`; it does not maintain a second copy.

Add or change a publish-validation case in the schema repository, run that
module's contract gates, publish a new module tag, and then update Peasant's exact
module pin. Do not hand-roll inline accept/reject tables or copy the corpus into
this repository, because either approach can drift from the validator Village
serves.

## Full-stack e2e (verified)

`internal/e2e/` also contains a **podman** harness, build-tagged `e2e`
(so it is OUT of `make check`). It provisions Postgres + RustFS (S3) + the **real
village `./cmd/server`** subprocess and drives the **real peasant CLI** in a
throwaway sandbox under `<resolved XDG_STATE_HOME>/peasant/test/e2e/<ts>` (the
real `~/.claude`, `~/.codex`, and `~/.local/share/peasant` are never touched —
that is asserted).

```bash
make e2e     # asserted: TestSkipGateE2E + TestPullRoundTripE2E + TestHarnessRefreshE2E
make demo    # TestSkipGateDemo only — unasserted, verbose ("watch it happen")
```

What `TestSkipGateE2E` proves end-to-end (claude + codex + cursor fixtures):
- ingest committed fixtures → `peasant annotate create` → `peasant village push`
  #1 publishes the full ingested batch + system annotations (K derived from the
  real ingest COMPUTE output, not hardcoded) → push #2 hits the server-manifest
  skip-gate → supersede one locally → push retracts the superseded annotation;
- **village-scan**: a DIRECT multipart `POST /api/v1/transcripts/publish` (bypassing
  the client's redaction so the check isn't vacuous) with a planted secret → **422**
  whose body is `scanner.FormatScanErrors`; a clean publish → 2xx.

`TestPullRoundTripE2E` (same tag, same prereqs) exercises auth-gated village pull,
annotations sync, and the pollution gate — see [`docs/e2e.md`](docs/e2e.md).

`TestHarnessRefreshE2E` seeds both Postgres and the object store, refreshes the harness-owned
warm stack, and proves the restarted Village can publish again with its
migration-owned license and governance-event reference rows intact.

Prerequisites:
- **podman** on `PATH` (the harness `t.Skip`s with guidance if absent);
- a **village checkout** providing `./cmd/server` + `./cmd/village-setup-demo` (a
  separate Go module, run as subprocess binaries);
- network access to pull the `quay.io/peasant-labs/postgres` and
  `ghcr.io/rustfs/rustfs` image (S3 operations use the in-process S3
  client).

Environment overrides:
- `VILLAGE_REPO` — village checkout (auto-discovered sibling checkout, or set
  explicitly; must provide `backend/cmd/server` and `backend/cmd/village-setup-demo`);
- `VILLAGE_BACKEND_DIR` — direct path to the village `backend/` module when layout differs;
- `VILLAGE_BIN` + `SETUP_DEMO_BIN` — pre-built binaries to skip the in-harness
  build (the checkout is still needed for the village-scan contract fixtures).

Full flow, sandbox/guards, env overrides, and fixture provenance:
[`docs/e2e.md`](docs/e2e.md) and [`docs/e2e-fixture.md`](docs/e2e-fixture.md).

## Guided TUI screenshot harness (manual prototype)

The repository contains an opt-in, manually invoked harness for visual review of the mounted
guided setup UI. It exercises the real production paths without replacing them with screenshot-only
test doubles: `settings.Flow` renders the guided settings sections, and `kickstart.Program` mounts
the selection states. The harness is a prototype, not an exhaustive terminal-page harness yet.

The capture source is the strict synthetic fixture at
`cmd/peasant-guided-screenshots/testdata/captures.yaml`. It supplies only scrubbed project and
session-shaped values, and the harness creates isolated temporary config files before mounting the
models. The loader rejects unknown fields, trailing YAML documents, duplicate or missing matrix
entries, and changed count declarations before any PNG is published. No local config, transcript,
repository, credential, or other user data is read into the evidence.

This harness is outside the default tests and builds. All command and test files are guarded by the
opt-in `guided_screenshots` build tag, so `go test ./...`, normal `go build`/`make build`, and the
production Peasant binary do not compile or run it. The lint step of `make check` discovers and vets
opt-in tagged packages, including this harness, but does not run their tests.

### Running the harness

Run the fixture and mounted-render tests explicitly:

```bash
make guided-screenshots-test
```

To generate PNG evidence, enter the Nix development shell first. It provides the `freeze` executable
through the `charm-freeze` package:

```bash
nix develop
make guided-screenshots
```

The normal capture requires a clean Peasant worktree so its directory name identifies the committed
source revision. During harness development, an intentionally disposable capture may be generated
from uncommitted changes with:

```bash
go run -tags=guided_screenshots ./cmd/peasant-guided-screenshots --allow-dirty
```

Dirty captures use a `-dirty` suffix in their directory name and must not be treated as commit
evidence. The command prints each output path and fails closed if the fixture, mounted render,
Freeze invocation, or PNG dimension check fails.

### Contact sheets and evidence review

The harness publishes these contact sheets under the commit-derived directory
`out/test/screenshots/peasant-guided-final-<commit>/`:

| File | PNG dimensions | Contents |
|------|----------------|----------|
| `guided-dark.png` | `1800x3980` | The seven guided sections in the dark theme: auto-ingest, publication, auto-publish, privacy, license, destination, and retention. Each section includes `80x24` and `120x40` terminal renders. |
| `guided-light.png` | `1800x3980` | The same guided sections and terminal sizes in the light theme. |
| `selection.png` | `1800x11170` | The mounted selection view, including search, project/branch/session previews, and origin filtering. |
| `push.png` | `1800x7900` | The mounted publication wizard: start, selection, transcript preview, consent, receipt, and the keyboard help card. |
| `ingest-progress.png` | `1800x7000` | Local import progress in kickstart and inline harvest, including candidates, unknown totals, queued writer work, and cancellation. Every state includes both themes and both terminal sizes. |
| `ingest-completion.png` | `1800x7000` | Local import completion with the refresh census, unavailable census, actionable warnings, and scrolled next steps. Every state includes both themes and both terminal sizes. |
| `pull-progress.png` | `1800x3600` | The bulk collective-pull progress bar: running, canceling, and canceled. Every state includes both themes and both terminal sizes. |
| `discovery-progress.png` | `1800x3600` | The inline kickstart discovery spinner: mid-run and completed file counts with required re-reads, plus a phase-only adapter. Every state includes both themes and both terminal sizes. |
| `upgrade-progress.png` | `1800x15000` | Store upgrade plans, running steps, and terminal outcomes before, between, during, and after steps. Every state includes both themes and both terminal sizes. |
| `setup-dark.png` | `1800x9000` | The setup `peasant kickstart` opens, in the dark theme: first page, browser page, the three steps, log in, sessions, list, import and last page. Each state includes `80x24` and `120x40`. |
| `setup-light.png` | `1800x9000` | The same setup states and terminal sizes in the light theme. |

The selection fixture contains synthetic sessions across multiple harnesses. One session is marked as
already ingested. One carries scrubbed transcript turns in the store. One carries a scrubbed harness
transcript that the harness wrote and the store does not hold. Its states exercise the mounted
hierarchy, global search, grouped repository and branch context, the stored session transcript
preview, and the preview of a session that Peasant has not imported yet, without depending on a
developer's repository or session history. The guided matrix contains 28 captures: seven sections x
two themes x two terminal sizes. The pull-progress matrix contains 12 captures: three states
(running, canceling, canceled) x two themes x two terminal sizes, mounted from the real
`pullprogress.Model` over scrubbed synthetic counts.

The generated directory is local evidence and is ignored by git at `/out/test/screenshots/`; do not
commit the PNGs. Manually inspect every sheet after generation. Review both themes, both
terminal sizes, every guided section, and every selection state for clipped or overlapping content,
full-line styling, heading-first guidance, readable privacy before/after rows, usable selection
search, cursor-aligned project/branch/session previews, and blank or stale-looking panels. A passing
command proves fixture coverage and image dimensions; it does not replace this visual review.

Kickstart keeps nonfatal import warnings separate from error counts. Its completion view retains
the full session/location, reason, and remediation, sanitizes terminal controls, and keeps paging
and exit controls visible. The retained legacy receipt labels warning history across setup attempts;
an earlier warning may already be resolved. The CLI integration tests use synthetic native files
and a temporary SQLite store to prove the real runner forwards refusals without rewriting last-good
data; the screenshot harness proves the mounted presentation, not production-source discovery.

## TypeScript unit tests (verified)

TypeScript tests use Vitest and import from the same annotation fixture file (`web/src/test/fixtures/annotations.ts`):

```typescript
// web/src/types/messages.test.ts — subscription type system
import { subscriptionKey, acceptSubscription, subscribe, ChannelTopic } from './messages';

describe('subscriptionKey', () => {
  it('annotations key includes axis and id', () => {
    const sub = subscribe.annotations('session', 'sess-1');
    expect(subscriptionKey(sub)).toBe('annotations:session:sess-1');
  });
});

// web/src/lib/quality/types.test.ts — label derivation from annotation fixtures
import { HUMAN_OUTCOME_RESOLVED, AGENT_OUTCOME_RESOLVED } from '@/test/fixtures/annotations';
import { deriveLabels } from './types';

describe('deriveLabels', () => {
  it('extracts human label from annotations', () => {
    const { humanLabel } = deriveLabels([HUMAN_OUTCOME_RESOLVED]);
    expect(humanLabel).toBe('positive');
  });
});
```

Existing TypeScript test files:
- `web/src/types/messages.test.ts` — 25 tests: `subscriptionKey` (8), `subscribe` factory (8), `acceptSubscription` visitor dispatch (9)
- `web/src/lib/quality/types.test.ts` — 22 tests: `outcomeValueToLabel` (4), `deriveLabels` (9), `resolveOutcome` (8)

## Playwright/Puppeteer browser automation (unverified)

Prerequisites: `pnpm dlx playwright install` (or equivalent). No `web/e2e/` directory exists yet.

### Shell invocation

```bash
# Start server
./peasant web start --port 9999 --no-browser &
sleep 2

# Run Playwright tests (assumes web/e2e/ test directory)
pnpm dlx playwright test web/e2e/

# Screenshot-based comparison
pnpm dlx playwright screenshot http://localhost:9999/ screenshots/dashboard.png
pnpm dlx playwright screenshot http://localhost:9999/sessions screenshots/sessions.png
pnpm dlx playwright screenshot "http://localhost:9999/sessions/detail?id=SOME_ID" screenshots/detail.png

./peasant web stop --port 9999
```

### Example test patterns

These tests assume `data-testid` attributes exist on the frontend components. The actual
selectors will need to be verified against the Next.js source in `web/src/`.

```typescript
import { test, expect } from '@playwright/test';

test('dashboard loads real data via WebSocket', async ({ page }) => {
  await page.goto('http://localhost:9999/');
  // KPIs should populate from WS within 5s (ServerBroadcastTick)
  await expect(page.locator('[data-testid="total-sessions"]')).not.toHaveText('0', { timeout: 10_000 });
});

test('session detail shows trajectory', async ({ page }) => {
  await page.goto('http://localhost:9999/sessions');
  // Click first session
  await page.locator('tr').nth(1).click();
  // Trajectory timeline should render
  await expect(page.locator('[data-testid="transcript-timeline"]')).toBeVisible({ timeout: 10_000 });
});

test('quality scatter charts have colored points', async ({ page }) => {
  await page.goto('http://localhost:9999/');
  // Charts should have visible dots (not all default color)
  const dots = page.locator('.recharts-dot');
  await expect(dots.first()).toBeVisible({ timeout: 10_000 });
});
```

### What needs to happen first

1. Add `data-testid` attributes to key frontend components (KPI cards, chart containers,
   transcript timeline, session table rows)
2. Create `web/e2e/` directory with Playwright config
3. Verify the selectors against the actual DOM structure
4. Decide whether to run against real data or mock data (use `--mock-data-store` flags)
