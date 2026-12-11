package ingest

import (
	"context"
	"encoding/json"

	"github.com/peasant-labs/schema"
)

// MetricInput is one owned database view used by a metrics computation.
// Existing output and parser bookkeeping are excluded from DatabaseHash.
type MetricInput struct {
	SessionID    SessionID
	Entries      []schema.SessionEntry
	Seed         *StatsInfo
	Harness      Harness
	ProjectPath  string
	StartMS      int64
	EndMS        int64
	StoredModels bool
	Model        *MetricModel
	IndexState   *SessionIndexState `json:"-"`
	Existing     *SessionMetrics    `json:"-"`
	// Retained contains native captured values the derived upsert preserves
	// when a computation has no replacement. It is compared at save time but
	// excluded from the input digest to avoid derived output hashing itself.
	Retained     *RetainedMetricValues `json:"-"`
	DatabaseHash string                `json:"-"`
	// GenerationID binds a computation to the active managed generation it
	// captured. It is empty for a stored V1 session, so the stored input
	// hash is unchanged, and it is folded into Hash for a generation-backed
	// session: a computation captured before an activation cannot save after it,
	// because the captured generation no longer matches the stored one.
	GenerationID string `json:"generationID,omitempty"`
	// SourcePath carries sessions.source_path so external session-name probes
	// run outside SQLite write transactions without perturbing DatabaseHash.
	SourcePath string `json:"-"`
	// SessionNames carries indexed session name candidates collected from
	// indexed transcript entries inside the database snapshot.
	SessionNames *SessionNameCandidates `json:"sessionNames,omitempty"`
}

// RetainedMetricValues is the nullable subset shared by captured stats and metrics.
type RetainedMetricValues struct {
	DurationMinutes *float64
	SubagentCount   *int
	OutputTokens    *int
	ToolCalls       *int
}

// MetricModel contains only consumed model identity, context and prices.
// Missing rows/prices remain unknown; model synchronization time is not input.
type MetricModel struct {
	ModelID               string
	ProviderKey           string
	ContextWindow         *int
	CostInputPerMTok      *float64
	CostOutputPerMTok     *float64
	CostReasoningPerMTok  *float64
	CostCacheReadPerMTok  *float64
	CostCacheWritePerMTok *float64
}

type MetricInputStore interface {
	ReadMetricInput(context.Context, SessionID, bool) (*MetricInput, error)
	SaveMetricsForInput(context.Context, *MetricInput, *SessionMetrics) error
}

func (input *MetricInput) Hash() (string, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	return schema.ComputeTranscriptHash(data), nil
}

// MetricOutputHash excludes the completion clock and the loaded turn count,
// and includes the algorithm. The turn count is producer state carried on the
// session (the conversation turn count), not an output of the metric engine;
// it is read from the store's count column on every read, so hashing it would
// make a stored output look stale the moment the count is loaded.
func MetricOutputHash(metrics *SessionMetrics) (string, error) {
	output := metrics.QualityMetrics
	output.ComputedAt = nil
	output.TurnCount = nil
	// These established NOT NULL SQLite columns store absent flags as false.
	// Hash that stored meaning so empty/minimal computations survive a reread.
	absent := false
	if output.M7SpecHasExamples == nil {
		output.M7SpecHasExamples = &absent
	}
	if output.M7SpecHasConstraints == nil {
		output.M7SpecHasConstraints = &absent
	}
	data, err := json.Marshal(output)
	if err != nil {
		return "", err
	}
	return schema.ComputeTranscriptHash(data), nil
}

// MetricModelID chooses the dominant recorded model with a stable tie break.
func MetricModelID(entries []schema.SessionEntry) string {
	counts := make(map[string]int)
	for _, entry := range entries {
		if entry.Extra == nil {
			continue
		}
		var extra struct {
			ModelID string `json:"model_id"`
		}
		if json.Unmarshal([]byte(*entry.Extra), &extra) == nil && extra.ModelID != "" {
			counts[extra.ModelID]++
		}
	}
	var best string
	for id, count := range counts {
		if count > counts[best] || count == counts[best] && id < best {
			best = id
		}
	}
	return best
}
