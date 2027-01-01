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
	start, files, ok := filesOfRead(*entry)
	if !ok {
		return
	}
	found.add(files...)
	if out := split(files, keep); len(out.files) > 0 {
		entry.ToolOutput = new((*entry.ToolOutput)[:start] + out.line())
	}
}

// filesOfRead returns the files at the end of a tool result, and where they start
// in it.
func filesOfRead(entry schema.SessionEntry) (start int, files []file, ok bool) {
	if entry.ToolOutput == nil || entry.ToolNamesCSV == nil || !slices.Contains(strings.Split(*entry.ToolNamesCSV, ","), openCodeReadTool) {
		return 0, nil, false
	}
	output := *entry.ToolOutput
	if !strings.HasSuffix(strings.TrimSpace(output), reminderClose) {
		return 0, nil, false
	}
	start = -1
	for _, end := range openCodeFileEnds {
		if at := strings.LastIndex(output, end+reminderOpen); at >= 0 {
			start = max(start, at+len(end))
		}
	}
	if start < 0 {
		return 0, nil, false
	}
	for line := range strings.Lines(output[start:]) {
		if loaded, ok := strings.CutPrefix(line, openCodeFileMarker); ok {
			files = append(files, file{path: strings.TrimSpace(loaded), kind: Instructions})
		}
	}
	if len(files) == 0 {
		files = []file{{path: openCodeUnread, kind: unknownKind}}
	}
	return start, files, true
}
