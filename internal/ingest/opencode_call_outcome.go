package ingest

import "encoding/json"

// openCodeToolStatusError is the state of a tool call that ended in an error.
const openCodeToolStatusError = "error"

// openCodeCommandTools are the names OpenCode has used for the tool that runs
// a command. Only their metadata has an exit code with this meaning.
var openCodeCommandTools = map[string]bool{"bash": true, "shell": true}

// openCodeToolFailed reports whether OpenCode recorded that a tool call failed.
//
// Most tools fail with the state "error". The command tool is different: a
// command that ran to its end is "completed" whatever it returned, and the
// metadata holds the exit code or the timeout. OpenCode reads those as a
// failure, and reads "killed" as a command somebody stopped, so this does too.
func openCodeToolFailed(tool, status string, metadata json.RawMessage) bool {
	if status == openCodeToolStatusError {
		return true
	}
	if !openCodeCommandTools[tool] || len(metadata) == 0 {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(metadata, &fields) != nil {
		return false
	}
	return openCodeCommandFailed(fields)
}

// openCodeCommandFailed reads how a command ended from its recorded fields. A
// field that is missing or has another type proves nothing.
func openCodeCommandFailed(fields map[string]json.RawMessage) bool {
	var status openCodeV2ShellStatus
	_ = json.Unmarshal(fields["status"], &status)
	switch status {
	case openCodeV2ShellKilled:
		return false
	case openCodeV2ShellTimeout:
		return true
	}
	var timedOut bool
	if json.Unmarshal(fields["timeout"], &timedOut) == nil && timedOut {
		return true
	}
	var exit *float64
	return json.Unmarshal(fields["exit"], &exit) == nil && exit != nil && *exit != 0
}
