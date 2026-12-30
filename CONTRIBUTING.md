# Contributing to Peasant

Thank you for helping improve Peasant.

## Before you start

For a bug or feature, search the issue tracker before opening a new issue. For a substantial or
breaking change, open an issue first so the intended user behavior and cross-repository impact can
be discussed before implementation.

Do not post transcripts, tokens, credentials, personal paths, or other sensitive data. Follow
[`SECURITY.md`](SECURITY.md) for vulnerabilities.

## Development

1. Fork the repository and create a focused branch from the repository's default development branch.
2. Enter the development environment with `nix develop` when available.
3. Make a focused change with tests and documentation for user-visible behavior.
4. Run `make check`. It runs the race detector only when you opt in:
   `make check RACE=1` (i.e. `go test -race`). The default gate is a single
   no-race pass, on CI and locally — the detector amplifies the suite too
   much for the gate budget — so **catching data races is a local developer
   responsibility**: run `make check RACE=1` (or at least
   `go test -race ./...`) locally before you push. Use `make e2e` when changing
   the Village integration; see [`TESTING.md`](TESTING.md) for its additional
   prerequisites.
   The gate's `gofmt` check (`make fmt-check`) uses the active toolchain's `gofmt`, and gofmt output
   changes between Go releases. If your local Go is newer than the `go` version in `go.mod`
   (which CI uses), run `GOTOOLCHAIN=go$(go list -m -f '{{.GoVersion}}') make check`. A `toolchain` line in `go.mod`
   would not help here, because Go only switches *up* to a newer toolchain, never down.
5. Open a pull request explaining the user impact, implementation, and exact validation performed.

Generated files should be changed through their generators. Run `make docs-cli` after changing the
CLI command tree. Wire-contract changes must first land in the public schema module and receive a
tag before this repository updates its dependency.

Repository-specific architecture, type-safety, fixture, and migration rules are in
[`AGENTS.md`](AGENTS.md). The build-tag split, path rules, Windows-specific behavior, and
the gates that prove them are in [`docs/cross-platform.md`](docs/cross-platform.md).

## Review

Reviewers may ask for changes to correctness, tests, security, compatibility, or maintainability.
Keep pull requests small enough to review and avoid unrelated cleanup. By contributing, you agree
that your contribution is licensed under this repository's license.

## Release notes and PR titles

Use `type(scope)[level]: subject` for a releasing change, for example
`fix(cli)[patch]: handle a missing configuration` or
`feat(web)[minor]: show import progress`. `feat`, `fix`, and `release` require
a level; `docs`, `test`, `ci`, `chore`, and `style` do not release and must not
include one. Do not choose a version or edit `CHANGELOG.md`: the release bot
generates the notes and computes the version after changes land. A queued PR
must leave the queue before its title is edited. See
[`docs/release-runbook.md`](docs/release-runbook.md).

All participation is governed by [`CODE_OF_CONDUCT.md`](CODE_OF_CONDUCT.md).
