package ingest

import (
	"encoding/json"
	"fmt"
)

// OpenCode compaction rows are a union on status. The kept text is optional:
// newer rows reference it from metadata.recent (or rebuild it from
// metadata.keepID), while the older shape carries a top-level recent string.
// Neither is required. A provider-native compaction stores its replacement
// window in native.messages, including one encrypted provider checkpoint that
// only the producing model can replay; that checkpoint is never stored or
// published. These helpers are the one reading of those fields, shared by the
// managed projection, the provenance decoder, and the structural normalizer.

// The OpenCode discriminator for a compaction message and the part type the
// managed projection writes for a completed summary. They are the same wire
// token, but they name different vocabularies (message row kind and content
// part kind), so each has its own constant.
const (
	openCodeCompactionMessageType = "compaction"
	openCodeCompactionPartType    = "compaction"
)

// openCodeCompactionKeptText returns the text a summary kept verbatim. The
// older top-level recent wins when present; otherwise metadata.recent is read
// when it is a string. A row that carries neither contributes no kept text.
func openCodeCompactionKeptText(recent string, metadata map[string]json.RawMessage) string {
	if recent != "" {
		return recent
	}
	if raw, present := metadata["recent"]; present {
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			return text
		}
	}
	return ""
}

// openCodeCompactionNativeMessageCount reports whether a compaction carries a
// provider-native replacement window and how many messages it holds. The
// window lives in native.messages on current rows; providerContext was the
// pre-v2.1 name for the same field. Only the count is retained; the encrypted
// checkpoint inside the window is never copied into stored content.
func openCodeCompactionNativeMessageCount(native, providerContext map[string]json.RawMessage) (int, bool) {
	for _, fields := range []map[string]json.RawMessage{native, providerContext} {
		if len(fields) == 0 {
			continue
		}
		raw, present := fields["messages"]
		if !present {
			continue
		}
		var messages []json.RawMessage
		if err := json.Unmarshal(raw, &messages); err != nil {
			continue
		}
		return len(messages), true
	}
	return 0, false
}

// openCodeCompactionModelLabel names the provider and model of a compaction,
// or an explicit unknown when the row carries none.
func openCodeCompactionModelLabel(model *openCodeCurrentModel) string {
	if model == nil {
		return "an unknown provider/model"
	}
	switch {
	case model.ProviderID != "" && model.ID != "":
		return model.ProviderID + "/" + model.ID
	case model.ID != "":
		return model.ID
	case model.ProviderID != "":
		return model.ProviderID
	default:
		return "an unknown provider/model"
	}
}

// openCodeCompactionNativeNotice is the short system notice a provider-native
// compaction contributes instead of a blank row. It names the provider and
// model and the number of messages the provider kept.
func openCodeCompactionNativeNotice(model *openCodeCurrentModel, keptMessages int) string {
	return fmt.Sprintf("Provider-native compaction with %s kept %d message(s); the provider's encrypted checkpoint was not stored.", openCodeCompactionModelLabel(model), keptMessages)
}

// openCodeCompactionEmptyNotice is the notice a completed compaction with no
// summary text contributes. Without it the row would store an empty system
// entry that claims nothing was said.
func openCodeCompactionEmptyNotice(reason string) string {
	if reason == "" {
		return "Compaction completed without summary text; no summary was stored."
	}
	return fmt.Sprintf("Compaction (%s) completed without summary text; no summary was stored.", reason)
}

// openCodeCompactionNativeExtra is the entry extra a provider-native notice
// carries: the native marker, the model, the kept-message count, and the
// compaction's own cost and tokens. The encrypted checkpoint is never part of
// it.
func openCodeCompactionNativeExtra(model *openCodeCurrentModel, keptMessages int, cost *float64, tokens *openCodeCurrentTokens) (string, error) {
	extra := openCodeCompactionNativeExtraJSON{
		Native:           true,
		Model:            openCodeCompactionModelLabel(model),
		KeptMessageCount: keptMessages,
		Cost:             cost,
		Tokens:           tokens,
	}
	encoded, err := json.Marshal(extra)
	if err != nil {
		return "", fmt.Errorf("encode provider-native compaction extra: %w", err)
	}
	return string(encoded), nil
}

// openCodeCompactionNativeExtraJSON is the extra object a provider-native
// compaction notice stores. It is a struct so every field name is checked
// against the one writer.
type openCodeCompactionNativeExtraJSON struct {
	Native           bool                   `json:"native"`
	Model            string                 `json:"model"`
	KeptMessageCount int                    `json:"kept_message_count"`
	Cost             *float64               `json:"cost,omitempty"`
	Tokens           *openCodeCurrentTokens `json:"tokens,omitempty"`
}
