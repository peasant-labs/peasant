package api

import (
	_ "embed"
	"testing"
)

//go:embed testdata/kickstart_setup.yaml
var kickstartSetupYAML []byte

// TestKickstartSetup runs setup as production serves it against the mounted
// server: its three steps, a save that starts no import, and the choice of
// first sessions that follows.
func TestKickstartSetup(t *testing.T) {
	runKickstartScript(t, kickstartSetupYAML)
}
