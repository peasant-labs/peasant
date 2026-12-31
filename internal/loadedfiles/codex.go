package loadedfiles

import (
	"encoding/json"
	"strings"

	"github.com/peasant-labs/schema"
)

// Codex writes AGENTS.md and its memory summary into messages, each in a fixed
// frame. Newer versions also mark who wrote a message, and Peasant stores that
// mark. A line about the state of the session can repeat AGENTS.md.
const (
	worldStatePart   = "world_state"
	textPart         = "text"
	agentsStateField = "agents_md"
	agentsName       = "AGENTS.md"

	agentsHeading     = "# AGENTS.md instructions"
	agentsHeadingFor  = agentsHeading + " for "
	agentsOpen        = "<INSTRUCTIONS>"
	agentsClose       = "</INSTRUCTIONS>"
	olderAgentsOpen   = "<user_instructions>"
	olderAgentsClose  = "</user_instructions>"
	memoryHeading     = "## Memory\n"
	memorySummaryOpen = "========= MEMORY_SUMMARY BEGINS ========="
	memorySummaryEnd  = "========= MEMORY_SUMMARY ENDS ========="
	codexMemoryPath   = "memory_summary.md"
)

type agentsState struct {
	Directory string `json:"directory"`
	Text      string `json:"text"`
}

func leaveOutOfCodex(entries []schema.SessionEntry, keep Keep, found *Found) {
	states := map[int]map[string]json.RawMessage{}
	var recorded []agentsState
	for i, entry := range entries {
		if entry.Harness != schema.HarnessCodex || entry.PartType == nil || *entry.PartType != worldStatePart || entry.Extra == nil {
			continue
		}
		var state map[string]json.RawMessage
		if json.Unmarshal([]byte(*entry.Extra), &state) != nil {
			continue
		}
		states[i] = state
		recorded = append(recorded, agentsStates(state)...)
	}
	placed := false
	for i := range entries {
		if entries[i].Harness != schema.HarnessCodex {
			continue
		}
		for _, frame := range codexFrames(entries[i], recorded) {
			placed = placed || frame.file.kind == Instructions
			found.add(frame.file)
			if out := split([]file{frame.file}, keep); len(out.files) > 0 {
				entries[i].ContentPreview = new(strings.Replace(*entries[i].ContentPreview, frame.text, out.line(), 1))
			}
		}
	}
	for _, state := range recorded {
		found.add(agentsFile(state.Directory))
		found.Unplaced = found.Unplaced || !placed
	}
	if keep.Instructions {
		return
	}
	for i, state := range states {
		if len(agentsStates(state)) > 0 {
			entries[i].Extra = document(withoutAgents(state))
		}
	}
}

// codexFrame is one loaded file with the text Codex wrote for it.
type codexFrame struct {
	file file
	text string
}

// codexFrames returns the files a message holds. An older store keeps the blocks
// of one message as one text, so what follows a frame is not part of it. A
// message Codex marked as typed is the person's, whatever it looks like.
func codexFrames(entry schema.SessionEntry, recorded []agentsState) []codexFrame {
	written := entry.Role == schema.RoleUser || entry.Role == schema.RoleSystem
	if entry.ContentPreview == nil || !written || entry.PartType != nil && *entry.PartType != textPart {
		return nil
	}
	var origin schema.ContentOrigin
	if entry.Provenance != nil {
		origin = entry.Provenance.Origin
	}
	if origin == schema.ContentOriginSubmittedInput {
		return nil
	}
	message := *entry.ContentPreview
	start := strings.TrimLeft(message, " \t\r\n")
	if strings.HasPrefix(start, agentsHeading) && strings.Contains(start, agentsOpen) {
		heading, _, _ := strings.Cut(start, "\n")
		directory, _ := strings.CutPrefix(heading, agentsHeadingFor)
		return []codexFrame{{agentsFile(directory), throughLast(start, agentsClose)}}
	}
	if strings.HasPrefix(start, olderAgentsOpen) {
		return []codexFrame{{agentsFile(""), throughLast(start, olderAgentsClose)}}
	}
	if summary := strings.Index(message, memorySummaryOpen); summary >= 0 && entry.Role == schema.RoleSystem {
		if heading := strings.LastIndex(message[:summary], memoryHeading); heading >= 0 {
			return []codexFrame{{file{path: codexMemoryPath, kind: Memory}, throughLast(message[heading:], memorySummaryEnd)}}
		}
	}
	if origin != schema.ContentOriginHarnessContext {
		return nil
	}
	// Codex may change its frame. What it recorded as AGENTS.md still names the
	// message that holds it.
	for _, state := range recorded {
		if written := strings.TrimSpace(state.Text); written != "" && strings.Contains(message, written) {
			return []codexFrame{{agentsFile(state.Directory), message}}
		}
	}
	return nil
}

// throughLast returns the text up to the end of the last closing tag, or all of
// it when nothing closes it. A file can hold the closing tag itself.
func throughLast(text, closing string) string {
	if at := strings.LastIndex(text, closing); at >= 0 {
		return text[:at+len(closing)]
	}
	return text
}

func agentsFile(directory string) file {
	return file{path: strings.TrimSpace(directory) + "/" + agentsName, kind: Instructions}
}

// agentsStates returns what a state line records of AGENTS.md, at any depth.
func agentsStates(state map[string]json.RawMessage) []agentsState {
	var states []agentsState
	for _, name := range sortedKeys(state) {
		if name == agentsStateField {
			var recorded agentsState
			var off bool
			switch err := json.Unmarshal(state[name], &recorded); {
			case err == nil && recorded != (agentsState{}):
				states = append(states, recorded)
			case err != nil && json.Unmarshal(state[name], &off) != nil:
				states = append(states, agentsState{Text: text(state[name])})
			}
			continue
		}
		var inner map[string]json.RawMessage
		if json.Unmarshal(state[name], &inner) == nil && inner != nil {
			states = append(states, agentsStates(inner)...)
		}
	}
	return states
}

func withoutAgents(state map[string]json.RawMessage) map[string]any {
	rest := make(map[string]any, len(state))
	for name, value := range state {
		if name == agentsStateField {
			continue
		}
		var inner map[string]json.RawMessage
		if json.Unmarshal(value, &inner) == nil && inner != nil {
			rest[name] = withoutAgents(inner)
			continue
		}
		rest[name] = value
	}
	return rest
}
