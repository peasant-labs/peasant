//go:build guided_screenshots

package main

import (
	"strings"
	"testing"
)

func TestSetupFixtureRequiresEveryNamedState(t *testing.T) {
	document, err := decodeCaptureDocument(captureFixtureData)
	if err != nil {
		t.Fatal(err)
	}
	for index, state := range document.Setup.States {
		t.Run(state.Key, func(t *testing.T) {
			mutated := document.Setup
			mutated.States = append(append([]setupStateFixture(nil), mutated.States[:index]...), mutated.States[index+1:]...)
			if err := validateSetupFixture(mutated); err == nil || !strings.Contains(err.Error(), state.Key) {
				t.Fatalf("missing state was not rejected by name: %v", err)
			}
		})
	}
}
