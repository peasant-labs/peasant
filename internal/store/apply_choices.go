package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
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
var ErrRedactionMissing = errors.New("something you redacted in this session cannot be found where it was; review the session again before it is published")

// ErrRedactionForgotten says that a session was pruned after the person redacted
// a short text in it. Peasant did not keep which text it was, so when the session
// is read again, or another one of the transcript says something new, the text can
// be there, and nothing redacts it. It is also an ErrRedactionMissing: nothing is
// published before the person has looked.
var ErrRedactionForgotten error = forgottenError{}

type forgottenError struct{}

func (forgottenError) Error() string {
	return "short texts you redacted in this session or in one that belongs to it are not redacted any more, because Peasant does not keep them when a session is pruned; review the session, redact them again, and say that you are done before it is published"
}

func (forgottenError) Is(target error) bool { return target == ErrRedactionMissing }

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
	if err := s.addSecretsOnConn(ctx, conn, id, &choices); err != nil {
		return err
	}
	missing, err := s.missingOnConn(ctx, conn, id, choices.Held(), input.Entries)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		reason := ErrRedactionMissing
		if slices.ContainsFunc(missing, func(choice RedactionChoice) bool { return choice.Text.IsForgotten() }) {
			reason = ErrRedactionForgotten
		}
		return fmt.Errorf("store: apply the redaction choices of session %s: %w", id, reason)
	}
	set := PlacesIn(choices.Set(s.RedactionKey()), *input)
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

// PlacesIn returns a set of choices for what is published of a session: its
// messages, and the earlier versions of them. It finds the single places that the
// person left in, so it needs the messages as they were recorded.
func PlacesIn(set redactchoice.Set, input ingest.PublicationInputBundle) redactchoice.Set {
	if len(set.Places) == 0 {
		return set
	}
	strings := func(entries []schema.SessionEntry) (texts []string) {
		for _, entry := range entries {
			texts = append(texts, redactchoice.TextsOf(entry)...)
		}
		return texts
	}
	copies := [][]string{strings(input.Entries)}
	if input.Generation != nil {
		copies = append(copies, strings(input.Generation.Main.Entries))
		for _, earlier := range input.Generation.Earlier {
			copies = append(copies, strings(earlier.Content.Entries))
		}
	}
	return set.In(copies...)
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
	if len(set.Hidden()) == 0 {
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
	set := redactchoice.Set{Key: key, Places: c.Places}
	left := c.left()
	for _, secret := range c.Secrets {
		if secret.EndedBy(left) {
			set.LeftSecrets = append(set.LeftSecrets, secret.Text)
		} else {
			set.Secrets = append(set.Secrets, secret.Text)
		}
	}
	for _, choice := range slices.Concat(c.Own, c.Elsewhere) {
		redacts := choice.Decision == DecisionRedact
		if choice.Text.IsForgotten() {
			continue // it matches nothing
		}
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
// the sessions of the transcript of id, as they are stored now: in a message, in
// the data beside one, or in the details of a session, such as its title.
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
		said, err := everythingSaid(input)
		if err != nil {
			return nil, err
		}
		for i, choice := range there {
			text := choice.Kind != ChoiceImage && !choice.Text.IsForgotten()
			standing[i] = standing[i] || len(choice.Seen) > 0 || text && s.RedactionKey().First(choice.Text, said) != ""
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
		if choice.Text.IsForgotten() {
			if len(choice.Seen) > 0 && !slices.Contains(choice.Seen, key.Contents(entries)) {
				missing = append(missing, choice)
			}
			continue
		}
		if choice.Decision == DecisionRedact && !redactchoice.AllThere(choice.Seen, now[i].Seen) {
			missing = append(missing, choice)
		}
	}
	return missing
}

// RedactionHold returns why a publish of the session as it is stored now is
// refused: ErrRedactionMissing, ErrRedactionForgotten, or nil when it is not.
func (s *Store) RedactionHold(ctx context.Context, id ingest.SessionID) (reason, err error) {
	_, err = s.readCommittedPublicationInput(ctx, id, ingest.SessionReadSelection{LastGood: true})
	for _, reason := range []error{ErrRedactionForgotten, ErrRedactionMissing} {
		if errors.Is(err, reason) {
			return reason, nil
		}
	}
	return nil, err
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
	for _, choice := range choices.Held() {
		if choice.Decision == DecisionRedact && len(choice.name()) > 0 {
			redacted = append(redacted, choice)
		}
	}
	own := len(redacted)
	for _, choice := range choices.Elsewhere {
		if !choice.Text.IsForgotten() && !slices.ContainsFunc(redacted, func(known RedactionChoice) bool { return known.Kind == choice.Kind && known.SameThing(choice) }) {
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
	forgotten := func(choice RedactionChoice) bool { return choice.Text.IsForgotten() }
	own = len(slices.DeleteFunc(slices.Clone(redacted[:own]), forgotten))
	redacted = slices.DeleteFunc(redacted, forgotten)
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
// a text that can be guessed. It keeps that there was a redaction, and waits for
// the person when it is read again. Another session gets such a digest only when
// it holds the text, and then it holds more than the digest says. When it does
// not, it waits for the person as soon as it says something else than now.
func (s *Store) keepRedactionsOfPrunedOnConn(ctx context.Context, conn *sqlite.Conn, pruned []string) error {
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
	left := maps.Clone(parents)
	maps.DeleteFunc(left, func(id, _ string) bool { return slices.Contains(pruned, id) })
	together := func(a, b string) bool {
		_, isA := left[a]
		_, isB := left[b]
		return isA && isB && topSession(left, a) == topSession(left, b)
	}
	names := map[findings.Digest]redactchoice.Text{}
	forget := func(choice RedactionChoice, at redactchoice.Anchor) RedactionChoice {
		if _, ok := names[choice.Text.Name]; !ok {
			names[choice.Text.Name] = randomText()
		}
		return forgotten(choice, names[choice.Text.Name], at)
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
			var others []RedactionChoice
			for _, choice := range own[from] {
				if choice.Decision != DecisionRedact || len(choice.name()) == 0 ||
					slices.ContainsFunc(own[id], func(known RedactionChoice) bool { return known.Kind == choice.Kind && known.SameThing(choice) }) {
					continue
				}
				choice.Seen = nil
				others = append(others, choice)
			}
			if len(others) == 0 {
				continue
			}
			input, err := s.committedPublicationInputOnConn(ctx, conn, ingest.SessionID(id), ingest.SessionReadSelection{LastGood: true})
			readable := err == nil
			NoteSeen(s.RedactionKey(), others, input.Entries)
			said, err := everythingSaid(input)
			if err != nil {
				return err
			}
			for _, choice := range others {
				switch {
				case choice.Text.IsForgotten():
					choice.Seen = []redactchoice.Anchor{notLookedAt}
				case !choice.Text.IsGuessable() || len(choice.Seen) > 0 || s.RedactionKey().First(choice.Text, said) != "":
				case together(from, id), slices.Contains(pruned, id) && !slices.Contains(pruned, from):
					continue // what is redacted there goes on to count here
				case readable && !slices.Contains(pruned, id):
					choice = forget(choice, s.RedactionKey().Contents(input.Entries))
				default:
					choice = forget(choice, notLookedAt)
				}
				if err := putRedactionOnConn(conn, ingest.SessionID(id), choice, choice.ChosenAtMs); err != nil {
					return err
				}
			}
		}
	}
	for _, id := range pruned {
		if err := writeChoiceOnConn(conn, ingest.SessionID(id), `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND kind = ?2`, string(kindPlaces)); err != nil {
			return err
		}
		choices, err := redactionChoicesOnConn(conn, ingest.SessionID(id))
		if err != nil {
			return err
		}
		for _, choice := range choices.Own {
			if choice.Text.IsForgotten() {
				if len(choice.Seen) == 0 {
					continue
				}
				choice.Seen = []redactchoice.Anchor{notLookedAt}
				if err := putRedactionOnConn(conn, ingest.SessionID(id), choice, choice.ChosenAtMs); err != nil {
					return err
				}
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
				choice = forget(choice, notLookedAt)
				if err := putRedactionOnConn(conn, ingest.SessionID(id), choice, choice.ChosenAtMs); err != nil {
					return err
				}
			}
		}
	}
	var members []string
	for id := range parents {
		if transcripts[topSession(parents, id)] {
			members = append(members, id)
		}
	}
	return keepFileChoicesOnConn(conn, members)
}

// everythingSaid returns every string that a publish of a session can send: its
// messages, the data beside them, the earlier versions of both, and the details of
// the session, such as its title and its branch.
func everythingSaid(input ingest.PublicationInputBundle) (said []string, err error) {
	add := func(entries []schema.SessionEntry) {
		for _, entry := range entries {
			said = append(said, redactchoice.TextsOf(entry)...)
			if entry.Extra != nil {
				said = append(said, *entry.Extra)
			}
		}
	}
	add(input.Entries)
	if input.Generation != nil {
		add(input.Generation.Main.Entries)
		for _, earlier := range input.Generation.Earlier {
			add(earlier.Content.Entries)
		}
	}
	raw, err := json.Marshal([]any{input.Metadata, input.Quality})
	var details any
	if err == nil {
		err = json.Unmarshal(raw, &details)
	}
	if err != nil {
		return nil, fmt.Errorf("store: read the details of session %s: %w", input.Metadata.SessionID, err)
	}
	return appendValues(said, details), nil
}

// appendValues appends the strings in a document. Its names, and words such as
// null, are the format and nothing that the session says.
func appendValues(said []string, value any) []string {
	switch v := value.(type) {
	case string:
		said = append(said, v)
	case []any:
		for _, one := range v {
			said = appendValues(said, one)
		}
	case map[string]any:
		for _, one := range v {
			said = appendValues(said, one)
		}
	}
	return said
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

// notLookedAt stands in place of the contents of a session with a forgotten
// redaction. No session has it, so such a session waits for the person.
var notLookedAt = redactchoice.Anchor{1}

// randomText names a text of which nothing is kept.
func randomText() redactchoice.Text {
	var name findings.Digest
	_, _ = rand.Read(name[:]) // it never fails
	return redactchoice.Forgotten(name)
}

// forgotten returns what is kept of a redaction whose text can be guessed: only
// that there was one, under the same random name in every session of the
// transcript. The session waits for the person unless its contents are at.
func forgotten(choice RedactionChoice, name redactchoice.Text, at redactchoice.Anchor) RedactionChoice {
	return RedactionChoice{Kind: ChoiceText, Decision: DecisionRedact, ChosenAtMs: choice.ChosenAtMs, Text: name, Seen: []redactchoice.Anchor{at}}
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
