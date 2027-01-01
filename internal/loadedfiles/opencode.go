package loadedfiles

import (
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// OpenCode adds the AGENTS.md files beside a file the agent read to the end of
// the tool result, after the tag that closes the file.
const (
	openCodeReadTool   = "read"
	openCodeFileMarker = "Instructions from: "
	openCodeUnread     = "opencode read"
)

var openCodeFileEnds = []string{"</content>\n\n", "</file>\n\n", "</entries>\n\n"}

func leaveOutOfRead(entry *schema.SessionEntry, keep Keep, found *Found) {
	if entry.ToolOutput == nil || entry.ToolNamesCSV == nil || !slices.Contains(strings.Split(*entry.ToolNamesCSV, ","), openCodeReadTool) {
		return
	}
	output := *entry.ToolOutput
	if !strings.HasSuffix(strings.TrimSpace(output), reminderClose) {
		return
	}
	start := -1
	for _, end := range openCodeFileEnds {
		if at := strings.LastIndex(output, end+reminderOpen); at >= 0 {
			start = max(start, at+len(end))
		}
	}
	if start < 0 {
		return
	}
	var files []file
	for line := range strings.Lines(output[start:]) {
		if loaded, ok := strings.CutPrefix(line, openCodeFileMarker); ok {
			files = append(files, file{path: strings.TrimSpace(loaded), kind: Instructions})
		}
	}
	if len(files) == 0 {
		files = []file{{path: openCodeUnread, kind: unknownKind}}
	}
	found.add(files...)
	if out := split(files, keep); len(out.files) > 0 {
		entry.ToolOutput = new(output[:start] + out.line())
	}
}
