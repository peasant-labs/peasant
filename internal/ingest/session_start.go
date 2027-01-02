package ingest

import (
	"time"

	regexp "github.com/wasilibs/go-re2"
)

// sessionStartPrefix is how much of a recording is read to find its first time.
const sessionStartPrefix = 64 << 10

var recordedTime = regexp.MustCompile(`"timestamp"\s*:\s*"([^"\\]+)"`)

// Started is when a session started: what its harness says, or the first time its
// recording names. It is zero when nothing says it, as for Cursor, whose recordings
// hold no time. The times of the file are no answer: a session goes on after it
// started, and a copy of a recording is newer than it.
func (s DiscoveredSession) Started(fs FileSystem) time.Time {
	if !s.CreatedAt.IsZero() {
		return s.CreatedAt
	}
	reader, ok := fs.(fileHeaderReader)
	if !ok || s.SourceFormat != SourceFormatJSONL {
		return time.Time{}
	}
	head, err := reader.ReadFileHeader(string(s.SourcePath), sessionStartPrefix)
	if err != nil {
		return time.Time{}
	}
	found := recordedTime.FindSubmatch(head)
	if found == nil {
		return time.Time{}
	}
	started, err := time.Parse(time.RFC3339Nano, string(found[1]))
	if err != nil {
		return time.Time{}
	}
	return started
}
