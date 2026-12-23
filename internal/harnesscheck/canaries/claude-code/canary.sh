#!/usr/bin/env bash
# Canary script for claude-code. It installs only the requested release into
# the job-owned HOME, runs one scripted prompt that exercises a subagent, a
# tool round trip and a thinking block, then exits. The runner judges
# completion from the produced session bytes and declared features, never from
# this script's exit status alone.
set -euo pipefail
export HOME="${HOME:?}"
prefix="$HOME/.harness-bin"
npm install --no-fund --no-audit --silent --prefix "$prefix" "@anthropic-ai/claude-code@${HARNESS_VERSION:?}"
export PATH="$prefix/node_modules/.bin:$PATH"
claude -p "Use the Task tool to spawn one subagent that writes one file, then read it back. Show your thinking." --output-format stream-json >/dev/null
