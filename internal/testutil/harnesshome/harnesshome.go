// Package harnesshome writes made-up sessions in the on-disk layout of each
// supported harness, for tests that need a home folder more than one harness
// wrote to. The Claude Code, Codex, OpenCode and Pi sessions hold one prompt and
// one answer, so a harvest can read them.
package harnesshome

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	sqlite "github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// Shape is a variation of a session's source that a harness really writes.
type Shape string

const (
	// ShapePlain is a session with a header, a prompt and an answer.
	ShapePlain Shape = ""
	// ShapeNoConversation is a Claude Code file that holds bookkeeping only.
	ShapeNoConversation Shape = "no-conversation"
	// ShapeLongHeader opens with a record longer than 64 KiB.
	ShapeLongHeader Shape = "long-header"
	// ShapeUnnamedSubagent is a Codex review thread that names no parent.
	ShapeUnnamedSubagent Shape = "unnamed-subagent"
	// ShapeReviewThread is a Codex thread that reviews a command. It names its
	// parent when the session has one.
	ShapeReviewThread Shape = "review-thread"
	// ShapeJSONFile is an OpenCode session in the older JSON file layout.
	ShapeJSONFile Shape = "json-file"
)

// Session is one made-up session.
type Session struct {
	Harness defaults.Harness
	ID      string
	// Parent is the id of the session that started this one, or empty.
	Parent string
	Folder string
	Prompt string
	Shape  Shape
	// Activity is the last write. It becomes the file times, or the row's clock.
	Activity time.Time
}

// Root is the source root of harness under home, as the configuration names it.
func Root(home string, harness defaults.Harness) string {
	return filepath.Join(home, string(harness))
}

// Write writes one session under its harness's root in home.
func Write(home string, session Session) error {
	root := Root(home, session.Harness)
	switch session.Harness {
	case defaults.HarnessClaudeCode:
		return writeClaude(root, session)
	case defaults.HarnessCodex:
		return writeCodex(root, session)
	case defaults.HarnessOpenCode:
		if session.Shape == ShapeJSONFile {
			return writeOpenCodeJSON(root, session)
		}
		return WriteOpenCodeRows(root, []Session{session})
	case defaults.HarnessPi:
		return writePi(root, session)
	case defaults.HarnessCursor:
		return writeCursor(root, session)
	case defaults.HarnessStrike:
		return writeStrike(root, session)
	case defaults.HarnessAntigravityCLI:
		return writeAntigravity(root, session)
	default:
		return fmt.Errorf("harnesshome cannot write a %q session; add its layout to internal/testutil/harnesshome", session.Harness)
	}
}

// slug encodes a folder the way Claude Code and Pi name a project directory.
func slug(folder string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, folder)
}

// cursorSlug encodes a folder the way Cursor names a workspace: each run of other
// characters is one dash, and none leads. See docs/harness-layouts/cursor.md.
func cursorSlug(folder string) string {
	return strings.Join(strings.FieldsFunc(slug(folder), func(r rune) bool { return r == '-' }), "-")
}

// layoutFiles matches the record templates, one per kind of file.
const layoutFiles = "testdata/*.tmpl"

//go:embed testdata/*.tmpl
var templateFiles embed.FS

// layouts holds the records of each harness's files. quote writes a value as a
// JSON string.
var layouts = template.Must(template.New("").Funcs(template.FuncMap{
	"quote": func(value string) (string, error) {
		encoded, err := json.Marshal(value)
		return string(encoded), err
	},
}).ParseFS(templateFiles, layoutFiles))

// records is what a layout can name beside the session's own fields.
type records struct {
	Session
	// Native is the session id a Claude Code record carries: a subagent's
	// records carry their main session's.
	Native   string
	LongText string
	Stamp    string
	Millis   int64
}

func (r records) IsSubagent() bool      { return r.Parent != "" }
func (r records) NoConversation() bool  { return r.Shape == ShapeNoConversation }
func (r records) UnnamedSubagent() bool { return r.Shape == ShapeUnnamedSubagent }
func (r records) ReviewThread() bool    { return r.Shape == ShapeReviewThread }

func render(layout string, session Session) ([]byte, error) {
	values := records{Session: session, Native: session.ID, Millis: session.Activity.UnixMilli(), Stamp: session.Activity.UTC().Format("2006-01-02T15:04:05.000Z")}
	if session.Parent != "" {
		values.Native = session.Parent
	}
	if session.Shape == ShapeLongHeader {
		values.LongText = strings.Repeat("made-up instructions ", 5000)
	}
	var text bytes.Buffer
	err := layouts.ExecuteTemplate(&text, layout+".tmpl", values)
	return text.Bytes(), err
}

func writeLayout(path, layout string, session Session) error {
	data, err := render(layout, session)
	if err != nil {
		return err
	}
	return writeFile(path, session.Activity, data)
}

func writeFile(path string, activity time.Time, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chtimes(path, activity, activity)
}

func writeClaude(root string, session Session) error {
	project := filepath.Join(root, slug(session.Folder))
	path := filepath.Join(project, session.ID+defaults.ExtJSONL.String())
	if session.Parent != "" {
		path = filepath.Join(project, session.Parent, defaults.DirSubagents.String(), session.ID+defaults.ExtJSONL.String())
	}
	return writeLayout(path, session.Harness.String(), session)
}

func writeCodex(root string, session Session) error {
	// Codex names the day folder and the file in local time.
	when := session.Activity.Local()
	path := filepath.Join(root, when.Format("2006"), when.Format("01"), when.Format("02"),
		"rollout-"+when.Format("2006-01-02T15-04-05")+"-"+session.ID+defaults.ExtJSONL.String())
	return writeLayout(path, session.Harness.String(), session)
}

const openCodeSchema = `
CREATE TABLE IF NOT EXISTS session (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS part (id TEXT PRIMARY KEY, message_id TEXT NOT NULL, session_id TEXT NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS message_session_idx ON message (session_id);
CREATE INDEX IF NOT EXISTS part_session_idx ON part (session_id);`

// WriteOpenCodeRows writes sessions into the OpenCode database under root in one
// transaction.
func WriteOpenCodeRows(root string, sessions []Session) (err error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	conn, err := sqlite.OpenConn(filepath.Join(root, "opencode.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := conn.Close(); err == nil {
			err = closeErr
		}
	}()
	if err := sqlitex.ExecuteScript(conn, openCodeSchema, nil); err != nil {
		return err
	}
	defer sqlitex.Transaction(conn)(&err)
	for _, session := range sessions {
		at := session.Activity.UnixMilli()
		var parent any
		if session.Parent != "" {
			parent = session.Parent
		}
		if err := sqlitex.Execute(conn, `INSERT INTO session VALUES (?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
			Args: []any{session.ID, parent, session.Folder, session.Prompt, at, at}}); err != nil {
			return err
		}
		for _, turn := range []struct{ message, part string }{{"opencode-user", "opencode-prompt"}, {"opencode-assistant", "opencode-answer"}} {
			id := "msg_" + session.ID + "_" + turn.message
			message, err := render(turn.message, session)
			if err != nil {
				return err
			}
			if err := sqlitex.Execute(conn, `INSERT INTO message VALUES (?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
				Args: []any{id, session.ID, at, at, string(message)}}); err != nil {
				return err
			}
			part, err := render(turn.part, session)
			if err != nil {
				return err
			}
			if err := sqlitex.Execute(conn, `INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
				Args: []any{"prt_" + id, id, session.ID, at, at, string(part)}}); err != nil {
				return err
			}
			at++
		}
	}
	return nil
}

func writeOpenCodeJSON(root string, session Session) error {
	return writeLayout(filepath.Join(root, "storage", "session", "project", session.ID+defaults.ExtJSON.String()), "opencode-session", session)
}

func writePi(root string, session Session) error {
	name := session.Activity.UTC().Format("2006-01-02T15-04-05") + "_recording" + session.ID[:8] + defaults.ExtJSONL.String()
	return writeLayout(filepath.Join(root, "-"+slug(session.Folder)+"--", name), session.Harness.String(), session)
}

func writeCursor(root string, session Session) error {
	transcripts := filepath.Join(root, cursorSlug(session.Folder), "agent-transcripts")
	path := filepath.Join(transcripts, session.ID, session.ID+defaults.ExtJSONL.String())
	if session.Parent != "" {
		path = filepath.Join(transcripts, session.Parent, defaults.DirSubagents.String(), session.ID+defaults.ExtJSONL.String())
	}
	return writeLayout(path, session.Harness.String(), session)
}

func writeStrike(root string, session Session) error {
	base := filepath.Join(root, session.ID)
	if err := writeLayout(base+defaults.ExtJSONL.String(), session.Harness.String(), session); err != nil {
		return err
	}
	return writeLayout(base+".meta.json", "strike-sidecar", session)
}

func writeAntigravity(root string, session Session) (err error) {
	system := filepath.Join(root, "brain", session.ID, ".system_generated")
	if err := writeLayout(filepath.Join(system, "logs", "transcript.jsonl"), session.Harness.String(), session); err != nil {
		return err
	}
	conn, err := sqlite.OpenConn(filepath.Join(root, "conversation_summaries.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := conn.Close(); err == nil {
			err = closeErr
		}
	}()
	if err := sqlitex.ExecuteScript(conn, `CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL DEFAULT '[]', parent_conversation_id text NOT NULL DEFAULT '');`, nil); err != nil {
		return err
	}
	uris, err := json.Marshal([]string{"file://" + filepath.ToSlash(session.Folder)})
	if err != nil {
		return err
	}
	return sqlitex.Execute(conn, `INSERT INTO conversation_summaries VALUES (?, ?, ?)`, &sqlitex.ExecOptions{Args: []any{session.ID, string(uris), session.Parent}})
}
