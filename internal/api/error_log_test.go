package api

import (
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// ErrorLog collects what the server logs while a test reads it.
type ErrorLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *ErrorLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *ErrorLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// CaptureErrorLog replaces the process-wide logger until the test ends, so a
// test that uses it cannot run in parallel.
func CaptureErrorLog(t *testing.T) *ErrorLog {
	t.Helper()
	logs := &ErrorLog{}
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(output)
		log.SetFlags(flags)
	})
	return logs
}
