package push_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// BenchmarkRedactionFindings compares a redaction with the rules to a rebuild
// from findings, on a synthetic session of 2,000 entries of about 2 KiB.
func BenchmarkRedactionFindings(b *testing.B) {
	policy := store.CurrentRedactionPolicy(redact.Standard, nil, redact.XDGPaths{})
	recorder, err := push.NewFindingsRecorder(policy)
	if err != nil {
		b.Fatal(err)
	}
	redactor, err := redact.NewRedactor(policy.Level, nil, policy.XDG)
	if err != nil {
		b.Fatal(err)
	}
	var entries []schema.SessionEntry
	bytes := 0
	for i := range 2000 {
		var output string
		for line := range 24 {
			output += fmt.Sprintf("entry %d line %d: the example handler read %d rows and returned them to the caller\n", i, line, i*line)
		}
		if i%4 == 0 {
			output += "open /Users/example/dev/app/main.go for alice@example.test\n"
		}
		bytes += len(output)
		entries = append(entries, schema.SessionEntry{SessionID: "bench-session", EntryIndex: i, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeToolResult, Role: schema.RoleUser, ToolOutput: &output})
	}
	whole, err := recorder.RedactEntries(entries, nil)
	if err != nil {
		b.Fatal(err)
	}
	before, err := recorder.RedactEntries(entries[:len(entries)-1], nil)
	if err != nil {
		b.Fatal(err)
	}
	stored := recordsBySource(whole.Records)
	storedBefore := recordsBySource(before.Records)
	for _, run := range []struct {
		name string
		run  func() error
	}{
		{"rules-only", func() error { _, err := push.RedactEntries(redactor, slices.Clone(entries)); return err }},
		{"rules-and-record", func() error { _, err := recorder.RedactEntries(entries, nil); return err }},
		{"one-entry-added", func() error { _, err := recorder.RedactEntries(entries, storedBefore); return err }},
		{"rebuild", func() error { _, err := push.RebuildEntries(projectionOf(whole), entries, stored); return err }},
	} {
		b.Run(run.name, func(b *testing.B) {
			b.SetBytes(int64(bytes))
			for b.Loop() {
				if err := run.run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
