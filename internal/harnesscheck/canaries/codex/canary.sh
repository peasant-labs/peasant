#!/usr/bin/env bash
# Canary script for codex. It installs only the requested release into the
# job-owned HOME, runs one scripted prompt that exercises a shell tool call,
# its output, a reasoning summary and an assistant message, then exits. The
# runner judges completion from the produced session bytes and declared
# features.
set -euo pipefail
export CODEX_HOME="${CODEX_HOME:?}"
prefix="$HOME/.harness-bin"
npm install --no-fund --no-audit --silent --prefix "$prefix" "@openai/codex@${HARNESS_VERSION:?}"
export PATH="$prefix/node_modules/.bin:$PATH"
codex exec "Run one shell command that echoes the word canary, then summarize what you did." --json >/dev/null
