package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestCLIStyleKeepsAnAddressWhole keeps a printed address clickable and
// copyable: the style goes around it, never between its letters.
func TestCLIStyleKeepsAnAddressWhole(t *testing.T) {
	t.Parallel()
	const address = "https://online.example.test/login?port=17249&state=00ff"
	if got := (cliStyle{enabled: true}).link(address); !strings.Contains(got, address) || got == address {
		t.Errorf("styled address = %q, want %q inside one style", got, address)
	}
	if got := newCLIStyle(&bytes.Buffer{}).link(address); got != address {
		t.Errorf("address in a pipe = %q, want it plain", got)
	}
}
