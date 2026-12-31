package push

import (
	"context"
	"errors"
	"fmt"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// readPublicationInput captures database-authoritative content and verifies
// that selection still refers to this captured session. Eligibility remains an
// explicit ValidatePublicationInput call at the publication boundary.
//
// With LastGood set, the read is the explicit last-good form: it bypasses only
// the latest-attempt refusal and reads the last-good authority through the
// unchanged active read. Every other check below is unchanged.
func (p *Pipeline) readPublicationInput(ctx context.Context, candidate ingest.PushSessionRow) (ingest.PublicationInputBundle, *schema.SessionDetailPayload, error) {
	var selection ingest.SessionReadSelection
	if p.runCfg.LastGood {
		selection = ingest.SessionReadSelection{LastGood: true}
	}
	input, detail, err := p.loadInput(ctx, candidate.SessionID, selection)
	if err != nil || input.Readiness != ingest.PublicationReady {
		return input, nil, err
	}
	meta := input.Metadata
	if string(meta.SessionID) != candidate.SessionID || string(meta.Project.Hash) != candidate.ProjectHash ||
		string(meta.ModelHarness) != candidate.ModelHarness {
		return input, nil, fmt.Errorf("capture session %s for publication: its recorded identity changed after selection; no content was prepared; retry the push to select its current project and harness", candidate.SessionID)
	}
	if p.runCfg.Repository != nil && !p.runCfg.Repository.Admits(string(meta.Project.Hash)) {
		return input, nil, fmt.Errorf("capture session %s for publication: its current project is outside the requested repository; no content was prepared; retry within the selected repository", candidate.SessionID)
	}
	if p.runCfg.Selection != nil {
		if p.runCfg.selectionDecision(meta.SessionID) != ingest.BranchMatchYes ||
			stringValue(meta.Git.Branch) != stringValue(candidate.GitBranch) ||
			ingest.NormalizeRemoteForMatch(stringValue(meta.Git.Remote)) != ingest.NormalizeRemoteForMatch(candidate.GitRemote) ||
			input.ProjectPath != candidate.ProjectPath {
			return input, nil, fmt.Errorf("capture session %s for publication: its project or branch no longer matches the prepared selection; no content was prepared; retry the push to refresh selection decisions", candidate.SessionID)
		}
	}
	return input, detail, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// loadInput reads the session as it is now, or the copy the person reviewed.
func (p *Pipeline) loadInput(ctx context.Context, sessionID string, selection ingest.SessionReadSelection) (ingest.PublicationInputBundle, *schema.SessionDetailPayload, error) {
	if p.reviewedOutputs == nil {
		return LoadPublicationInputWithFiles(ctx, p.store, sessionID, selection, p.files)
	}
	reviewed, err := LoadReviewedCopyWithFiles(ctx, p.reviewedCopies, sessionID, true, p.files)
	if errors.Is(err, store.ErrNoReview) || errors.Is(err, store.ErrChoiceWithoutEntry) {
		return ingest.PublicationInputBundle{}, nil, ErrNotAsReviewed
	}
	if err != nil {
		return ingest.PublicationInputBundle{}, nil, err
	}
	return reviewed.Input, reviewed.Detail, nil
}
