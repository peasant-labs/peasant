# Harness drift check

`cmd/harness-test` is a separate binary (not a `peasant` subcommand) that checks
whether a released harness version still ingests through the production
adapter. It owns a committed registry, a corpus per supported harness and a
canary declaration per harness, and runs the same store-free lane locally and
in CI.

## Data

- `internal/harnesscheck/registry.yaml` — one record per supported harness:
  `minimum_supported`, `validated_through`, `release_source` and `evidence`.
  A `source: seed` record records a person's reading; `source: verdict` records
  the lane run that proved it.
- `internal/harnesscheck/corpus/<harness>/fixture-index.yaml` — one row per
  fixture: stable id, harness, `capture_version`, `source` and, for a history
  fixture, its `privacy_pass`. Fixture bytes live beside the index under the
  fixture id directory.
- `internal/harnesscheck/canaries/<harness>/canary.yaml` — the canary script,
  its `required_features` (the job completion predicate) and `budget`.

## Commands

```sh
harness-test check --harness <id> --control --corpus-only
harness-test check --harness <id> --version <v> [--canary] # full run in a container (--canary explicit; default full)
harness-test corpus add --harness <id> --session <path> --capture-version <v> \
  --substitute "<name>" --reviewed-by <handle>             # re-record a redacted fixture
harness-test releases [--json]
harness-test watch [--force-all] [--json]
harness-test lane-run --harness <id> --version <v> --work-root <dir> \
  --image-digest <sha256:...> [--control-version <v>] [--corpus-fs <dir>] [--corpus-only]
                                # --control-version is required for a full run
harness-test report --verdict <path>... --run-url <url> [--repo <owner/name>]
```

Exit statuses of `check` and `lane-run` distinguish the four run names:
`0` passed, `2` drift, `3` defect, `4` infrastructure, `1` runtime error.

## Pass bar and filing rule

A release is validated only when every corpus session ingests without error,
no unclassified record kind appears, and every key marked `represented` in the
generated declarations (`internal/ingest/record_kinds.yaml`) is observed in at
least one corpus session. Coverage is never lowered at runtime; it is compared
per record-key context.

A completed assertion whose result is a corpus failure, `fail/fail`, or
`fail/pass` files one defect issue. A completed canary assertion that is
`pass/fail` files one drift issue. A `no_result` job contributes no result and
its assertions are `not_run`. At most one open issue exists per harness per
class; a passing verdict closes every open issue for the harness and opens one
bump pull request changing only the registry record's `validated_through` and
`evidence`. Nothing merges, approves or writes the default branch.

## Canary credentials

The reporter authenticates with `secrets.HARNESS_DRIFT_TOKEN`, a fine-grained
repository token with issues, pull-request and contents write access; every
workflow job keeps the default token read-only and the reporter never merges,
approves or writes the default branch.

The scheduled workflow's canary jobs read
`secrets.HARNESS_CANARY_ANTHROPIC_API_KEY` and
`secrets.HARNESS_CANARY_OPENAI_API_KEY`. Which account owns that spend and how
the secret is rotated is an open ownership decision: the scheduled workflow stays
idle until the repository variable `HARNESS_DRIFT_CANARY_READY` is set to
`true` after that decision is recorded. A manual `workflow_dispatch` runs the
workflow directly. An absent secret leaves the canary jobs `no_result` and files
nothing (`infrastructure`).
