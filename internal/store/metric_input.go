package store

import (
	"context"
	"fmt"
	"reflect"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

var _ ingest.MetricInputStore = (*Store)(nil)

func (s *Store) ReadMetricInput(ctx context.Context, sid ingest.SessionID, includeModels bool) (_ *ingest.MetricInput, retErr error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&retErr)
	return s.readMetricInputOnConn(ctx, conn, sid, includeModels)
}

func (s *Store) readMetricInputOnConn(ctx context.Context, conn *sqlite.Conn, sid ingest.SessionID, includeModels bool) (*ingest.MetricInput, error) {
	input := &ingest.MetricInput{SessionID: sid, StoredModels: includeModels}
	var err error
	input.IndexState, err = readIndexStateOnConn(conn, sid)
	if err != nil {
		return nil, err
	}
	if input.IndexState == nil {
		return nil, fmt.Errorf("read metric input for session %s: session is not stored; no metrics changed; harvest the session before computing", sid)
	}
	input.Entries, err = s.listEntriesOnConn(conn, sid)
	if err != nil {
		return nil, err
	}
	missingIndexStamp := !input.IndexState.Completed()
	missingIndexIdentity := input.IndexState.IndexVersion == nil || input.IndexState.SessionEntriesHash == nil
	if len(input.Entries) == 0 && (missingIndexStamp || missingIndexIdentity) {
		return nil, fmt.Errorf("read metric input for session %s: empty entries have no completed index; prior metrics were preserved; index the session before retrying", sid)
	}
	input.Seed, err = readMetricSeedOnConn(conn, schema.SessionID(sid))
	if err != nil {
		return nil, err
	}
	input.Harness, input.ProjectPath, err = getTitleContextOnConn(conn, sid)
	if err != nil {
		return nil, err
	}
	// The active generation binds this computation to the managed projection it
	// captured. It is read in the same snapshot as the entries, so a save after
	// an activation that replaced the generation is refused instead of folding
	// one generation's metrics into another generation's title and counts.
	var sourcePath string
	err = sqlitex.Execute(conn, "SELECT start_ms, end_ms, active_generation_id, source_path FROM sessions WHERE session_id = ?", &sqlitex.ExecOptions{
		Args: []any{string(sid)}, ResultFunc: func(stmt *sqlite.Stmt) error {
			input.StartMS, input.EndMS = stmt.ColumnInt64(0), stmt.ColumnInt64(1)
			if stmt.ColumnType(2) != sqlite.TypeNull {
				input.GenerationID = stmt.ColumnText(2)
			}
			if stmt.ColumnType(3) != sqlite.TypeNull {
				sourcePath = stmt.ColumnText(3)
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	sessionNames, err := ingest.CollectSessionNames(ctx, input.Harness, sid, sourcePath, input.Entries)
	if err != nil {
		return nil, err
	}
	if !sessionNames.IsEmpty() {
		input.SessionNames = &sessionNames
	}
	if input.GenerationID != "" {
		err = sqlitex.Execute(conn, `SELECT duration_ms, subagent_count, tokens_out, tool_call_count FROM session_captured_stats WHERE session_id = ?`, &sqlitex.ExecOptions{
			Args: []any{string(sid)},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				values := &ingest.RetainedMetricValues{}
				if stmt.ColumnType(0) != sqlite.TypeNull {
					duration := ingest.DurationMsToMinutes(stmt.ColumnInt64(0))
					values.DurationMinutes = &duration
				}
				values.SubagentCount = nullableIntCol(stmt, 1)
				values.OutputTokens = nullableIntCol(stmt, 2)
				values.ToolCalls = nullableIntCol(stmt, 3)
				input.Retained = values
				return nil
			},
		})
		if err != nil {
			return nil, err
		}
	}
	input.Existing, err = getMetricsOnConn(conn, sid)
	if err != nil {
		return nil, err
	}
	if includeModels {
		input.Model, err = metricModelOnConn(conn, ingest.MetricModelID(input.Entries))
		if err != nil {
			return nil, err
		}
	}
	input.DatabaseHash, err = input.Hash()
	return input, err
}

func metricModelOnConn(conn *sqlite.Conn, modelID string) (*ingest.MetricModel, error) {
	if modelID == "" {
		return nil, nil
	}
	var model *ingest.MetricModel
	err := sqlitex.Execute(conn, `SELECT model_id, provider_key, context_window,
cost_input_per_mtok, cost_output_per_mtok, cost_reasoning_per_mtok,
cost_cache_read_per_mtok, cost_cache_write_per_mtok FROM models WHERE model_id = ?
ORDER BY CASE provider_key WHEN '' THEN 0 WHEN 'anthropic' THEN 1 WHEN 'openai' THEN 2 WHEN 'google' THEN 3 ELSE 4 END, provider_key
LIMIT 1`, &sqlitex.ExecOptions{Args: []any{modelID}, ResultFunc: func(stmt *sqlite.Stmt) error {
		model = &ingest.MetricModel{ModelID: stmt.ColumnText(0), ProviderKey: stmt.ColumnText(1)}
		if stmt.ColumnType(2) != sqlite.TypeNull {
			value := stmt.ColumnInt(2)
			model.ContextWindow = &value
		}
		for index, field := range []**float64{&model.CostInputPerMTok, &model.CostOutputPerMTok, &model.CostReasoningPerMTok, &model.CostCacheReadPerMTok, &model.CostCacheWritePerMTok} {
			if stmt.ColumnType(index+3) != sqlite.TypeNull {
				value := stmt.ColumnFloat(index + 3)
				*field = &value
			}
		}
		return nil
	}})
	return model, err
}

// SaveMetricsForInput validates captured database inputs and prior output inside
// the same write transaction as the new values, algorithm and hashes.
func (s *Store) SaveMetricsForInput(ctx context.Context, expected *ingest.MetricInput, metrics *ingest.SessionMetrics) (retErr error) {
	if expected == nil || metrics == nil {
		return fmt.Errorf("save computed metrics: missing captured input or completion evidence; no values changed; capture and compute the session again")
	}
	invalidComputeVersion := metrics.ComputeVersion == nil || *metrics.ComputeVersion < 1
	missingCompletion := metrics.ComputedAt == nil || metrics.InputHash == nil || metrics.OutputHash == nil
	if expected.SessionID != metrics.SessionID || invalidComputeVersion || missingCompletion {
		return fmt.Errorf("save computed metrics: missing captured input or completion evidence; no values changed; capture and compute the session again")
	}
	inputHash, err := expected.Hash()
	if err != nil || inputHash != expected.DatabaseHash {
		return fmt.Errorf("save metrics for session %s: captured database input was modified; no values changed; capture and compute the session again", metrics.SessionID)
	}
	outputHash, err := ingest.MetricOutputHash(metrics)
	if err != nil || outputHash != *metrics.OutputHash {
		return fmt.Errorf("save metrics for session %s: output differs from its computation hash; no values changed; recompute before retrying", metrics.SessionID)
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return err
	}
	defer s.pool.Put(conn)
	end, err := sqlitex.ImmediateTransaction(conn)
	if err != nil {
		return err
	}
	defer end(&retErr)
	current, err := s.readMetricInputOnConn(ctx, conn, expected.SessionID, expected.StoredModels)
	if err != nil {
		return err
	}
	if current.Existing != nil && current.Existing.ComputeVersion != nil && *current.Existing.ComputeVersion > *metrics.ComputeVersion {
		return fmt.Errorf("save metrics for session %s: stored compute version is newer; prior values and producer were preserved; upgrade Peasant before retrying", metrics.SessionID)
	}
	if current.DatabaseHash != expected.DatabaseHash || !reflect.DeepEqual(current.Existing, expected.Existing) || !reflect.DeepEqual(current.Retained, expected.Retained) {
		return fmt.Errorf("save metrics for session %s: captured inputs or prior result changed during computation; current values were preserved; retry metrics with a fresh snapshot", metrics.SessionID)
	}
	if err := saveMetricsOnConn(conn, metrics, metrics.InputHash, metrics.OutputHash); err != nil {
		return err
	}
	saved, err := getMetricsOnConn(conn, metrics.SessionID)
	if err != nil {
		return err
	}
	if saved == nil {
		return fmt.Errorf("save metrics for session %s: saved values are unavailable; prior values were preserved; retry the harvest", metrics.SessionID)
	}
	savedHash, err := ingest.MetricOutputHash(saved)
	if err != nil || savedHash != *metrics.OutputHash {
		return fmt.Errorf("save metrics for session %s: stored values differ from computed output; prior values were preserved; retry the harvest", metrics.SessionID)
	}
	return nil
}
