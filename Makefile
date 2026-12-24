# Run release-validate's per-distribution snapshot matrix on release pull
# requests before a tag is minted.
.PHONY: build run clean web web-stub fmt fmt-check lint check dev docs docs-cli-check docs-open e2e e2e-schema-parity e2e-village-tables demo nix-vendor-hash guided-screenshots guided-screenshots-test origin-audit origin-audit-test check-unstring unstring-update

VERSION ?=

# Static guard against stringly-typed values, pinned to the published tool.
UNSTRING ?= go run github.com/peasant-labs/infra/unstring/cmd/unstring@v0.4.0

define build_peasant_cli
set -e; \
	version="$(VERSION)"; \
	if [ -z "$$version" ]; then \
		version="$$(sh ./scripts/dev-version.sh)"; \
	fi; \
	go build -ldflags "-X github.com/peasant-labs/peasant/internal/defaults.version=$$version" -o peasant ./cmd/peasant
endef

# The race detector for `make check`. Off by default, everywhere (CI and
# local): the detector amplifies the suite ~3x-16x for wall time the gate's
# budget can't spend, and the release-only race predicate that used to carry
# release/post-merge race coverage is currently disabled (the race suite does
# not fit the 30-minute gate budget; the re-enable note lives in the check
# job of .github/workflows/tests.yml, pending #389). Opt in explicitly with
# `make check RACE=1` — race pass on the gate, -race on the astgrep pass — or
# run `go test -race ./...` directly. The gate still plans and screens under
# -race=false. RACE is a make variable, not an environment contract: the gate
# is driven by its -race flag, which this target passes explicitly, and the
# astgrep pass below reads GORACE_FLAG from the same source.
RACE ?= 0
GORACE_FLAG := $(if $(filter 0,$(RACE)),,-race)

# Wall-clock start of `make check`, stamped immediately at parse time so the
# gate's pre-test wall includes the fmt/lint/ast-grep steps that
# run before the test passes. `cmd/testgate run` reads it and reports
# `test-start - CHECK_START_NS` as the pre-test wall, separate from the test
# wall. `:=` forces the stamp now, before the prerequisites run.
CHECK_START_NS := $(shell date +%s%N)

all: build

# web/package.json is the SOURCE OF TRUTH for web deps; all @peasant-labs/* deps resolve from
# the npm registry as published semver. web/ is pnpm-only: pnpm-lock.yaml is the single
# lockfile and pnpm is REQUIRED (fail loud — an npm install would resolve a second, divergent
# dependency tree that is not covered by the build gates).
web:
	@cd web && if ! command -v pnpm >/dev/null 2>&1; then \
		echo 'ERROR [make web] pnpm is not on PATH. web/ is pnpm-only (web/pnpm-lock.yaml is the single lockfile;'; \
		echo '  no npm build path is supported). Fix: run "npm install -g pnpm@11.24.0" (the'; \
		echo '  version pinned by web/package.json packageManager), or "npm install -g corepack && corepack enable".'; \
		exit 1; \
	fi
	@cd web && pnpm install --frozen-lockfile && pnpm build
	# `next build` (output: export) CLEANS web/out/ and deletes the tracked
	# web/out/.gitkeep placeholder. Re-create it so the worktree stays clean
	# (goreleaser refuses a dirty tree) and the //go:embed all:web/out
	# tracked-file invariant holds (go install / nix). The real index.html +
	# _next/** the build wrote are gitignored.
	@touch web/out/.gitkeep
	@# EMBED GUARD: the //go:embed all:web/out binary MUST contain the lifted /review Changes
	@# surface. A stale/stub export (failed web build or placeholder out/) would otherwise silently ship a binary
	@# WITHOUT the surface — the user's "changes/change-detail unavailable" failure. Fail loud.
	@if ! grep -rqE 'gmp-changes-root' web/out 2>/dev/null; then \
		echo 'ERROR [make web] web/out does NOT contain the lifted /review Changes surface (marker "gmp-changes-root" absent) — refusing to embed a stale/stub export into peasant.'; \
		echo '  Cause: a failed pnpm build, an unavailable published package, or a stale/stub web/out.'; \
		echo '  Fix: ensure pnpm can install the locked dependency graph, then rebuild.'; \
		exit 1; \
	fi

# web-stub makes the `//go:embed all:web/out` directive compile when the real
# Next.js app has not been built. Compile-only checks use this target;
# artifact-producing workflows run `make web` and explicitly reject the stub.
#
# It only (re)creates the TRACKED placeholder web/out/.gitkeep, so the embed
# holds and the working tree stays clean even if a prior `next build` deleted
# it. A real `make web` output is left untouched. A binary built on the
# placeholder alone serves internal/htmlpage's not-bundled notice in place of
# the local app, styled from the fairtrade palette.
web-stub:
	@mkdir -p web/out
	@touch web/out/.gitkeep

fmt-check:
	@./scripts/check-gofmt.sh

fmt:
	@formatted=$$(go fmt ./...); \
	if [ -n "$$formatted" ]; then \
		echo "Files formatted:"; \
		echo "$$formatted"; \
	fi

lint: web-stub
	# Running golangci-lint is deferred until its existing findings are resolved.
	# Use go vet for now
	# golangci-lint run ./...
	./scripts/vet-go.sh

check: fmt-check lint docs-cli-check
	@set -e; \
	export CHECK_START_NS="$(CHECK_START_NS)"; \
	ast-grep scan --error=unused-suppression --config sgconfig.yml .; \
	$(UNSTRING) check; \
	go test -tags=astgrep $(GORACE_FLAG) ./internal/tui/gates/... ./internal/testkit/astgreprules/...; \
	go test -tags=projection_negative_seed -run '^(TestThinkingSeedNegativeFailsOnlyDesignatedCases|TestModelProjectionNegativeFailsOnlyDesignatedCase)$$' ./internal/transcript/; \
	go test -tags=projection_negative_scope -run '^(TestThinkingSeedNegativeFailsOnlyDesignatedCases|TestModelProjectionNegativeFailsOnlyDesignatedCase)$$' ./internal/transcript/; \
	go test -tags=skipbudget -run '^(TestMeasurementCasesAreOneClosedSet|TestSmokeSamplesRunInChildProcesses|TestSampleFlagsRoundTripThroughTheFlagSet)$$' ./cmd/skip-budget/; \
	go run ./cmd/testgate run -race=$(RACE)
	# The gate above replaces the single `go test` pass. It computes the run
	# plan from `go test -list`, runs a race pass and a no-race pass (or one
	# no-race pass when RACE=0), merges the streams, and applies the
	# exactly-once screen. The ast-grep gate and rule tests run as a pre-test
	# step above because they are gated behind the "astgrep" build tag, so a
	# plain `go test` never depends on the ast-grep binary; ast-grep is already
	# a hard `make check` dependency via the untagged scan.
	#
	# That untagged scan runs with --error=unused-suppression: its config loads
	# every ast-grep/ rule, so a suppression that no longer suppresses the code
	# it names is an error there and fails this step. The key gate scans with
	# only its own rules, so it cannot make that judgement - hence the flag is
	# on the repo-wide scan, not on the key gate.
	#
	# The race detector is off by default everywhere (see the RACE variable
	# above; RACE=1 opts in). The gate is driven by its
	# -race flag, which the invocation passes explicitly; with RACE=0 it runs
	# a single no-race pass but still plans and screens. cmd/peasant and
	# internal/api exceed Go's 10m default under race, so the gate sets
	# -timeout=0 and lets the job's own budget apply.

.PHONY: check-workflows
check-workflows:
	@set -eu; \
	pin=$$(awk '/repository: peasant-labs\/infra/ { found=1; next } found && /ref:/ { print $$2; exit }' .github/workflows/title-guard.yml); \
	printf '%s\n' "$$pin" | grep -Eq '^[0-9a-f]{40}$$'; \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	git init -q "$$tmp/infra"; \
	git -C "$$tmp/infra" fetch -q --depth=1 https://github.com/peasant-labs/infra.git "$$pin"; \
	git -C "$$tmp/infra" checkout -q --detach FETCH_HEAD; \
	GOWORK=off go build -C "$$tmp/infra/tools/release" -o "$$tmp/release-intent" ./cmd/release-intent; \
	"$$tmp/release-intent" check-workflows --policy .github/release-queue.policy.yml --dir .github/workflows

# Explicit revisions keep the expensive cross-revision check out of ordinary builds.
.PHONY: check-harvester-versions
check-harvester-versions:
	go run ./scripts/harvester-version-guard -base "$(BASE)" -candidate "$(or $(CANDIDATE),HEAD)"

check-unstring:
	$(UNSTRING) check

unstring-update:
	$(UNSTRING) update

# The audited SQLite driver is part of the main module and its normal test plan.
.PHONY: sqlite-connection-test module-install-check
sqlite-connection-test:
	go test -race -count=1 ./third_party/zombiezen-sqlite/...

# Real module ZIP distribution gate; deliberately separate from the unit plan.
module-install-check:
	go run ./scripts/check-module-install

# Local end-to-end skip-gate harness. Requires podman + a village
# checkout (VILLAGE_REPO, default sibling) or VILLAGE_BIN+SETUP_DEMO_BIN.
# Deliberately OUT of `check` — it needs containers + a cross-repo build and
# t.Skips when those are absent. See docs/e2e.md.
e2e:
	bash scripts/e2e-budget.sh go test -race -parallel=1 -tags=e2e -count=1 $(E2E_TEST_FLAGS) ./internal/e2e/...

# Cross-repo E2E must exercise matching schema-module contracts. CI passes the
# exact village checkout selected by VILLAGE_REF; this gate prevents a stale
# peer pin from silently testing a different contract version.
e2e-schema-parity:
	@if [ -z "$(VILLAGE_REPO)" ]; then \
		echo 'e2e schema parity failed'; \
		echo 'what: VILLAGE_REPO is empty'; \
		echo 'why: the gate needs the exact village checkout selected for the E2E run'; \
		echo 'where: Makefile target e2e-schema-parity'; \
		echo 'when: comparing peasant and village schema-module versions before E2E'; \
		echo 'means: contract parity cannot be proven, so the E2E result would be ambiguous'; \
		echo 'fix: set VILLAGE_REPO to a village checkout containing backend/go.mod'; \
		exit 1; \
	fi
	@peasant_schema=$$(go list -m -f='{{.Version}}' github.com/peasant-labs/schema) || { \
		echo 'e2e schema parity failed'; \
		echo 'what: the peasant schema-module version could not be read'; \
		echo 'why: go list could not resolve github.com/peasant-labs/schema from the root go.mod'; \
		echo 'where: Makefile target e2e-schema-parity'; \
		echo 'when: reading the peasant side of the cross-repo contract'; \
		echo 'means: schema-module parity cannot be evaluated'; \
		echo 'fix: restore a valid github.com/peasant-labs/schema requirement in go.mod'; \
		exit 1; \
	}; \
	village_schema=$$(cd "$(VILLAGE_REPO)/backend" && go list -m -f='{{.Version}}' github.com/peasant-labs/schema) || { \
		echo 'e2e schema parity failed'; \
		echo 'what: the village schema-module version could not be read'; \
		echo 'why: go list could not resolve github.com/peasant-labs/schema from VILLAGE_REPO/backend/go.mod'; \
		echo 'where: Makefile target e2e-schema-parity'; \
		echo 'when: reading the village side of the cross-repo contract'; \
		echo 'means: schema-module parity cannot be evaluated'; \
		echo 'fix: point VILLAGE_REPO at the pinned village checkout and confirm backend/go.mod is valid'; \
		exit 1; \
	}; \
	if [ "$$peasant_schema" != "$$village_schema" ]; then \
		echo 'e2e schema parity failed'; \
		echo "what: peasant uses $$peasant_schema while village uses $$village_schema"; \
		echo 'why: VILLAGE_REPO points to a checkout pinned to a different contract module'; \
		echo 'where: Makefile target e2e-schema-parity'; \
		echo 'when: before building the cross-repo E2E stack'; \
		echo 'means: a green run would not prove both consumers against the same wire contract'; \
		echo 'fix: select or re-pin a Village checkout whose backend/go.mod uses the Peasant schema version; in CI, update both workflow VILLAGE_REF pins together'; \
		exit 1; \
	fi; \
	echo "schema module parity: $$peasant_schema"

# The refresh in the E2E harness must know every table of the pinned Village.
# This reads them off its migrations, so it needs no container.
e2e-village-tables:
	@test -n "$(VILLAGE_REPO)" || { echo 'VILLAGE_REPO is empty; set it to the pinned village checkout'; exit 1; }
	go test -tags=e2e -count=1 ./internal/e2e/villagetables/

# Unasserted live demo of the same harness (run1 sends N, run2 sends 0,
# retraction drops one) with verbose output. See docs/e2e.md.
demo:
	bash scripts/e2e-budget.sh go test -race -parallel=1 -tags=e2e -count=1 -v -run TestSkipGateDemo ./internal/e2e/...

# Manual visual evidence for the mounted guided TUI. The build tag keeps the
# harness and its tests out of default Go builds and tests.
guided-screenshots:
	go run -tags=guided_screenshots ./cmd/peasant-guided-screenshots

guided-screenshots-test:
	go test -race -tags=guided_screenshots ./cmd/peasant-guided-screenshots

# Opt-in, read-only measurement harness that checks the production
# session-origin classifier's signal distribution against a real transcript
# history. Runs the production sessionorigin.Classify rule over the
# operator's OWN ~/.claude/projects and reports counts per deciding signal.
# It writes nothing anywhere. The build tag keeps it, and its tests, out of
# `go build ./...`, default tests, and the shipped peasant binary. The lint
# step of `make check` vets it with its opt-in tag; it does not run its tests.
origin-audit:
	go run -tags=origin_audit ./cmd/peasant-origin-audit

origin-audit-test:
	go test -race -tags=origin_audit ./cmd/peasant-origin-audit

build: web
	@$(build_peasant_cli)
	@cd web && pnpm test:provider-build-provenance

nix-vendor-hash:
	./scripts/update-nix-vendor-hash.sh

# Regenerate the dependency license notices shipped with the binary: Go modules
# plus the embedded web dashboard's npm packages. web-stub satisfies the
# //go:embed all:web/out requirement so `go list` can load ./cmd/peasant; the
# web section needs web/node_modules (the embedded web content does not affect
# the Go module set).
third-party-notices: web-stub
	cd web && pnpm install --frozen-lockfile
	./scripts/gen-third-party-notices.sh

# CI gate: fail if the committed notices drift from the deps; fail on any
# copyleft/unclassifiable license (Go guard + the web generator fails closed on
# regen); and unit-test the web license classifier.
third-party-notices-check: web-stub
	cd web && pnpm install --frozen-lockfile
	cd web && node scripts/gen-web-notices.test.mjs
	./scripts/gen-third-party-notices.sh
	git diff --exit-code -- THIRD_PARTY_NOTICES
	./scripts/check-dep-licenses.sh

go:
	@$(build_peasant_cli)

run: web
	go run ./cmd/peasant web

dev:
	@if ! command -v pnpm >/dev/null 2>&1; then \
		echo 'ERROR [make dev] pnpm is required. Enable the version pinned by web/package.json, then retry.'; \
		exit 1; \
	fi
	@trap 'kill 0' EXIT; \
		go run ./cmd/peasant web start --dev --no-browser & \
		(cd web && pnpm dev) & \
		wait

restart: build
	-./peasant web stop
	./peasant web start --background

docs: docs-cli
	@echo "Docs generated (CLI reference; API specs now live in the schema module)"

docs-cli: go
	./peasant docgen docs/cli
	@echo "CLI docs generated in docs/cli/"

# The reference pages are committed, so a command change must ship its pages.
# `git status` rather than `git diff` because a new command also produces a new,
# untracked page that a diff would miss. A checkout where git cannot answer must
# fail closed: an unreadable status looks identical to a clean one.
docs-cli-check:
	@VERSION=0.0.0-dev $(MAKE) --no-print-directory docs-cli >/dev/null
	@./scripts/check-docs-fresh.sh docs/cli

docs-open: docs
	xdg-open docs/api/index.html

clean:
	rm -rf bin/ peasant peasant.exe web/out/* web/.next/
