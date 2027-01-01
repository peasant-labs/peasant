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

// agentsState is what Codex records of the AGENTS.md files it loaded. Codex joins
// them into one text.
type agentsState struct {
	Directory string `json:"directory"`
	Text      string `json:"text"`
}

func leaveOutOfCodex(entries []schema.SessionEntry, keep Keep, found *Found) {
	states := map[int]any{}
	var recorded []agentsState
	for i, entry := range entries {
		state, ok := worldState(entry)
		if !ok {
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
				entries[i].ContentPreview = new(strings.ReplaceAll(*entries[i].ContentPreview, frame.text, out.line()))
			}
		}
	}
	for _, state := range recorded {
		if !placed || state != (agentsState{}) {
			found.add(agentsFile(state.Directory))
		}
		found.Unplaced = found.Unplaced || !placed
	}
	if keep.Instructions {
		return
	}
	for i, state := range states {
		// Any other line stays as it is, byte for byte. Written anew, it would
		// make an unchanged transcript look like a changed one.
		if len(agentsStates(state)) > 0 {
			entries[i].Extra = document(withoutAgents(state))
		}
	}
}

// worldState reads a line about the state of a Codex session.
func worldState(entry schema.SessionEntry) (state any, ok bool) {
	if entry.Harness != schema.HarnessCodex || entry.PartType == nil || *entry.PartType != worldStatePart || entry.Extra == nil {
		return nil, false
	}
	decoder := json.NewDecoder(strings.NewReader(*entry.Extra))
	decoder.UseNumber()
	ok = decoder.Decode(&state) == nil
	return state, ok
}

// recordedAgents returns what an entry records of AGENTS.md.
func recordedAgents(entry schema.SessionEntry) []agentsState {
	state, ok := worldState(entry)
	if !ok {
		return nil
	}
	return agentsStates(state)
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
		directory, named := strings.CutPrefix(heading, agentsHeadingFor)
		if !named {
			directory = ""
		}
		return []codexFrame{{agentsFile(directory), block(start, agentsOpen, agentsClose)}}
	}
	if strings.HasPrefix(start, olderAgentsOpen) {
		return []codexFrame{{agentsFile(""), block(start, olderAgentsOpen, olderAgentsClose)}}
	}
	if summary := strings.Index(message, memorySummaryOpen); summary >= 0 && entry.Role == schema.RoleSystem {
		if heading := strings.LastIndex(message[:summary], memoryHeading); heading >= 0 {
			return []codexFrame{{file{path: codexMemoryPath, kind: Memory}, block(message[heading:], memorySummaryOpen, memorySummaryEnd)}}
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

// block returns the block at the start of the text, or all of the text when
// nothing says where the block ends.
func block(text, opening, closing string) string {
	if end, closed := blockEnd(text, opening, closing); closed {
		return text[:end]
	}
	return text
}

func agentsFile(directory string) file {
	return file{path: strings.TrimSpace(directory) + "/" + agentsName, kind: Instructions}
}

// agentsStates returns what a state line records of AGENTS.md, at any depth. A
// record in a form this build does not know has no folder and no text.
func agentsStates(state any) (states []agentsState) {
	eachMember(state, func(name string, value any) {
		if name != agentsStateField {
			states = append(states, agentsStates(value)...)
			return
		}
		switch value := value.(type) {
		case nil, bool:
			return // nothing is loaded
		case string:
			if value != "" {
				states = append(states, agentsState{Text: value})
			}
		case map[string]any:
			if len(value) > 0 {
				var recorded agentsState
				if written := document(value); written != nil {
					// A field of another type stays empty.
					_ = json.Unmarshal([]byte(*written), &recorded)
				}
				states = append(states, recorded)
			}
		default:
			states = append(states, agentsState{})
		}
	})
	return states
}

// withoutAgents returns a state line without what it records of AGENTS.md, in
// whatever form.
func withoutAgents(state any) any {
	switch state := state.(type) {
	case map[string]any:
		rest := make(map[string]any, len(state))
		eachMember(state, func(name string, value any) {
			if name != agentsStateField {
				rest[name] = withoutAgents(value)
			}
		})
		return rest
	case []any:
		rest := make([]any, len(state))
		for i, value := range state {
			rest[i] = withoutAgents(value)
		}
		return rest
	}
	return state
}

// eachMember calls is with the members of an object, or of each object in a list.
func eachMember(state any, is func(name string, value any)) {
	switch state := state.(type) {
	case map[string]any:
		for _, name := range sortedKeys(state) {
			is(name, state[name])
		}
	case []any:
		for _, value := range state {
			eachMember(value, is)
		}
	}
}
