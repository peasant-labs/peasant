package api

import (
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// ServerLog collects what the server logs while a test reads it.
type ServerLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *ServerLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *ServerLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// CaptureErrorLog collects the lines at slog.LevelError. See captureLog.
func CaptureErrorLog(t *testing.T) *ServerLog {
	t.Helper()
	return captureLog(t, slog.LevelError)
}

// captureLog replaces the process-wide logger until the test ends, so a test
// that uses it cannot run in parallel. It collects the lines at level and above.
func captureLog(t *testing.T, level slog.Level) *ServerLog {
	t.Helper()
	logs := &ServerLog{}
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(output)
		log.SetFlags(flags)
	})
	return logs
}
