package api

import (
	"errors"
	"fmt"
	"os"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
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
		return nil, settingsMistake(outcome, path, err)
	}
	return saved, nil
}

// publishConfig is the server's configuration with what config.yaml says now
// about what leaves this computer: the redaction level and patterns, and which
// details and which sources a publish may send. A person can edit the file by
// hand while the server runs, and then expects the next scan or publish to follow
// it. A file that cannot be used stops both, because going on with older settings
// would send what the edit was meant to hide. A missing file is no mistake.
func (h *syncHandler) publishConfig() (*config.Config, error) {
	var current config.Config
	if cfg := h.currentConfig(); cfg != nil {
		current = *cfg
	}
	saved, err := readSettingsFile(config.NothingPublished, h.configPath, config.ParseForBrowsing)
	if err != nil {
		return nil, err
	}
	if saved != nil {
		current.Redaction, current.Push = saved.Redaction, saved.Push
	}
	if !config.RedactionLevelSupported(current.Redaction.Level) {
		return nil, settingsMistake(config.NothingPublished, h.configPath, unsupportedLevel(current.Redaction.Level))
	}
	return &current, nil
}

// unsupportedLevel is the mistake of a saved level this version cannot apply.
func unsupportedLevel(level redact.RedactionLevel) error {
	return fmt.Errorf("redaction.level is %s, which this version can't apply; use %s", level, config.RecommendedRedactionLevel)
}

// settingsMistake is the shared error about the settings file, on one line.
func settingsMistake(outcome, path string, err error) error {
	mistake := &config.Mistake{Outcome: outcome, Err: err}
	if path != "" {
		mistake.File = discovery.DisplayFolder(path)
	}
	return errors.New(mistake.OneLine())
}

// refusedPush answers a publish that a mistake in the settings stopped. It is
// the answer the contract has for a session that was not sent: the content step
// failed with the reason, and no collective step ran.
func refusedPush(request schema.SyncPushRequest, reason error) schema.SyncPushResponse {
	response := schema.SyncPushResponse{Errors: len(request.SessionIDs), Sessions: make([]schema.SyncPushSessionResult, 0, len(request.SessionIDs))}
	for _, id := range request.SessionIDs {
		steps := []schema.SyncPushStepResult{{Step: schema.SyncPushStepContent, Outcome: schema.SyncPushStepFailed, Reason: reason.Error()}}
		if request.Collectives != nil {
			for _, change := range []struct {
				step schema.SyncPushStep
				ids  []schema.VillageUUID
			}{{schema.SyncPushStepAddCollective, request.Collectives.Add}, {schema.SyncPushStepRemoveCollective, request.Collectives.Remove}} {
				for _, collective := range change.ids {
					steps = append(steps, schema.SyncPushStepResult{Step: change.step, CollectiveID: &collective, Outcome: schema.SyncPushStepNotAttempted})
				}
			}
		}
		response.Sessions = append(response.Sessions, schema.SyncPushSessionResult{SessionID: id, Status: schema.SyncPushSessionError, Error: reason.Error(), Steps: steps})
	}
	return response
}
