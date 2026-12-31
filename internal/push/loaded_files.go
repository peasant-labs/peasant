package push

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// FileDecider says what decided about the loaded files of one kind.
type FileDecider string

const (
	// DecidedNow is an answer or a flag of this run.
	DecidedNow FileDecider = "this_run"
	// DecidedBefore is the choice saved for the session.
	DecidedBefore FileDecider = "saved_choice"
	// DecidedBySetting is an "always" setting.
	DecidedBySetting FileDecider = "setting"
	// DecidedByNobody is the fallback: nobody chose, so the files are left out.
	DecidedByNobody FileDecider = "nobody"
)

var loadedFileKinds = []loadedfiles.Kind{loadedfiles.Instructions, loadedfiles.Memory}

// choiceKindOf is how the saved choices of a session name a kind of file.
func choiceKindOf(kind loadedfiles.Kind) store.ChoiceKind {
	if kind == loadedfiles.Memory {
		return store.ChoiceMemory
	}
	return store.ChoiceInstructions
}

// FileChoices is a choice for each kind of loaded file. An empty choice is none.
type FileChoices struct {
	Instructions config.LoadedFileChoice
	Memory       config.LoadedFileChoice
}

func (c FileChoices) of(kind loadedfiles.Kind) config.LoadedFileChoice {
	if kind == loadedfiles.Memory {
		return c.Memory
	}
	return c.Instructions
}

func (c *FileChoices) set(kind loadedfiles.Kind, choice config.LoadedFileChoice) {
	if kind == loadedfiles.Memory {
		c.Memory = choice
		return
	}
	c.Instructions = choice
}

// FileChoicesFor returns the choices that give a decision.
func FileChoicesFor(keep loadedfiles.Keep) FileChoices {
	choice := func(included bool) config.LoadedFileChoice {
		if included {
			return config.LoadedFileInclude
		}
		return config.LoadedFileLeaveOut
	}
	return FileChoices{Instructions: choice(keep.Instructions), Memory: choice(keep.Memory)}
}

// SavedFileChoices are the choices about loaded files among the ones a person
// saved for a session.
func SavedFileChoices(saved redactchoice.Set) FileChoices {
	of := func(kind store.ChoiceKind) config.LoadedFileChoice {
		switch {
		case slices.Contains(saved.LeaveOut, string(kind)):
			return config.LoadedFileLeaveOut
		case slices.Contains(saved.Include, string(kind)):
			return config.LoadedFileInclude
		}
		return config.LoadedFileAsk
	}
	return FileChoices{Instructions: of(store.ChoiceInstructions), Memory: of(store.ChoiceMemory)}
}

// LoadedFilePolicy decides which instruction and memory files stay in what
// leaves this computer. The review, the publish, the dry run, the preview and
// the export all ask it, so they cannot disagree. Each brings the choices saved
// for the session. The zero value leaves out what nobody chose to include.
type LoadedFilePolicy struct {
	// Setting is the standing choice of the configuration.
	Setting FileChoices
	// Now is the choice made for this run by a flag.
	Now FileChoices
	// Answer is what the person said about the files nobody had decided about. It
	// changes neither a choice saved for another session nor what a setting says.
	Answer FileChoices
	// ByPerson says that a person publishes these sessions by hand and was shown
	// them without the files, so an earlier transcript is updated even when only
	// the files are gone.
	ByPerson bool
}

// NewLoadedFilePolicy reads the settings of cfg.
func NewLoadedFilePolicy(cfg *config.Config) LoadedFilePolicy {
	return LoadedFilePolicy{Setting: FileChoices{Instructions: cfg.Push.InstructionFiles, Memory: cfg.Push.MemoryFiles}}
}

// Decide answers for one kind of file in a session with these saved choices, and
// says what decided. What the person says now wins, then the choice saved for the
// session. The setting decides only where nobody chose.
func (p LoadedFilePolicy) Decide(saved FileChoices, kind loadedfiles.Kind) (included bool, by FileDecider) {
	for _, choice := range []struct {
		made config.LoadedFileChoice
		by   FileDecider
	}{
		{p.Now.of(kind), DecidedNow},
		{saved.of(kind), DecidedBefore},
		{p.Setting.of(kind), DecidedBySetting},
		{p.Answer.of(kind), DecidedNow},
	} {
		if choice.made != config.LoadedFileAsk {
			return choice.made == config.LoadedFileInclude, choice.by
		}
	}
	return false, DecidedByNobody
}

// Keep is the decision about a session with these saved choices.
func (p LoadedFilePolicy) Keep(saved FileChoices) loadedfiles.Keep {
	instructions, _ := p.Decide(saved, loadedfiles.Instructions)
	memory, _ := p.Decide(saved, loadedfiles.Memory)
	return loadedfiles.Keep{Instructions: instructions, Memory: memory}
}

// LeaveOutFunc returns the entries of a session as they leave this computer.
type LeaveOutFunc func(sessionID string, entries []schema.SessionEntry) []schema.SessionEntry

// LeaveOut is the decision applied to entries read another way than a publish
// reads them, such as for the preview in the terminal. Those reads do not say who
// wrote an entry, so it is looked up. A session that cannot be published yet has
// no such record, and the rule then decides without it.
func (p LoadedFilePolicy) LeaveOut(ctx context.Context, reader ingest.PublicationInputReader) LeaveOutFunc {
	return func(sessionID string, entries []schema.SessionEntry) []schema.SessionEntry {
		var (
			marks map[int]entryMark
			saved FileChoices
		)
		if id, err := ingest.NewSessionID(sessionID); err == nil {
			_ = reader.WithCommittedPublicationInput(ctx, id, func(input ingest.PublicationInputBundle) error {
				marks, saved = generationMarks(input.Generation), SavedFileChoices(input.Choices)
				return nil
			})
		}
		return leaveOutOfEntries(entries, marks, func(marked []schema.SessionEntry) []schema.SessionEntry {
			left, _ := loadedfiles.LeaveOut(marked, p.Keep(saved))
			return left
		})
	}
}

// Undecided returns the files of the sessions nobody has decided about yet, the
// ones a person is asked about.
func (p LoadedFilePolicy) Undecided(ctx context.Context, reader ingest.PublicationInputReader, sessionIDs []string) (loadedfiles.Found, error) {
	var undecided loadedfiles.Found
	open := slices.DeleteFunc(slices.Clone(loadedFileKinds), func(kind loadedfiles.Kind) bool {
		_, by := p.Decide(FileChoices{}, kind)
		return by != DecidedByNobody
	})
	if len(open) == 0 {
		return undecided, nil
	}
	for _, id := range sessionIDs {
		if err := ctx.Err(); err != nil {
			return loadedfiles.Found{}, err
		}
		// A session that cannot be read is not published, and the push says why.
		input, _, err := LoadPublicationInput(ctx, reader, id)
		if err != nil {
			continue
		}
		for _, kind := range open {
			if _, by := p.Decide(SavedFileChoices(input.Choices), kind); by == DecidedByNobody {
				undecided.Merge(input.LoadedFiles.Only(kind))
			}
		}
	}
	return undecided, nil
}

// FileReason says why files are left out that the choice about their kind would
// include. It is a part of a sentence a person reads.
type FileReason string

const (
	// ReasonSameText is about files in one text with files that are left out.
	ReasonSameText FileReason = "your agent stored instructions and memory as one text"
	// ReasonUnclear is about files whose kind the agent does not name.
	ReasonUnclear FileReason = "this could be memory"
)

// LoadedFilesOfKind is what a run did with files of one kind in one session. A
// kind has more than one of them when not all its files share a fate.
type LoadedFilesOfKind struct {
	Kind     loadedfiles.Kind
	Files    loadedfiles.Found
	Included bool
	Decided  FileDecider
	// Reason is set when the files go although the choice about their kind
	// includes them. Decided is then about the kind that takes them out.
	Reason FileReason
}

// LoadedFilesResult is what a run did with the loaded files of one session.
type LoadedFilesResult struct {
	Found loadedfiles.Found
	Kinds []LoadedFilesOfKind
	// StillPublished says that village holds the transcript with files nobody
	// decided about. The transcript did not change since, so this run did not
	// send it again.
	StillPublished bool
	// answered is what the person said about this session when asked.
	answered FileChoices
}

// Result says what the decision does to the files a session holds.
func (p LoadedFilePolicy) Result(saved FileChoices, found loadedfiles.Found) LoadedFilesResult {
	keep := p.Keep(saved)
	if keep.Instructions && keep.Memory {
		// Data of an unknown kind stays only then.
		found.UnknownKinds = nil
	}
	result := LoadedFilesResult{Found: found}
	parts := found.Split(keep)
	for i, kind := range loadedFileKinds {
		included, by := p.Decide(saved, kind)
		// A person who includes what they were shown has not said anything about
		// files that this session does not have yet.
		if asked := p.Now.of(kind) == config.LoadedFileAsk && by == DecidedNow; asked && (!included || found.Count(kind) > 0) {
			result.answered.set(kind, p.Answer.of(kind))
		}
		_, other := p.Decide(saved, loadedFileKinds[1-i])
		for _, part := range []LoadedFilesOfKind{
			{Files: parts.LeftOut, Decided: by},
			{Files: parts.SameText, Decided: other, Reason: ReasonSameText},
			{Files: parts.Unclear, Decided: other, Reason: ReasonUnclear},
			{Files: parts.Stays, Decided: by, Included: true},
		} {
			part.Kind, part.Files = kind, part.Files.Only(kind)
			if part.Files.Count(kind) > 0 {
				result.Kinds = append(result.Kinds, part)
			}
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

// FileChoiceSaver saves what a person chose about a session. *store.Store is one.
type FileChoiceSaver interface {
	SaveRedactionChoices(ctx context.Context, decided []store.SessionChoices, atMs int64) error
}

// WithLoadedFiles gives the run its choices about loaded files, and the place
// where the ones made now are saved. A run without them applies the settings and
// what was saved before.
func WithLoadedFiles(policy LoadedFilePolicy, saver FileChoiceSaver) PipelineOption {
	return func(p *Pipeline) { p.files, p.fileChoices = policy, saver }
}

// AskAboutLoadedFiles asks a person about the files in the sessions this run
// would send, a published one that a person names among them, and applies the
// policy that comes back. It is called before Run.
func (p *Pipeline) AskAboutLoadedFiles(ctx context.Context, ask func(policy LoadedFilePolicy, sessionIDs []string) (LoadedFilePolicy, error)) error {
	candidates, err := p.candidates(ctx)
	if err != nil {
		return fmt.Errorf("village push: read the sessions to publish: %w; nothing was published", err)
	}
	sessions, _ := p.narrow(ctx, candidates)
	ids := make([]string, len(sessions))
	for i, session := range sessions {
		ids[i] = session.SessionID
	}
	policy, err := ask(p.files, ids)
	if err != nil {
		return err
	}
	p.files = policy
	return nil
}

// stillPublishedWithFiles reports whether village holds the session as it is, but
// with the files that this run leaves out because nobody chose. Such a transcript
// was published before Peasant left them out, and changes only when a person
// updates it or the session itself changes. It is asked only about an update that
// would be sent otherwise, because it builds the publication once more.
func (p *Pipeline) stillPublishedWithFiles(ctx context.Context, sess ingest.PushSessionRow, files LoadedFilesResult, license schema.License, emit schema.PushContractVersion) bool {
	byPerson := p.files.ByPerson || p.runCfg.Force || p.changesVisibility() || p.changesLicense() || p.reviewedOutputs != nil
	if byPerson || sess.PushedAt == nil || !files.onlyByDefault() {
		return false
	}
	before := *p
	before.runCfg.DryRun = true
	before.runCfg.UpdateHold, before.runCfg.PublicationHold = nil, nil
	before.files.Now = FileChoicesFor(loadedfiles.Keep{Instructions: true, Memory: true})
	forecast := before.pushSession(perf.ContextWithRecorder(ctx, perf.Nop{}), sess, "", license, emit, RemoteCapabilitySupport{}, "")
	return forecast.Status == PushStatusSkipped
}

// saveAnswers saves what the person said when asked, for later updates of each
// session and for a review.
func (p *Pipeline) saveAnswers(ctx context.Context, result *PushResult) error {
	answers := map[string]FileChoices{}
	for _, session := range result.Sessions {
		answers[session.SessionID] = session.LoadedFiles.answered
	}
	return p.saveFileChoices(ctx, answers)
}

// saveFileChoices saves a choice for each session, about files it does not have yet
// too. A run that is stopped still saves them: the person has said it.
func (p *Pipeline) saveFileChoices(ctx context.Context, choices map[string]FileChoices) error {
	if p.runCfg.DryRun || p.fileChoices == nil {
		return nil
	}
	var decided []store.SessionChoices
	for _, id := range slices.Sorted(maps.Keys(choices)) {
		if chosen := choices[id].saved(); len(chosen) > 0 {
			decided = append(decided, store.SessionChoices{SessionID: ingest.SessionID(id), Chosen: chosen})
		}
	}
	if len(decided) == 0 {
		return nil
	}
	return p.fileChoices.SaveRedactionChoices(context.WithoutCancel(ctx), decided, time.Now().UnixMilli())
}

// saved returns the choices as the store saves them.
func (c FileChoices) saved() (chosen []store.RedactionChoice) {
	for _, kind := range loadedFileKinds {
		switch c.of(kind) {
		case config.LoadedFileInclude:
			chosen = append(chosen, store.RedactionChoice{Kind: choiceKindOf(kind), Decision: store.DecisionLeaveIn})
		case config.LoadedFileLeaveOut:
			chosen = append(chosen, store.RedactionChoice{Kind: choiceKindOf(kind), Decision: store.DecisionRedact})
		}
	}
	return chosen
}
