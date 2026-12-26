package ingest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type writeAdvisoryReporterKey struct{}

// WithWriteAdvisoryReporter lets a store lane retain a nonfatal advisory in
// the harvest report even when an interactive progress renderer mutes slog.
// The reporter must be safe for concurrent staging workers.
func WithWriteAdvisoryReporter(ctx context.Context, report func(DiagnosticEntry)) context.Context {
	return context.WithValue(ctx, writeAdvisoryReporterKey{}, report)
}

// ReportWriteAdvisory returns false when no harvest reporter is attached, so
// standalone store callers can fall back to their normal logging surface.
func ReportWriteAdvisory(ctx context.Context, diagnostic DiagnosticEntry) bool {
	report, ok := ctx.Value(writeAdvisoryReporterKey{}).(func(DiagnosticEntry))
	if !ok || report == nil {
		return false
	}
	report(diagnostic)
	return true
}

// newerPeasantRemedy is the remedy of a refusal that only a newer build ends.
const newerPeasantRemedy = "Upgrade Peasant to a build compatible with the recorded producer/schema version."

// NewerPeasantSessions names the sessions a run did not read again because a
// newer build saved them. Their stored artifacts were not replaced.
func NewerPeasantSessions(diagnostics []DiagnosticEntry) []SessionID {
	var ids []SessionID
	for _, diagnostic := range diagnostics {
		if id, ok := newerPeasantSession(diagnostic); ok && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// OtherDiagnostics are the ones that neither NewerPeasantSessions nor Unindexed
// stands for.
func (r *PipelineResult) OtherDiagnostics() []DiagnosticEntry {
	return slices.DeleteFunc(slices.Clone(r.Diagnostics), func(diagnostic DiagnosticEntry) bool {
		_, ok := newerPeasantSession(diagnostic)
		return ok || slices.Contains(r.Unindexed.Diagnostics, diagnostic)
	})
}

// Unindexed names sessions a run left without an index, and the diagnostics
// that say why. A session with an older finished index still serves it and is
// not here.
type Unindexed struct {
	Sessions    []SessionID
	Diagnostics []DiagnosticEntry
}

// unindexedReasons are the diagnostics of a session whose transcript could not
// be read, neither from its source nor from the saved copy.
var unindexedReasons = []OutcomeReason{
	OutcomeReasonContentRecoveryUnavailable, OutcomeReasonPairRepairUnavailable, OutcomeReasonMetricsIncomplete,
}

// unindexed reads, after the run, which of the sessions it reported hold no
// finished index. A session that failed is reported with its reason, and one
// whose state cannot be read keeps its diagnostics, so both are left out.
func (p *Pipeline) unindexed(ctx context.Context, results []SessionResult) Unindexed {
	reader, ok := p.metricsStore.(SessionIndexStateReader)
	if !ok {
		return Unindexed{}
	}
	p.diagnosticsMu.Lock()
	reported := map[SessionID][]DiagnosticEntry{}
	for entry := range p.diagnosticSessions {
		if slices.Contains(unindexedReasons, diagnosticOutcomeReason(entry.diagnostic)) {
			reported[entry.sessionID] = append(reported[entry.sessionID], entry.diagnostic)
		}
	}
	p.diagnosticsMu.Unlock()
	for _, result := range results {
		if result.Failure() != nil {
			delete(reported, result.SessionID)
		}
	}
	var left Unindexed
	for id, diagnostics := range reported {
		// The answer is about the store, not the run, so a stop does not end it.
		state, err := reader.ReadIndexState(context.WithoutCancel(ctx), id)
		if err != nil || state == nil || state.Completed() {
			continue
		}
		left.Sessions = append(left.Sessions, id)
		left.Diagnostics = append(left.Diagnostics, diagnostics...)
	}
	slices.Sort(left.Sessions)
	return left
}

func newerPeasantSession(diagnostic DiagnosticEntry) (SessionID, bool) {
	if diagnostic.Remediation != newerPeasantRemedy {
		return "", false
	}
	id, err := NewSessionID(diagnostic.Location)
	return id, err == nil
}

// MetadataRefusal is the entry for managed metadata this build does not read.
func MetadataRefusal(location string, err error) DiagnosticEntry {
	remedy := "Restore readable, compatible managed metadata and retry."
	var schemaErr *UnsupportedMetadataVersionError
	var adapterErr *AdapterVersionError
	if errors.As(err, &schemaErr) || errors.As(err, &adapterErr) && adapterErr.Version > 0 {
		remedy = newerPeasantRemedy
	}
	return DiagnosticEntry{ErrorType: "metadata_refused", Location: location, Message: err.Error(), Remediation: remedy}
}

// reportMetadataRefusal retains nonfatal warnings independently from slog,
// which interactive callers may suppress while rendering progress.
func (p *Pipeline) reportMetadataRefusal(location string, err error) {
	diagnostic := MetadataRefusal(location, err)
	p.reportDiagnostic(diagnostic)
	// Only a literal session identity is associated here; managed paths are
	// intentionally not parsed to infer ownership.
	if sid, err := NewSessionID(location); err == nil {
		p.reportSessionDiagnostic(sid, diagnostic)
	}
}

// reportDiagnostic reports one entry to the user, once.
//
// Identical entries collapse: "exactly one warning for one cause" rests on
// EQUALITY BY VALUE of the whole entry, so several paths that meet the same
// cause must build the same entry: same type, same location, same message,
// same remedy. Two reporters that describe one refusal in different words, or
// that name the same file by different paths, produce two warnings for the
// user however alike they read. Route a shared cause through its own reporter
// (reportMetadataRefusal for stored-metadata compatibility) rather than
// restating it at each site.
func (p *Pipeline) reportDiagnostic(diagnostic DiagnosticEntry) {
	p.diagnosticsMu.Lock()
	defer p.diagnosticsMu.Unlock()
	if p.diagnosticSet == nil {
		p.diagnosticSet = make(map[DiagnosticEntry]struct{})
	}
	if _, seen := p.diagnosticSet[diagnostic]; seen {
		return
	}
	p.diagnosticSet[diagnostic] = struct{}{}
	p.diagnostics = append(p.diagnostics, diagnostic)
}

func (p *Pipeline) reportIndexRefusal(sessionID SessionID, err error) {
	p.reportSessionDiagnostic(sessionID, DiagnosticEntry{
		ErrorType: "index_refused", Location: string(sessionID),
		Message:     fmt.Sprintf("index session %s: %v; this attempt preserved the last successful index", sessionID, err),
		Remediation: "Use a compatible Peasant build or fix the reported parser/input/store problem, then retry harvest.",
	})
}

func (p *Pipeline) resetDiagnostics() {
	p.diagnosticsMu.Lock()
	defer p.diagnosticsMu.Unlock()
	p.diagnostics = nil
	p.diagnosticSet = nil
	p.diagnosticSessions = nil
	p.unrecoveredContent = nil
	p.discoveryDiagnostics = nil
	p.refreshReasons = nil
}

func (p *Pipeline) snapshotDiagnostics() []DiagnosticEntry {
	p.diagnosticsMu.Lock()
	defer p.diagnosticsMu.Unlock()
	diagnostics := slices.Clone(p.diagnostics)
	slices.SortFunc(diagnostics, func(a, b DiagnosticEntry) int {
		if order := strings.Compare(a.Location, b.Location); order != 0 {
			return order
		}
		return strings.Compare(a.Message, b.Message)
	})
	return diagnostics
}
