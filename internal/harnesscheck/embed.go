package harnesscheck

import "embed"

// DefaultFS embeds the committed registry, corpus and canary declarations so
// the binary alone can list releases and run the lane; a mounted read-only
// directory can be supplied instead through the CLI.
//
//go:embed registry.yaml corpus canaries
var DefaultFS embed.FS
