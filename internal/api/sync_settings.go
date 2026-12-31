package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/redact"
)

// readSettingsFile reads the settings file as it is now, or returns nil when
// there is none. outcome is the sentence that says what a mistake in it stopped.
func readSettingsFile(outcome, path string, parse func([]byte) (*config.Config, error)) (*config.Config, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var saved *config.Config
	if err == nil {
		saved, err = parse(data)
	}
	if err != nil {
		return nil, errors.New((&config.Mistake{Outcome: outcome, File: discovery.DisplayFolder(path), Err: err}).OneLine())
	}
	return saved, nil
}

// redactionConfig is the server's configuration with the redaction patterns
// config.yaml holds now. A person can edit the file by hand while the server
// runs, and then expects the next scan or publish to hide the words they just
// added. A file that cannot be read stops both, because going on with older
// patterns would leave those words in. A missing file is no mistake.
func (h *syncHandler) redactionConfig() (*config.Config, error) {
	var current config.Config
	if cfg := h.currentConfig(); cfg != nil {
		current = *cfg
	}
	saved, err := readSettingsFile(config.NothingPublished, h.configPath, config.ParseForBrowsing)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		return &current, nil
	}
	current.Redaction.CustomPatterns = saved.Redaction.CustomPatterns
	return &current, nil
}

// reviewSettings identifies the settings that decide what a scan shows and what
// a publish sends.
type reviewSettings [sha256.Size]byte

func reviewSettingsOf(level redact.RedactionLevel, cfg *config.Config) (reviewSettings, error) {
	encoded, err := json.Marshal(struct {
		Level    redact.RedactionLevel
		Patterns []config.CustomPattern
		Fields   config.PushFieldVisibility
	}{level, append([]config.CustomPattern{}, cfg.Redaction.CustomPatterns...), cfg.Push.Fields})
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
