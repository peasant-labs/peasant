package testutil

import "strings"

// GoToolIgnoresDir reports whether the go tool ignores a directory with this
// name: a name that starts with "." or "_" never holds a package of the module.
// Source walks skip such directories below their root. Other tests create and
// remove temporary package copies under such names while a walk runs, so a
// walk that enters one can fail on an entry that was just removed.
func GoToolIgnoresDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}
