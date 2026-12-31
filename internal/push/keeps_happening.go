package push

import (
	"os"
	"path/filepath"
	"strings"
)

// IfThisKeepsHappening is the second line of a failure that trying again may not
// solve. logFile is the log this run wrote, or empty when it wrote none.
func IfThisKeepsHappening(logFile string) string {
	says := "if this keeps happening, "
	if logFile != "" {
		says += "see `" + HomePath(logFile) + "`, or "
	}
	return says + "report it at github.com/peasant-labs/peasant/issues"
}

// HomePath shortens the home folder in a text that people read or pass on.
func HomePath(text string) string {
	home, err := os.UserHomeDir()
	if err != nil || len(home) < 2 {
		return text
	}
	return strings.ReplaceAll(text, home+string(filepath.Separator), "~"+string(filepath.Separator))
}
