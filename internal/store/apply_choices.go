package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/title"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// ErrRedactionMissing says that something the person redacted is not where it
// was, because the session was read again and reads differently. What stands
// there now can say the same in other words, so nothing is published before the
// person has looked.
var ErrRedactionMissing = errors.New("something you redacted in this session is not there any more or reads differently now; review the session again before it is published")

// RedactionKey makes the names that choices are kept under.
func (s *Store) RedactionKey() redactchoice.Key { return redactchoice.NewKey(s.salt[:]) }

// applySavedChoicesOnConn puts what the person chose into the input of a
// publication. The messages they redacted are taken out here, so nothing that
// reads the input can publish them. The other choices go along as a set, which
// the build applies together with the redaction rules.
func (s *Store) applySavedChoicesOnConn(ctx context.Context, conn *sqlite.Conn, id schema.SessionID, input *ingest.PublicationInputBundle) error {
	choices, err := redactionChoicesOnConn(conn, id)
	if err != nil {
		return err
	}
	missing, err := s.missingOnConn(ctx, conn, id, choices.Own, input.Entries)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("store: apply the redaction choices of session %s: %w", id, ErrRedactionMissing)
	}
	set := choices.Set(s.RedactionKey())
	if set.Empty() {
		return nil
	}
	input.Choices = set
	if input.Quality != nil && input.Quality.TitleGenerated != nil {
		quality, title := *input.Quality, TitleWithout(set, *input)
		quality.TitleGenerated = &title
		input.Quality = &quality
	}
	if input.Entries, err = set.RedactMessages(input.Entries); err != nil {
		return fmt.Errorf("store: redact messages of session %s: %w", id, err)
	}
	if input.Generation == nil {
		return nil
	}
	snapshot := *input.Generation
	if snapshot.Main.Entries, err = set.RedactMessages(snapshot.Main.Entries); err != nil {
		return fmt.Errorf("store: redact messages of session %s: %w", id, err)
	}
	snapshot.Earlier = slices.Clone(snapshot.Earlier)
	for i := range snapshot.Earlier {
		content := &snapshot.Earlier[i].Content
		if content.Entries, err = set.RedactMessages(content.Entries); err != nil {
			return fmt.Errorf("store: redact messages of session %s: %w", id, err)
		}
	}
	input.Generation = &snapshot
	return nil
}

// TitleWithout returns the title of a session without what the person redacted.
// A title is a message that was cleaned and shortened, so a redacted text can be
// in it in part. A title made from a message with something redacted in it is
// therefore made again, from what is left of the message. It returns "" for a
// session without a title.
func TitleWithout(set redactchoice.Set, input ingest.PublicationInputBundle) string {
	if input.Quality == nil || input.Quality.TitleGenerated == nil {
		return ""
	}
	stored := *input.Quality.TitleGenerated
	if len(set.Redact) == 0 {
		return stored
	}
	pipeline, err := title.Default()
	if err != nil {
		return redactchoice.TextPlaceholder
	}
	about := TitleContextOf(input)
	take := set.Taker()
	for _, entry := range input.Entries {
		for _, text := range redactchoice.TextsOf(entry) {
			left := take(text)
			if left == text {
				continue
			}
			again, err := pipeline.Generate(text, about)
			if (err != nil || again.Text != stored) && !redactchoice.MadeFrom(stored, text) {
				continue
			}
			if again, err = pipeline.Generate(left, about); err != nil || again.Text == "" {
				return redactchoice.TextPlaceholder
			}
			return again.Text
		}
	}
	return stored
}

// TitleContextOf is what a title of the session is cleaned with.
func TitleContextOf(input ingest.PublicationInputBundle) redact.TitleContext {
	about := redact.TitleContext{Harness: input.Metadata.ModelHarness, ProjectPath: input.Metadata.Project.FilePath}
	if worktree := input.Metadata.Git.Worktree; worktree != nil && *worktree != "" {
		about.ProjectPath = *worktree
	}
	return about
}

// Set is what the choices come to.
func (c RedactionChoices) Set(key redactchoice.Key) redactchoice.Set {
	set := redactchoice.Set{Key: key}
	for _, choice := range slices.Concat(c.Own, c.Elsewhere) {
		redacts := choice.Decision == DecisionRedact
		switch choice.Kind {
		case ChoiceText, ChoiceMessage:
			if redacts {
				set.Redact = append(set.Redact, choice.Text)
			} else {
				set.LeaveIn = append(set.LeaveIn, redactchoice.LeftIn{Text: choice.Text, Rule: choice.Rule})
			}
		case ChoiceImage:
			if redacts {
				set.Images = append(set.Images, choice.Image)
			} else {
				set.KeepImages = append(set.KeepImages, choice.Image)
			}
		case ChoiceAllImages:
			set.AllImages = redacts
		}
	}
	for _, choice := range countingFileChoices(c.files) {
		if choice.Decision == DecisionRedact {
			set.LeaveOut = append(set.LeaveOut, string(choice.Kind))
		} else {
			set.Include = append(set.Include, string(choice.Kind))
		}
	}
	return set
}

// NoteSeen sets on every choice to redact where its text or its image is in
// entries.
func NoteSeen(key redactchoice.Key, choices []RedactionChoice, entries []schema.SessionEntry) {
	var texts []redactchoice.Text
	var of []int
	images := map[redactchoice.ImageID][]int{}
	for i, choice := range choices {
		if choice.Decision != DecisionRedact {
			continue
		}
		choices[i].Seen = nil
		switch choice.Kind {
		case ChoiceText, ChoiceMessage:
			texts, of = append(texts, choice.Text), append(of, i)
		case ChoiceImage:
			images[choice.Image] = append(images[choice.Image], i)
		}
	}
	if len(texts)+len(images) == 0 {
		return
	}
	var session []string
	for _, entry := range entries {
		session = append(session, redactchoice.TextsOf(entry)...)
	}
	for i, anchors := range key.Anchors(texts, session) {
		choices[of[i]].Seen = anchors
	}
	if len(images) == 0 {
		return
	}
	for _, text := range session {
		_, found := sessionreview.TakeImages(text)
		for _, image := range found {
			// Where an image is says nothing about it, so its places are only
			// counted.
			for _, i := range images[redactchoice.ImageID(image.Digest)] {
				choices[i].Seen = append(choices[i].Seen, redactchoice.Anchor{})
			}
		}
	}
}

// MissingRedactions returns the choices to redact that are missing in a copy of
// a session with the given entries.
func (s *Store) MissingRedactions(ctx context.Context, id ingest.SessionID, choices []RedactionChoice, entries []schema.SessionEntry) (missing []RedactionChoice, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection to look for what is redacted in session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	return s.missingOnConn(ctx, conn, id, choices, entries)
}

// StandingRedactions says of each choice whether its text or image is in one of
// the sessions of the transcript of id, as they are stored now.
func (s *Store) StandingRedactions(ctx context.Context, id ingest.SessionID, choices []RedactionChoice) ([]bool, error) {
	sessions, err := s.TranscriptSessions(ctx, id)
	if err != nil {
		return nil, err
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection to look for what is redacted in session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	standing := make([]bool, len(choices))
	for _, session := range sessions {
		input, err := s.committedInput(ctx, conn, session)
		if err != nil {
			return nil, err
		}
		there := slices.Clone(choices)
		NoteSeen(s.RedactionKey(), there, input.Entries)
		for i := range there {
			standing[i] = standing[i] || len(there[i].Seen) > 0
		}
	}
	return standing, nil
}

func (s *Store) committedInput(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID) (input ingest.PublicationInputBundle, err error) {
	end := sqlitex.Save(conn)
	defer end(&err)
	return s.committedPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{LastGood: true})
}

// missingOnConn compares a copy with the places that were noted. The copy can be
// older than the note, and then it does not have the later messages. So a place
// is only missing when the session as it is now does not have it either.
func (s *Store) missingOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, choices []RedactionChoice, entries []schema.SessionEntry) ([]RedactionChoice, error) {
	missing := missingIn(s.RedactionKey(), choices, entries)
	if len(missing) == 0 {
		return nil, nil
	}
	now, err := s.committedPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{LastGood: true})
	if err != nil {
		return nil, err
	}
	return missingIn(s.RedactionKey(), missing, now.Entries), nil
}

// missingIn returns the choices to redact of which entries do not hold every
// place.
func missingIn(key redactchoice.Key, choices []RedactionChoice, entries []schema.SessionEntry) (missing []RedactionChoice) {
	now := slices.Clone(choices)
	NoteSeen(key, now, entries)
	for i, choice := range choices {
		if choice.Decision == DecisionRedact && !redactchoice.AllThere(choice.Seen, now[i].Seen) {
			missing = append(missing, choice)
		}
	}
	return missing
}

// RedactionMissing reports whether a publish of the session as it is stored now
// is refused with ErrRedactionMissing.
func (s *Store) RedactionMissing(ctx context.Context, id ingest.SessionID) (bool, error) {
	_, err := s.readCommittedPublicationInput(ctx, id, ingest.SessionReadSelection{LastGood: true})
	if errors.Is(err, ErrRedactionMissing) {
		return true, nil
	}
	return false, err
}

// NoteRedactionPlaces remembers where the redacted texts are in the session as
// it is stored now, so a message that came later is missed too when it changes.
// It changes nothing while something is missing: that is for the person.
func (s *Store) NoteRedactionPlaces(ctx context.Context, id ingest.SessionID) error {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to note what is redacted in session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	redacted, err := s.redactedNowOnConn(ctx, conn, id)
	if err != nil || len(redacted) == 0 {
		return err
	}
	return s.writeSeenOnConn(conn, id, redacted)
}

// TranscriptSessions returns the sessions of the transcript a session belongs
// to: the one it started from and every subagent session, itself included.
func (s *Store) TranscriptSessions(ctx context.Context, id ingest.SessionID) (sessions []ingest.SessionID, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection to read which sessions belong to session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	parents, err := sessionParentsOnConn(conn)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	for _, one := range slices.Sorted(maps.Keys(parents)) {
		if topSession(parents, one) == topSession(parents, string(id)) {
			sessions = append(sessions, ingest.SessionID(one))
		}
	}
	return sessions, nil
}

func sessionParentsOnConn(conn *sqlite.Conn) (map[string]string, error) {
	parents := map[string]string{}
	if err := sqlitex.Execute(conn, `SELECT s.session_id, `+LogicalParentSQL("s")+` FROM sessions s`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error { parents[stmt.ColumnText(0)] = stmt.ColumnText(1); return nil },
	}); err != nil {
		return nil, fmt.Errorf("read which sessions belong together: %w", err)
	}
	return parents, nil
}

// topSession returns the session a transcript starts with.
func topSession(parents map[string]string, id string) string {
	for seen := map[string]bool{}; parents[id] != "" && !seen[id]; id = parents[id] {
		seen[id] = true
	}
	return id
}

// redactedNowOnConn returns the choices to redact of a session with the places
// where they are now, or none when one of the earlier places is gone. What was
// redacted in another session of the transcript is among them when this session
// holds it too.
func (s *Store) redactedNowOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID) (redacted []RedactionChoice, err error) {
	end := sqlitex.Save(conn)
	defer end(&err)
	choices, err := redactionChoicesOnConn(conn, id)
	if err != nil {
		return nil, err
	}
	for _, choice := range choices.Own {
		if choice.Decision == DecisionRedact && len(choice.name()) > 0 {
			redacted = append(redacted, choice)
		}
	}
	own := len(redacted)
	for _, choice := range choices.Elsewhere {
		if !slices.ContainsFunc(redacted, func(known RedactionChoice) bool { return known.Kind == choice.Kind && known.SameThing(choice) }) {
			choice.Seen = nil
			redacted = append(redacted, choice)
		}
	}
	if len(redacted) == 0 {
		return nil, nil
	}
	input, err := s.committedPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{LastGood: true})
	if err != nil || len(missingIn(s.RedactionKey(), redacted, input.Entries)) > 0 {
		return nil, err
	}
	NoteSeen(s.RedactionKey(), redacted, input.Entries)
	kept := redacted[:own]
	for _, choice := range redacted[own:] {
		if len(choice.Seen) > 0 {
			kept = append(kept, choice)
		}
	}
	return kept, nil
}

func (s *Store) writeSeenOnConn(conn *sqlite.Conn, id ingest.SessionID, redacted []RedactionChoice) (txnErr error) {
	endFn, err := beginWrite(conn, "note what is redacted in session "+id.String())
	if err != nil {
		return err
	}
	defer endFn(&txnErr)
	for _, choice := range redacted {
		if err := putRedactionOnConn(conn, id, choice, choice.ChosenAtMs); err != nil {
			return err
		}
	}
	return nil
}

// keepRedactionsOfPrunedOnConn keeps what the person redacted in a transcript of
// which a session goes. What is redacted in one of its sessions counts in all,
// and without the pruned one it is not known any more that they belong
// together. So each of them gets the redactions as its own, and what counts about
// the files the agent loaded.
//
// The text of a pruned session is gone, and a digest must not give it back to
// someone who tries every short text. So a session that goes keeps no digest of
// a text that can be guessed, and none is given to another session. They keep
// that there was a redaction, and wait for the person when they are read again.
func keepRedactionsOfPrunedOnConn(conn *sqlite.Conn, pruned []string) error {
	redacted := map[string]bool{}
	if err := sqlitex.Execute(conn, `SELECT DISTINCT session_id FROM session_redaction_choices WHERE decision = 'redact' AND length(name) > 0 OR `+sqlAboutFiles, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error { redacted[stmt.ColumnText(0)] = true; return nil },
	}); err != nil {
		return fmt.Errorf("read what is redacted in the sessions: %w", err)
	}
	parents := map[string]string{}
	if len(redacted) > 0 {
		var err error
		if parents, err = sessionParentsOnConn(conn); err != nil {
			return err
		}
	}
	transcripts := map[string]bool{}
	for _, id := range pruned {
		transcripts[topSession(parents, id)] = true
	}
	own := map[string][]RedactionChoice{}
	for from := range redacted {
		if transcripts[topSession(parents, from)] {
			choices, err := redactionChoicesOnConn(conn, ingest.SessionID(from))
			if err != nil {
				return err
			}
			own[from] = choices.Own
		}
	}
	for _, from := range slices.Sorted(maps.Keys(own)) {
		for id := range parents {
			if id == from || topSession(parents, id) != topSession(parents, from) {
				continue
			}
			for _, choice := range own[from] {
				if choice.Decision != DecisionRedact || len(choice.name()) == 0 ||
					slices.ContainsFunc(own[id], func(known RedactionChoice) bool { return known.Kind == choice.Kind && known.SameThing(choice) }) {
					continue
				}
				// It was never seen in this session, so nothing can be missing.
				choice.Seen = nil
				if err := keepRedactionOnConn(conn, id, choice); err != nil {
					return err
				}
			}
		}
	}
	for _, id := range pruned {
		choices, err := redactionChoicesOnConn(conn, ingest.SessionID(id))
		if err != nil {
			return err
		}
		for _, choice := range choices.Own {
			if choice.Text.IsForgotten() {
				continue
			}
			if !choice.Text.IsGuessable() {
				if err := forgetPlacesOnConn(conn, id, choice); err != nil {
					return err
				}
				continue
			}
			if err := writeChoiceOnConn(conn, ingest.SessionID(id), `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND kind = ?2 AND name = ?3 AND rule = ?4`, string(choice.Kind), choice.name(), choice.Rule); err != nil {
				return err
			}
			if choice.Decision == DecisionRedact {
				if err := keepRedactionOnConn(conn, id, choice); err != nil {
					return err
				}
			}
		}
	}
	var together []string
	for id := range parents {
		if transcripts[topSession(parents, id)] {
			together = append(together, id)
		}
	}
	return keepFileChoicesOnConn(conn, together)
}

// forgetPlacesOnConn replaces the places of a redaction of which so little is
// around that it could be guessed. The session then waits for the person.
func forgetPlacesOnConn(conn *sqlite.Conn, id string, choice RedactionChoice) error {
	if choice.Decision != DecisionRedact || !slices.ContainsFunc(choice.Seen, redactchoice.Anchor.IsGuessable) {
		return nil
	}
	choice.Seen = slices.Clone(choice.Seen)
	for i := range choice.Seen {
		if choice.Seen[i].IsGuessable() {
			if _, err := rand.Read(choice.Seen[i][:]); err != nil {
				return err
			}
			choice.Seen[i][0] &^= 1
		}
	}
	return putRedactionOnConn(conn, ingest.SessionID(id), choice, choice.ChosenAtMs)
}

// keepRedactionOnConn gives a session a redaction as its own. Of a text that can
// be guessed, only that there was one is kept.
func keepRedactionOnConn(conn *sqlite.Conn, id string, choice RedactionChoice) error {
	if choice.Text.IsGuessable() {
		var random [sha256.Size + len(redactchoice.Anchor{})]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		// A place nothing is at makes the session wait for the person.
		choice = RedactionChoice{
			Kind: ChoiceText, Decision: DecisionRedact, ChosenAtMs: choice.ChosenAtMs,
			Text: redactchoice.Forgotten(findings.Digest(random[:sha256.Size])), Seen: []redactchoice.Anchor{redactchoice.Anchor(random[sha256.Size:])},
		}
	}
	return putRedactionOnConn(conn, ingest.SessionID(id), choice, choice.ChosenAtMs)
}

// EntryField is a string of an entry that a finding can be in.
type EntryField string

const (
	FieldContentPreview EntryField = "contentPreview"
	FieldToolInput      EntryField = "toolInput"
	FieldToolOutput     EntryField = "toolOutput"
)

// AllEntryFields lists the fields in the order they are read.
var AllEntryFields = []EntryField{FieldContentPreview, FieldToolInput, FieldToolOutput}

// Of returns the text of the field, or "".
func (f EntryField) Of(entry schema.SessionEntry) string {
	var text *string
	switch f {
	case FieldContentPreview:
		text = entry.ContentPreview
	case FieldToolInput:
		text = entry.ToolInput
	case FieldToolOutput:
		text = entry.ToolOutput
	}
	if text == nil {
		return ""
	}
	return *text
}
