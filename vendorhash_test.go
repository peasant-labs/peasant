package peasant

import (
	"fmt"
	"os"
	"strings"
	"testing"

	regexp "github.com/wasilibs/go-re2"
)

// TestFlakeVendorsTheWholeModuleGraph keeps the Nix vendorHash a function of
// go.mod and go.sum only. Without proxyVendor, buildGoModule runs
// `go mod vendor`, which copies only the packages first-party code imports, so
// a new import of a package from an already-required module changes the hash
// with no go.mod or go.sum change, and the next release fails in the merge
// queue. The check reads the package derivation (the one built from this
// repository's source), with Nix comments removed, so a setting on another
// derivation or inside a comment does not satisfy it.
func TestFlakeVendorsTheWholeModuleGraph(t *testing.T) {
	data, err := os.ReadFile("flake.nix")
	if err != nil {
		t.Fatalf("read flake.nix: %v", err)
	}
	block, err := nixAttrSetBody(stripNixComments(string(data)), "package = pkgs.buildGoModule {")
	if err != nil {
		t.Fatalf("flake.nix: %v", err)
	}
	assignments := regexp.MustCompile(`(?m)^\s*proxyVendor\s*=`).FindAllString(block, -1)
	enabled := regexp.MustCompile(`(?m)^\s*proxyVendor\s*=\s*true\s*;`).FindAllString(block, -1)
	if len(assignments) != 1 || len(enabled) != 1 {
		t.Errorf("the flake's package derivation assigns proxyVendor %d times, %d of them to true; want exactly one proxyVendor = true;\n"+
			"  what: buildGoModule vendors with `go mod vendor`, which copies only imported packages.\n"+
			"  why:  a new first-party import then drifts vendorHash with no go.mod or go.sum change.\n"+
			"  fix:  set proxyVendor = true; on `package = pkgs.buildGoModule { ... }` and recompute vendorHash.", len(assignments), len(enabled))
	}
}

// stripNixComments removes `/* ... */` block comments and `#` line comments.
// No string inside the package derivation contains either marker.
func stripNixComments(src string) string {
	src = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(src, "")
	return regexp.MustCompile(`(?m)#.*$`).ReplaceAllString(src, "")
}

// nixAttrSetBody returns the text between the brace that ends opener and its
// matching closing brace.
func nixAttrSetBody(src, opener string) (string, error) {
	i := strings.Index(src, opener)
	if i < 0 {
		return "", fmt.Errorf("no %q", opener)
	}
	start := i + len(opener)
	depth := 1
	for j := start; j < len(src); j++ {
		switch src[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[start:j], nil
			}
		}
	}
	return "", fmt.Errorf("unbalanced braces after %q", opener)
}
