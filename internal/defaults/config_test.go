package defaults

import "testing"

func TestSourcePathFor_AntigravityCLI(t *testing.T) {
	t.Parallel()

	path, ok := SourcePathFor(HarnessAntigravityCLI)
	if !ok {
		t.Fatal("SourcePathFor(HarnessAntigravityCLI) = false, want true")
	}
	if path != DefaultAntigravityCLIPath {
		t.Errorf("SourcePathFor(HarnessAntigravityCLI) = %q, want %q", path, DefaultAntigravityCLIPath)
	}
	if _, ok := SourcePathFor(HarnessAntigravityIDE); ok {
		t.Error("SourcePathFor(HarnessAntigravityIDE) = true, want false (layout-only)")
	}
}
