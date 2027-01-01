package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/redact"
)

// reviewSettings identifies the settings that decide what a scan shows and what
// a publish sends.
type reviewSettings [sha256.Size]byte

func reviewSettingsOf(level redact.RedactionLevel, cfg *config.Config) (reviewSettings, error) {
	encoded, err := json.Marshal(struct {
		Level    redact.RedactionLevel
		Patterns []config.CustomPattern
		Fields   config.PushFields
		Files    push.LoadedFilePolicy
	}{level, append([]config.CustomPattern{}, cfg.Redaction.CustomPatterns...), cfg.Push.Fields.Resolve(), push.NewLoadedFilePolicy(cfg)})
	if err != nil {
		return reviewSettings{}, fmt.Errorf("compare the settings of the scan and the publish: %w", err)
	}
	return sha256.Sum256(encoded), nil
}

// reviewedSessions keeps the settings each session was last scanned with since
// the server started. The page shows that scan and may keep it for hours, or
// across a restart, so the publish asks here whether it still describes what
// would be sent.
type reviewedSessions struct {
	mu   sync.Mutex
	last map[string]reviewSettings
}

func (r *reviewedSessions) record(sessionID string, settings reviewSettings) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = map[string]reviewSettings{}
	}
	r.last[sessionID] = settings
}

// check refuses a publish of a session whose last scan used other settings, or
// that this server never scanned.
func (r *reviewedSessions) check(sessionIDs []string, settings reviewSettings) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stale := slices.ContainsFunc(sessionIDs, func(id string) bool {
		last, scanned := r.last[id]
		return !scanned || last != settings
	})
	switch {
	case !stale:
		return nil
	case len(sessionIDs) == 1:
		return errors.New("this session was not checked with the settings you have now, so nothing was published; re-scan it, then publish")
	default:
		return errors.New("some of these sessions were not checked with the settings you have now, so nothing was published; go back and re-scan them, then publish")
	}
}
