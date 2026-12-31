package push

import (
	"context"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/schema"
)

// FileDecider says what decided about the loaded files of one kind.
type FileDecider string

const (
	// DecidedNow is an answer or a flag of this run.
	DecidedNow FileDecider = "this_run"
	// DecidedBefore is the choice kept for the transcript.
	DecidedBefore FileDecider = "saved_choice"
	// DecidedBySetting is an "always" setting.
	DecidedBySetting FileDecider = "setting"
	// DecidedByNobody is the fallback: nobody chose, so the files are left out.
	DecidedByNobody FileDecider = "nobody"
)

// LoadedFilePolicy decides which instruction and memory files stay in what
// leaves this computer. The review, the publish, the dry run, the preview and
// the export all ask it, so they cannot disagree. The zero value leaves all out.
type LoadedFilePolicy struct {
	// Setting is the standing choice of the configuration.
	Setting SavedFileChoice
	// Now is the choice made for this run, by a flag or an answer. An empty
	// choice is none.
	Now SavedFileChoice
	// Answer is what the person said about the files nobody had decided about. It
	// never changes a choice kept for a transcript, or an "always" setting.
	Answer SavedFileChoice
	// Choices are the ones kept for each transcript.
	Choices LoadedFileChoices
}

// NewLoadedFilePolicy reads the settings of cfg and the choices kept so far.
func NewLoadedFilePolicy(cfg *config.Config, choices LoadedFileChoices) LoadedFilePolicy {
	return LoadedFilePolicy{Setting: SavedFileChoice{Instructions: cfg.Push.InstructionFiles, Memory: cfg.Push.MemoryFiles}, Choices: choices}
}

// decide answers for one kind. What the person says now wins. Between the
// setting and the choice kept for the transcript, the one that leaves the files
// out wins.
func (p LoadedFilePolicy) decide(sessionID string, kind loadedfiles.Kind) (bool, FileDecider) {
	setting, saved := p.Setting.of(kind), p.Choices.saved[sessionID].of(kind)
	switch now := p.Now.of(kind); {
	case now != config.LoadedFileAsk:
		return now == config.LoadedFileInclude, DecidedNow
	case setting == config.LoadedFileLeaveOut:
		return false, DecidedBySetting
	case saved != config.LoadedFileAsk:
		return saved == config.LoadedFileInclude, DecidedBefore
	case setting == config.LoadedFileInclude:
		return true, DecidedBySetting
	case p.Answer.of(kind) != config.LoadedFileAsk:
		return p.Answer.of(kind) == config.LoadedFileInclude, DecidedNow
	}
	return false, DecidedByNobody
}

// Keep is the decision about one session.
func (p LoadedFilePolicy) Keep(sessionID string) loadedfiles.Keep {
	instructions, _ := p.decide(sessionID, loadedfiles.Instructions)
	memory, _ := p.decide(sessionID, loadedfiles.Memory)
	return loadedfiles.Keep{Instructions: instructions, Memory: memory}
}

// LeaveOutFunc returns the entries of a session as they leave this computer.
type LeaveOutFunc func(sessionID string, entries []schema.SessionEntry) []schema.SessionEntry

// LeaveOut is the decision applied to entries read another way than a publish
// reads them, such as for the preview and the review in the terminal. Those reads
// do not say who wrote an entry, so it is looked up. A session that cannot be
// published yet has no such record, and the rule then decides without it.
func (p LoadedFilePolicy) LeaveOut(ctx context.Context, reader ingest.PublicationInputReader) LeaveOutFunc {
	return func(sessionID string, entries []schema.SessionEntry) []schema.SessionEntry {
		var marks map[int]entryMark
		if id, err := ingest.NewSessionID(sessionID); err == nil {
			_ = reader.WithCommittedPublicationInput(ctx, id, func(input ingest.PublicationInputBundle) error {
				marks = generationMarks(input.Generation)
				return nil
			})
		}
		return leaveOutOfEntries(entries, marks, func(marked []schema.SessionEntry) []schema.SessionEntry {
			left, _ := loadedfiles.LeaveOut(marked, p.Keep(sessionID))
			return left
		})
	}
}

// Undecided returns the files of the sessions nobody has decided about yet, the
// ones a person is asked about.
func (p LoadedFilePolicy) Undecided(ctx context.Context, reader ingest.PublicationInputReader, sessionIDs []string) (loadedfiles.Found, error) {
	var undecided loadedfiles.Found
	for _, id := range sessionIDs {
		var kinds []loadedfiles.Kind
		for _, kind := range []loadedfiles.Kind{loadedfiles.Instructions, loadedfiles.Memory} {
			if _, by := p.decide(id, kind); by == DecidedByNobody {
				kinds = append(kinds, kind)
			}
		}
		if len(kinds) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return loadedfiles.Found{}, err
		}
		// A session that cannot be read is not published, and the push says why.
		input, _, err := LoadPublicationInput(ctx, reader, id)
		if err != nil {
			continue
		}
		for _, kind := range kinds {
			undecided.Merge(input.LoadedFiles.Only(kind))
		}
	}
	return undecided, nil
}

// LoadedFilesOfKind is what a run did with the files of one kind in one session.
type LoadedFilesOfKind struct {
	Kind     loadedfiles.Kind
	Count    int
	Files    string
	Included bool
	Decided  FileDecider
}

// LoadedFilesResult is what a run did with the loaded files of one session.
type LoadedFilesResult struct {
	Found loadedfiles.Found
	Kinds []LoadedFilesOfKind
	// StillPublished says that Village holds the transcript with files nobody
	// decided about. The transcript did not change since, so this run did not
	// send it again.
	StillPublished bool
}

// Result says what the decision does to the files a session holds.
func (p LoadedFilePolicy) Result(sessionID string, found loadedfiles.Found) LoadedFilesResult {
	keep := p.Keep(sessionID)
	if keep.Instructions && keep.Memory {
		// Data of an unknown kind stays only then.
		found.UnknownKinds = nil
	}
	result := LoadedFilesResult{Found: found}
	leftOut := found.LeftOut(keep)
	for _, kind := range []loadedfiles.Kind{loadedfiles.Instructions, loadedfiles.Memory} {
		_, by := p.decide(sessionID, kind)
		all, out := found.Only(kind), leftOut.Only(kind)
		switch {
		case out.Count(kind) > 0:
			result.Kinds = append(result.Kinds, LoadedFilesOfKind{Kind: kind, Count: out.Count(kind), Files: out.List(), Decided: by})
		case all.Count(kind) > 0:
			result.Kinds = append(result.Kinds, LoadedFilesOfKind{Kind: kind, Count: all.Count(kind), Files: all.List(), Included: true, Decided: by})
		}
	}
	return result
}

// onlyByDefault reports whether files are left out and nobody asked for it.
func (r LoadedFilesResult) onlyByDefault() bool {
	leftOut := len(r.Found.UnknownKinds) > 0
	for _, kind := range r.Kinds {
		if !kind.Included {
			if kind.Decided != DecidedByNobody {
				return false
			}
			leftOut = true
		}
	}
	return leftOut
}

// WithLoadedFiles gives the run its choices about loaded files. A run without
// them applies the settings alone.
func WithLoadedFiles(policy LoadedFilePolicy) PipelineOption {
	return func(p *Pipeline) { p.files = policy }
}

// unchangedWithFiles reports whether Village holds the session as it is, but
// with the files that this run leaves out because nobody chose. Such a transcript
// was published before Peasant left them out, and changes only when a person
// updates it or the session itself changes. A session this version published is
// in the saved choices, so it is never read twice.
func (p *Pipeline) unchangedWithFiles(ctx context.Context, sess ingest.PushSessionRow, files LoadedFilesResult, license schema.License, emit schema.PushContractVersion) bool {
	if _, known := p.files.Choices.saved[sess.SessionID]; known || p.runCfg.Force || sess.PushedAt == nil || !files.onlyByDefault() {
		return false
	}
	before := *p
	before.runCfg.DryRun, before.runCfg.UpdateHold = true, nil
	before.runCfg.ChangeVisibility = false
	before.files.Now = SavedFileChoice{Instructions: config.LoadedFileInclude, Memory: config.LoadedFileInclude}
	forecast := before.pushSession(perf.ContextWithRecorder(ctx, perf.Nop{}), sess, "", license, emit, RemoteCapabilitySupport{}, "")
	return forecast.Status == PushStatusSkipped
}

// keepFileChoices saves what was decided about the files of each transcript this
// run left on Village, for its later updates.
func (p *Pipeline) keepFileChoices(result *PushResult) error {
	choices := map[string]SavedFileChoice{}
	for _, session := range result.Sessions {
		published := session.Status == PushStatusNew || session.Status == PushStatusUpdated || session.Status == PushStatusSkipped
		if p.runCfg.DryRun || !published || session.LoadedFiles.StillPublished || len(session.LoadedFiles.Kinds) == 0 {
			continue
		}
		before, known := p.files.Choices.saved[session.SessionID]
		choice := before
		for _, kind := range session.LoadedFiles.Kinds {
			if kind.Decided != DecidedNow {
				continue
			}
			now := config.LoadedFileLeaveOut
			if kind.Included {
				now = config.LoadedFileInclude
			}
			if kind.Kind == loadedfiles.Memory {
				choice.Memory = now
			} else {
				choice.Instructions = now
			}
		}
		if !known || choice != before {
			choices[session.SessionID] = choice
		}
	}
	return p.files.Choices.save(choices)
}
