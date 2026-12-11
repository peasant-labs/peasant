# Bestiary integration

[`bestiary`](https://github.com/dayvidpham/bestiary) (`github.com/dayvidpham/bestiary`) is the
external Go module that owns the canonical registry of AI **coding tools / harnesses**
(`bestiary.Harnesses()`), model **providers**, and model reference data. Peasant depends on it so
that harness, provider, and model identifiers have a single source of truth shared across tools,
rather than peasant maintaining its own.

## Harness — the central type

`bestiary.Harness` is a `type Harness string` enum identifying the coding tool driving a
session. Peasant re-exports it as a **type alias** so the canonical type travels unchanged
through the codebase:

```
bestiary.Harness
   └── schema (module):   type Harness = bestiary.Harness        (+ Harness* consts, Harnesses(), HarnessJSONSchema())
         └── internal/defaults:  type Harness = schema.Harness   (+ re-exported consts, AllHarnesses, Harnesses, LegacyHarness*)
               └── internal/ingest:  type Harness = schema.Harness (+ re-exported consts)
```

Because `schema.Harness` is an **alias**, not a defined type, it cannot carry its own methods
(this is the constraint behind the OpenAPI decision below) and there is no peasant-side
`NewHarness` constructor.

### Known harnesses, declared support, and this build

These sets describe different properties. The block below is a snapshot; a test
compares its membership with the owners:

<!-- harness-sets:begin -->
known: claude-code, gemini-cli, codex, opencode, cursor, antigravity, strike, pi, grok-build, devin-desktop, cline, kiro, kiro-cli, kiro-crew, antigravity-cli, antigravity-ide
declared: claude-code, gemini-cli, codex, opencode, cursor, strike, pi, antigravity-cli
harvestable: claude-code, codex, opencode, cursor, strike, pi, antigravity-cli
layout-only: grok-build, devin-desktop, cline, kiro, kiro-cli, kiro-crew, antigravity-ide
archived: gemini-cli, antigravity
<!-- harness-sets:end -->

The known set comes from `bestiary.Harnesses()` through `schema.Harnesses()`;
`schema.AllHarnesses` owns the declared set. The adapter registry owns what this
build can harvest. Layout-only combines the layout registry with that adapter
registry: a harness is in it when it has a layout but no adapter.
`bestiary.ArchivedHarnesses()` owns the archived set: known values kept so that
sessions and records which already carry them stay valid, with no current
product behind them. Do not restate the membership elsewhere.

`gemini-cli` is archived: retained for history, never removed. It was replaced
by the Antigravity products; this build refuses it by name and no adapter is
planned. It stays known and declared for wire compatibility with existing
sessions; stored rows are not rewritten.

`antigravity` is archived, and its removal is planned. It named the Antigravity
products as one harness before the command-line agent and the desktop
application got their own values, `antigravity-cli` and `antigravity-ide`. It
stays known, and the stored harness CHECK keeps it, so anything that already
carries it stays valid. The conditions and the window for removing it are
tracked in [peasant-labs/schema#232](https://github.com/peasant-labs/schema/issues/232).

The two Antigravity products are separate harness values because they ship and
evolve separately, so a session keeps the product that produced it, even though
the two applications share one conversation index schema. `antigravity-cli`
keeps its sessions under `~/.gemini/antigravity-cli` and has an adapter;
`antigravity-ide` keeps its sessions under its own root, has a layout (see
[`harness-layouts/antigravity.md`](harness-layouts/antigravity.md)), and has no
adapter. The evidence and the decision are in
[peasant-labs/polyrepo#77](https://github.com/peasant-labs/polyrepo/issues/77).

Being known makes a value a legal wire value and lets the CLI refuse it by
name; it does not make it harvestable, and it stores nothing. A known value may
have neither an adapter nor a layout.

`peasant layout` is not ingestion. It records roots, shape, and metadata only —
never transcript text — and it writes no session, no database row, and no wire
value. A layout tool is its own harness value only when no existing harness
ingests that product; otherwise it is another store of a product that already
has one (see [`harness-layouts/README.md`](harness-layouts/README.md)). Inside a
harness Peasant does ingest, a record its adapter cannot interpret is retained
as unknown evidence and marks that session partial (`diagnostics.partial`);
layout capture does not do that work for anyone. Observing a layout does not
promote a tool: promotion is a bestiary declaration, then a schema declaration
and tag, then an adapter, fixtures, and a version.


## Models & providers

`peasant models` uses bestiary for model reference data instead of a hand-rolled models.dev
fetcher:

- `internal/ingest/models_bestiary.go` — pure adapter (`ModelFromBestiary` / `ModelsFromBestiary`),
  preserve-if-present `LastSynced`.
- `cmd/peasant/cmd_models.go` — a `ModelFetcher` injection seam; provider `IsKnown()` guard before
  fetch; on `*bestiary.ErrAPIUnavailable` falls back to `bestiary.StaticModels()` (exit 0 + a
  stderr warning naming the snapshot vintage); context cancellation propagates non-zero (no fallback).
- `bestiary.Provider` (Anthropic/OpenAI/Google) keys model data; peasant does not alias it the way
  it aliases `Harness`.

## Wire-value migration (claude → claude-code, gemini → gemini-cli)

The bestiary identifiers renamed the two harnesses peasant already supported:

| Old (pre-bestiary) | New (canonical) |
|--------------------|-----------------|
| `claude`           | `claude-code`   |
| `gemini`           | `gemini-cli`    |
| `opencode`, `codex` | unchanged       |

These flow end-to-end through the DB (`model_harness` column), the JSON/OpenAPI surfaces, config,
and the CLI. The DB rename is done by migration **V33** (`internal/store/schema_v33.go`), which is
gated by a TTY consent prompt + `.bak` backup on existing user databases
(`internal/store/migration_consent.go`).

## Deprecation and compatibility

Peasant accepts the old identifiers only to give a clear migration error, never to silently map
them.

| Surface | Behavior |
|---------|----------|
| CLI `--source-harness` | Legacy `claude`/`gemini` → "renamed to X, rerun with X"; the `defaults.LegacyHarnessClaude`/`LegacyHarnessGemini` constants exist solely for this (`resolveHarnessFlag`, `cmd/peasant/cmd_harvest.go`). |
| config YAML | Deprecated keys are **rejected with remediation, never silently mapped**: `sources.claude:` (→ `claude-code:`) and `selection.providers:` (→ `selection.harnesses:`). Implemented via `Deprecated*` capture fields + `validate()` in `internal/config/config.go`. |
| CLI + adapters | Every known harness is recognized; `antigravity-cli`, `claude-code`, `codex`, `cursor`, `opencode`, `pi`, and `strike` are ingested. Layout-only harnesses, including `antigravity-ide`, have no adapter; `gemini-cli` is declared and archived; `antigravity` is archived. See the [roster](#known-harnesses-declared-support-and-this-build). |

## OpenAPI enum exposure

Because `schema.Harness` is an alias, it cannot implement swaggest's `Exposer` interface
(`JSONSchema()`) the way the sibling local enums (`Visibility`, `Role`, `SourceFormat`, …) do.
So the Harness enum is injected into the generated OpenAPI specs by an `InterceptSchema`
reflector hook:

- `openapi/harness_schema.go` (in the `github.com/peasant-labs/schema` module) — `registerHarnessSchema(r)` injects `schema.HarnessJSONSchema()`.
- Wired into every reflector that needs it: `village.go`, `peasantlocal.go`, `shared.go`.
- Guarded by that module's `openapi/harness_enum_test.go` (asserts the enum actually lands in the specs).

The schema module's tests assert that the enum is present in generated specifications. Any new
reflector must register the same schema hook so it cannot silently omit the enum.

## Key files

| File | Purpose |
|------|---------|
| `github.com/peasant-labs/schema` `types.go` | `Harness` alias, consts, `Harnesses()`, `HarnessJSONSchema()`, `HarnessDisplayName` |
| `internal/defaults/provider.go` | re-exports + `AllHarnesses` + `Harnesses` + TEMPORARY `LegacyHarness*` |
| `internal/ingest/models_bestiary.go` | model adapter |
| `cmd/peasant/cmd_models.go` | `ModelFetcher` seam + static fallback |
| `cmd/peasant/cmd_harvest.go` | `resolveHarnessFlag` compatibility and unsupported-harness errors |
| `internal/config/config.go` | config-key deprecation (`DeprecatedClaude`, `DeprecatedProviders`) |
| `internal/store/schema_v33.go` + `migration_consent.go` | DB wire-value migration + consent gate |
| `github.com/peasant-labs/schema` `openapi/harness_schema.go` | OpenAPI enum hook |

## Regenerating generated artifacts

- **CLI reference** (`docs/cli/`): `peasant docgen docs/cli`
- **OpenAPI specs / schemas**: regenerated in the `github.com/peasant-labs/schema` module
  (peasant consumes them via its `go.mod` pin; it no longer generates specs locally).
