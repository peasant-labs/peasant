package privacyreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
)

// Answer is one thing a person decided. It is about an item of the review, or
// about something they name themselves: a text, a whole message, every image, or
// a kind of file.
type Answer struct {
	// SessionID is the session or the subagent session the answer is about.
	SessionID string
	ItemID    string
	Text      string
	// Turn is the position of a turn in the transcript.
	Turn *int
	// All is ChoiceAllImages, ChoiceInstructions or ChoiceMemory.
	All store.ChoiceKind
	// Decision is nil to take the answer back.
	Decision *store.Decision
	// Always redacts the text in every transcript from now on.
	Always bool
	// Done says that the person has gone through the review and has redacted again
	// what was forgotten. It is about a KindForgotten item, and has no Decision.
	Done bool
	// LeaveInAt names the Spots of the item where the text is left in while it is
	// redacted everywhere else, also where it comes later. It is about an item with
	// the decision to redact, and replaces an earlier list.
	LeaveInAt []string
}

// Decide saves answers and returns the review with them. Either every answer is
// saved or none is, apart from the texts for every transcript, which go to the
// settings first.
func (s *Service) Decide(ctx context.Context, id string, answers []Answer) (Review, error) {
	review, err := s.Open(ctx, id)
	if err != nil {
		return Review{}, err
	}
	_, before, err := s.rules()
	if err != nil {
		return Review{}, err
	}
	decided := make([]store.SessionChoices, len(review.Sessions))
	for i, state := range review.Sessions {
		decided[i].SessionID = ingest.SessionID(state.ID)
	}
	var always []string
	for _, answer := range answers {
		if answer.SessionID == "" {
			answer.SessionID = id
		}
		session := slices.IndexFunc(review.Sessions, func(state SessionState) bool { return state.ID == answer.SessionID })
		if session < 0 {
			return Review{}, ErrNoItem
		}
		state := review.Sessions[session]
		if state.facts == nil {
			return Review{}, ErrNoItem // it came after the review started
		}
		if at := slices.IndexFunc(state.Items, func(item Item) bool { return item.Kind == KindForgotten && item.ID == answer.ItemID }); at >= 0 || answer.Done {
			if err := review.mayEnd(at >= 0, answer); err != nil {
				return Review{}, err
			}
			decided[session].Withdrawn = append(decided[session].Withdrawn, state.Items[at].missing...)
			continue
		}
		if err := s.markStanding(ctx, &state, answer.ItemID); err != nil {
			return Review{}, err
		}
		chosen, withdrawn, err := state.choicesFor(answer)
		if err != nil {
			return Review{}, err
		}
		if answer.Always {
			if answer.Decision == nil || *answer.Decision != store.DecisionRedact {
				return Review{}, errors.New("only a text to redact can be saved for every transcript; nothing was changed")
			}
			texts := []string{answer.Text}
			if answer.ItemID != "" {
				item := state.Items[slices.IndexFunc(state.Items, func(item Item) bool { return item.ID == answer.ItemID })]
				texts = item.texts
			}
			if slices.ContainsFunc(texts, state.holdsPassword) {
				return Review{}, ErrPasswordAlways
			}
			if len(texts) == 0 || texts[0] == "" || s.opts.SaveAlways == nil {
				return Review{}, errors.New("this item has no text to redact in every transcript; nothing was changed")
			}
			for _, text := range texts {
				// In a tool's input it can be written with escapes.
				always = append(always, cmp.Or(state.set.Key.First(state.set.Key.Text(text, false), state.facts.texts), text))
			}
		}
		places, err := state.placesFor(answer)
		if err != nil {
			return Review{}, err
		}
		decided[session].Places = append(decided[session].Places, places...)
		if slices.ContainsFunc(state.Items, func(item Item) bool { return item.Kind == KindMissing && item.ID == answer.ItemID }) {
			// The item does not say which texts are missing. One of them can come back
			// in another session, so leaving them in ends this only here.
			for _, choice := range chosen {
				if choice.Decision == store.DecisionLeaveIn {
					choice.Decision, choice.Rule = store.DecisionRedact, ""
					decided[session].Ended = append(decided[session].Ended, choice)
				}
			}
			chosen = slices.DeleteFunc(chosen, func(choice store.RedactionChoice) bool { return choice.Decision == store.DecisionLeaveIn })
		}
		decided[session].Chosen = append(decided[session].Chosen, chosen...)
		decided[session].Withdrawn = append(decided[session].Withdrawn, withdrawn...)
		decided[session].Secrets = append(decided[session].Secrets, state.secretsOf(withdrawn)...)
	}
	redactInAll(review.Sessions, decided)
	for _, state := range review.Sessions {
		if state.facts == nil {
			continue
		}
		set := state.choices.With(ingest.SessionID(state.ID), decided).Set(s.db.RedactionKey())
		set = state.facts.asShown(store.PlacesIn(set, state.facts.input))
		if _, err := state.facts.findingsWith(state.ID, set, s.opts.OwnerEmails); err != nil {
			return Review{}, err
		}
		if state.facts.invalid != nil && !set.Empty() {
			return Review{}, ErrCannotPublish
		}
	}
	for _, text := range always {
		if err := s.opts.SaveAlways(ctx, text); err != nil {
			return Review{}, err
		}
	}
	if err := s.db.SaveRedactionChoices(ctx, decided, s.nowMs()); err != nil {
		return Review{}, err
	}
	if err := s.noteElsewhere(ctx, review); err != nil {
		return Review{}, err
	}
	if len(always) > 0 {
		// The person changed the rules here, so the review goes on under the new
		// ones. A review that was out of date before stays so.
		_, after, err := s.rules()
		if err != nil {
			return Review{}, err
		}
		for _, state := range review.Sessions {
			if err := s.db.SetReviewPolicy(ctx, ingest.SessionID(state.ID), before, after); err != nil {
				return Review{}, err
			}
		}
	}
	return s.Open(ctx, id)
}

// mayEnd reports why an answer about what was forgotten does not end the wait.
// The person must have seen the session as it is now, and have answered every
// other question that holds it back.
func (r Review) mayEnd(forgotten bool, answer Answer) error {
	switch {
	case !forgotten:
		return ErrNoItem
	case !answer.Done || answer.Decision != nil:
		return ErrForgotten
	case r.Changed() || r.NewMessages() > 0:
		return push.ErrNotAsReviewed
	}
	for _, session := range r.Sessions {
		if slices.ContainsFunc(session.Items, func(item Item) bool { return item.Blocks() && item.Kind != KindForgotten }) {
			return ErrNotDone
		}
	}
	return nil
}

// markStanding notes on the item about missing redactions which of their texts
// still stand somewhere in the transcript.
func (s *Service) markStanding(ctx context.Context, state *SessionState, itemID string) error {
	at := slices.IndexFunc(state.Items, func(item Item) bool { return item.Kind == KindMissing && item.ID == itemID })
	if at < 0 {
		return nil
	}
	standing, err := s.db.StandingRedactions(ctx, ingest.SessionID(state.ID), state.Items[at].missing)
	if err != nil {
		return err
	}
	here := slices.Clone(state.Items[at].missing)
	store.NoteSeen(state.set.Key, here, state.facts.saved)
	for i := range here {
		standing[i] = standing[i] || len(here[i].Seen) > 0
	}
	state.Items = slices.Clone(state.Items)
	state.Items[at].standing = standing
	return nil
}

// redactInAll adds what is redacted in one session to every other session of the
// review that holds it, so that a change there is missed too.
func redactInAll(sessions []SessionState, decided []store.SessionChoices) {
	for at := range decided {
		for _, choice := range slices.Clone(decided[at].Chosen) {
			about := choice.Kind == store.ChoiceText || choice.Kind == store.ChoiceMessage || choice.Kind == store.ChoiceImage
			if choice.Decision != store.DecisionRedact || !about {
				continue
			}
			for other, state := range sessions {
				if other == at || state.facts == nil || slices.ContainsFunc(decided[other].Chosen, choice.SameThing) {
					continue
				}
				if slices.ContainsFunc(state.choices.Own, func(known store.RedactionChoice) bool {
					return known.Decision == store.DecisionRedact && known.Kind == choice.Kind && known.SameThing(choice)
				}) {
					continue // it is noted there, and what is missing stays missing
				}
				there := []store.RedactionChoice{choice}
				if store.NoteSeen(state.set.Key, there, state.facts.saved); len(there[0].Seen) > 0 {
					decided[other].Chosen = append(decided[other].Chosen, there[0])
				}
			}
		}
	}
}

// noteElsewhere does the same for the sessions of the transcript that are not in
// the review, such as the main session while a subagent session is reviewed.
func (s *Service) noteElsewhere(ctx context.Context, review Review) error {
	sessions, err := s.db.TranscriptSessions(ctx, ingest.SessionID(review.SessionID))
	if err != nil {
		return err
	}
	for _, id := range sessions {
		if slices.ContainsFunc(review.Sessions, func(state SessionState) bool { return state.ID == string(id) }) {
			continue
		}
		if err := s.db.NoteRedactionPlaces(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// holdsPassword reports whether a text is or holds a possible password of the
// session, or one that a rule recognised somewhere in the transcript.
func (s SessionState) holdsPassword(text string) bool {
	for _, secret := range slices.Concat(s.set.Secrets, s.set.LeftSecrets) {
		if s.set.Key.First(secret, []string{text}) != "" {
			return true
		}
	}
	return s.facts.holdsPassword(text)
}

func (f *copyFacts) holdsPassword(text string) bool {
	return slices.ContainsFunc(f.items, func(item Item) bool {
		password := item.Group == GroupPasswords || item.Kind == string(privacycheck.HiddenKeys)
		return password && slices.ContainsFunc(item.texts, func(password string) bool { return redactchoice.Holds(text, password) })
	})
}

// placesFor returns the single places that an answer leaves in, one entry for
// each text it redacts. Without a place the text is redacted in all of them.
func (s SessionState) placesFor(answer Answer) (places []redactchoice.LeftPlaces, err error) {
	redact := answer.Decision != nil && *answer.Decision == store.DecisionRedact
	if len(answer.LeaveInAt) > 0 && (!redact || answer.ItemID == "" || answer.Always) {
		return nil, ErrNoPlaces
	}
	if !redact {
		return nil, nil
	}
	at := slices.IndexFunc(s.Items, func(item Item) bool { return item.ID == answer.ItemID })
	if at < 0 {
		if answer.Text != "" {
			places = append(places, redactchoice.LeftPlaces{Name: s.set.Key.Name(answer.Text)})
		}
		return places, nil
	}
	item := s.Items[at]
	for _, text := range item.placeTexts() {
		places = append(places, redactchoice.LeftPlaces{Name: s.set.Key.Name(text)})
	}
	for _, id := range answer.LeaveInAt {
		if !slices.ContainsFunc(item.Spots, func(spot Spot) bool { return spot.ID == id }) {
			return nil, ErrNoItem
		}
	}
	for _, spot := range item.Spots {
		// The same message can stand twice, and nothing tells the two apart. Leaving
		// one of them in would leave in the other when only that one is left.
		if slices.ContainsFunc(item.Spots, func(twin Spot) bool {
			return twin.Text == spot.Text && twin.anchor == spot.anchor && !slices.Contains(answer.LeaveInAt, twin.ID)
		}) {
			continue
		}
		name := s.set.Key.Name(spot.Text)
		n := slices.IndexFunc(places, func(one redactchoice.LeftPlaces) bool { return one.Name == name })
		places[n].At = append(places[n].At, spot.anchor)
	}
	return places, nil
}

// choicesFor turns an answer into what is saved, and into the earlier choices to
// leave something in that it withdraws.
func (s SessionState) choicesFor(answer Answer) (chosen, withdrawn []store.RedactionChoice, err error) {
	choices, err := s.choicesAbout(answer)
	if err != nil {
		return nil, nil, err
	}
	is := func(list []store.RedactionChoice, choice store.RedactionChoice) bool {
		return slices.ContainsFunc(list, func(c store.RedactionChoice) bool { return c.Decision == store.DecisionRedact && c.SameThing(choice) })
	}
	redact := answer.Decision != nil && *answer.Decision == store.DecisionRedact
	var standing []bool
	if at := slices.IndexFunc(s.Items, func(item Item) bool { return item.Kind == KindMissing && item.ID == answer.ItemID }); at >= 0 {
		standing = s.Items[at].standing
	}
	for i := range choices {
		choice := &choices[i]
		if answer.Decision == nil {
			if is(s.choices.Own, *choice) || is(s.choices.Elsewhere, *choice) {
				return nil, nil, ErrRedactionStays
			}
			choice.Decision = store.DecisionLeaveIn
			continue
		}
		choice.Decision = *answer.Decision
		if i < len(standing) && standing[i] {
			// It is gone in one place and stands in another. The item does not say
			// which text it is, so the answer does not end the redaction there.
			choice.Decision = store.DecisionRedact
		}
		if choice.Decision == store.DecisionRedact {
			choice.Rule = ""
		}
	}
	if answer.Decision == nil {
		return nil, choices, nil
	}
	store.NoteSeen(s.set.Key, choices, s.facts.saved)
	item := slices.IndexFunc(s.Items, func(item Item) bool { return item.Kind == KindMissing })
	if item < 0 || s.Items[item].ID == answer.ItemID {
		return choices, withdrawn, nil
	}
	// Something is missing, and this answer is about something else. A place that
	// is gone stays gone until the person answers that.
	for i := range choices {
		for _, missing := range s.Items[item].missing {
			if redact && missing.Kind == choices[i].Kind && missing.SameThing(choices[i]) {
				choices[i].Seen = missing.Seen
			}
		}
	}
	return choices, withdrawn, nil
}

// choicesAbout returns the choices an answer is about, without the decision.
func (s SessionState) choicesAbout(answer Answer) ([]store.RedactionChoice, error) {
	redact := answer.Decision != nil && *answer.Decision == store.DecisionRedact
	switch {
	case answer.ItemID != "":
		at := slices.IndexFunc(s.Items, func(item Item) bool { return item.ID == answer.ItemID })
		if at < 0 {
			return nil, ErrNoItem
		}
		item := s.Items[at]
		if item.Kind == KindMissing {
			if answer.Decision == nil {
				return nil, ErrRedactionStays
			}
			missing := slices.Clone(item.missing)
			for i := range missing {
				if missing[i].Kind != store.ChoiceImage {
					missing[i].Rule = redactchoice.NoRule // it lets nothing through that a rule finds
				}
			}
			return missing, nil
		}
		if redact && !item.turn && slices.ContainsFunc(item.texts, onlySigns) {
			return nil, ErrNoLetter
		}
		return s.choicesForItem(item), nil
	case answer.Text != "":
		if strings.TrimSpace(answer.Text) == "" {
			return nil, ErrBlankText
		}
		if redact && onlySigns(answer.Text) {
			return nil, ErrNoLetter
		}
		var choices []store.RedactionChoice
		if places := s.facts.placesOf(answer.Text); len(places) > 0 {
			choices = append(choices, s.text(answer.Text, ""))
			if s.facts.onlyShown(answer.Text) {
				// It is gone when the person includes the files, so the answer is
				// about the messages too.
				choices = append(choices, s.choicesForItem(s.facts.wholeMessage(Item{}, places))...)
			}
		}
		// The same text can be an item, and then the answer is about that too.
		for _, item := range s.Items {
			if !item.turn && slices.Contains(item.texts, answer.Text) {
				choices = append(choices, s.choicesForItem(item)...)
			}
		}
		if len(choices) == 0 {
			// It is not there any more, and the person can still end the redaction.
			for _, whole := range []bool{false, true} {
				if s.set.Redacts(answer.Text, whole) {
					choice := s.text(answer.Text, redactchoice.NoRule)
					if whole {
						choice.Kind, choice.Text.Whole = store.ChoiceMessage, true
					}
					choices = append(choices, choice)
				}
			}
		}
		if len(choices) == 0 {
			return nil, ErrTextNotFound
		}
		return choices, nil
	case answer.Turn != nil:
		var places []Place
		for index, at := range s.facts.positions {
			// A tool call is inside its turn, so the message itself is enough.
			if at.Turn == *answer.Turn && at.ToolCallID == "" {
				places = append(places, s.facts.place(index))
			}
		}
		item := s.facts.wholeMessage(Item{}, places)
		if len(item.texts) == 0 {
			return nil, ErrNoItem
		}
		return s.choicesForItem(item), nil
	case slices.Contains([]store.ChoiceKind{store.ChoiceAllImages, store.ChoiceInstructions, store.ChoiceMemory}, answer.All):
		choices := []store.RedactionChoice{{Kind: answer.All}}
		if answer.All == store.ChoiceAllImages {
			// It is an answer about each of the images there are now. One that comes
			// later is only covered by a choice to redact them.
			for _, item := range s.facts.items {
				if item.Image != nil {
					choices = append(choices, store.RedactionChoice{Kind: store.ChoiceImage, Image: item.Image.ID})
				}
			}
		}
		return choices, nil
	}
	return nil, ErrNoItem
}

// secretsOf returns the names under which the secrets that some choices are about
// can have been left in.
func (s SessionState) secretsOf(choices []store.RedactionChoice) (names []findings.Digest) {
	for _, secret := range s.choices.Secrets {
		about := func(choice store.RedactionChoice) bool {
			return choice.Kind == store.ChoiceText && (choice.Text.Name == secret.Name || slices.Contains(secret.In, choice.Text.Name))
		}
		if slices.ContainsFunc(choices, about) {
			names = append(append(names, secret.Name), secret.In...)
		}
	}
	return names
}

// onlySigns reports whether a text has no letter and no digit.
func onlySigns(text string) bool {
	return !strings.ContainsFunc(redactchoice.Plain(text), func(char rune) bool { return unicode.IsLetter(char) || unicode.IsNumber(char) })
}

func (s SessionState) text(text, rule string) store.RedactionChoice {
	return store.RedactionChoice{Kind: store.ChoiceText, Text: s.set.Key.Text(text, false), Rule: rule}
}

func (s SessionState) choicesForItem(item Item) (choices []store.RedactionChoice) {
	if kind, ok := fileChoiceOf(item.Group); ok {
		return []store.RedactionChoice{{Kind: kind}}
	}
	if item.Image != nil {
		return []store.RedactionChoice{{Kind: store.ChoiceImage, Image: item.Image.ID}}
	}
	whole := item.turn
	if !whole {
		for _, text := range item.texts {
			if len(item.Places) > 0 && (len(s.facts.placesOf(text)) == 0 || s.facts.onlyShown(text)) {
				// It does not read like this in any message, for example because the
				// rules took a part of it out, so the answer is about the messages too.
				whole = true
			}
			choices = append(choices, s.text(text, item.rule()))
		}
		if whole {
			item = s.facts.wholeMessage(Item{}, item.Places)
		}
	}
	if whole {
		for _, text := range s.facts.asSaved(item.texts) {
			choices = append(choices, store.RedactionChoice{Kind: store.ChoiceMessage, Text: s.set.Key.Text(text, true)})
		}
	}
	return choices
}

// SetAgent notes where the person's agent is.
func (s *Service) SetAgent(ctx context.Context, sessionID string, state store.AgentState, agent string) error {
	id, err := ingest.NewSessionID(sessionID)
	if err != nil {
		return err
	}
	return s.db.SetAgentState(ctx, id, state, agent)
}

// Result is what a publish would send now.
type Result struct {
	// Approval names the result. A publish by hand needs it.
	Approval string
	// Sessions holds the publication of each session, the one the person
	// chose first.
	Sessions []*push.Publication
}

// Result builds what publishing the reviewed copy would send, and notes that
// the person was shown it.
func (s *Service) Result(ctx context.Context, id string) (Result, error) {
	review, err := s.Open(ctx, id)
	if err != nil {
		return Result{}, err
	}
	if review.Changed() {
		return Result{}, push.ErrNotAsReviewed
	}
	rules, policyDigest, err := s.rules()
	if err != nil {
		return Result{}, err
	}
	result := Result{}
	for _, state := range review.Sessions {
		publication, output, err := s.build(ctx, state.ID, rules)
		if err != nil {
			return Result{}, err
		}
		if err := s.db.SetReviewOutput(ctx, ingest.SessionID(state.ID), policyDigest, state.set.Digest(store.NoRedactionChoices), output); err != nil {
			return Result{}, err
		}
		result.Sessions = append(result.Sessions, publication)
	}
	result.Approval, err = s.approval(ctx, id)
	return result, err
}

func (s *Service) build(ctx context.Context, id string, rules Rules) (*push.Publication, string, error) {
	reviewed, err := push.LoadReviewedCopyWithFiles(ctx, s.db, id, true, rules.Files)
	if err != nil {
		return nil, "", err
	}
	redactor, err := rules.redactor()
	if err != nil {
		return nil, "", err
	}
	publication, err := push.BuildPublication(ctx, push.PublicationSource{
		Input: reviewed.Input, Detail: reviewed.Detail, Emit: defaults.PublishSchemaVersion, Fields: rules.Fields, Redactor: redactor,
	})
	if err != nil {
		return nil, "", err
	}
	output, err := publication.OutputDigest()
	return publication, output.String(), err
}

// approval names what every session of a review was last shown to give.
func (s *Service) approval(ctx context.Context, id string) (string, error) {
	members, err := s.members(ctx, id)
	if err != nil {
		return "", err
	}
	var parts []string
	for _, member := range members {
		review, err := s.db.SessionReview(ctx, member)
		if err != nil {
			return "", err
		}
		if review.OutputDigest == "" {
			return "", push.ErrNotAsReviewed
		}
		parts = append(parts, string(member), review.GenerationID, review.PolicyDigest, review.ChoicesDigest, review.OutputDigest)
	}
	return findings.DigestOf("peasant/review-approval/v1", parts...).String(), nil
}

// HoldUndecided says why a publish by hand does not send a publication, or "".
// It is a push.PipelineConfig.PublicationHold.
func HoldUndecided(source push.PublicationSource, publication *push.Publication) (string, error) {
	found, err := LookThrough(source, publication)
	return found.HoldReason(string(publication.Metadata.SessionID)), err
}

// HoldReason says why a publish by hand does not send the session, or "".
func (u Unreviewed) HoldReason(sessionID string) string {
	switch u.Undecided {
	case 0:
		return ""
	case 1:
		return "1 possible password is in it, and you have not decided to redact or leave in; " + ListPasswords(sessionID)
	}
	return fmt.Sprintf("%d possible passwords are in it, and you have not decided to redact or leave in; %s", u.Undecided, ListPasswords(sessionID))
}

// ListPasswords says how to see where the possible passwords of a session are.
func ListPasswords(sessionID string) string {
	return fmt.Sprintf("list with `peasant sessions review --session %s --details`", sessionID)
}

// Unreviewed is what a publication holds that the person did not decide about.
type Unreviewed struct {
	// Undecided counts the possible passwords. It asks what a review asks, about
	// the same items.
	Undecided int
	// Plain counts the messages in which a possible password can be read that a
	// rule redacts in another place, for example because of the name before it.
	Plain int
}

// PlainPasswords says that a session was published with possible passwords that
// can be read although they are redacted elsewhere, and how to change that.
func (u Unreviewed) PlainPasswords() string {
	places := "1 other place"
	if u.Plain != 1 {
		places = fmt.Sprintf("%d other places", u.Plain)
	}
	return "a possible password that is redacted in one place can be read in " + places + "; to redact it there too, open the session in the Peasant dashboard, review it, and publish it again"
}

// LookThrough looks for what nobody decided about in a publication.
func LookThrough(source push.PublicationSource, publication *push.Publication) (Unreviewed, error) {
	id := string(publication.Metadata.SessionID)
	check, err := privacycheck.Read(id, publication, nil)
	if err != nil {
		return Unreviewed{}, err
	}
	redactor, err := redactchoice.NewRedactor(source.Redactor, source.Input.Choices)
	if err != nil {
		return Unreviewed{}, err
	}
	facts := newCopyFacts(source.Input.Entries, nil, source.Redactor)
	states, err := facts.statesWith(source.Input.Choices, nil)
	if err != nil {
		return Unreviewed{}, err
	}
	var found Unreviewed
	known := map[string]bool{}
	for _, item := range facts.findingsOf(id, check) {
		for _, text := range item.texts {
			known[text] = true
		}
		if !item.Group.Blocks() {
			continue
		}
		if decision, there := states.of(item); there && decision == nil {
			found.Undecided++
		}
	}
	plain := map[int]bool{}
	for _, text := range facts.texts {
		for _, match := range redactor.Matches(text) {
			kind, err := privacycheck.HiddenKindOf(match.Rule, match.Category)
			if err != nil || kind != privacycheck.HiddenKeys {
				continue
			}
			for _, value := range redactchoice.SecretValues(match.Rule, text[match.Offset:match.Offset+match.Length]) {
				if known[value] || source.Input.Choices.IsLeftSecret(value) {
					continue
				}
				known[value] = true
				item := Item{Kind: string(kind), Text: value, texts: []string{value}, Places: states.seen([]string{value})}
				if source.Input.Choices.IsSecret(value) {
					item.Places = states.seenInside(value)
					if source.Input.Choices.Leaves(value, redactchoice.InsideWord, false) {
						continue
					}
				} else if decision, _ := states.of(item); decision != nil {
					continue
				}
				for _, place := range item.Places {
					plain[place.EntryIndex] = true
				}
			}
		}
	}
	found.Plain = len(plain)
	return found, nil
}

// Approve checks that a session may be published as it was shown, and returns
// the digest of the result for each session to publish, for
// push.WithReviewedCopies. push.ErrNotAsReviewed asks for another look, and
// ErrUndecided for a decision about a possible password.
//
// It does not build the result again. The publish does, and it compares the
// digest before anything is sent.
func (s *Service) Approve(ctx context.Context, id, approval string) (map[string]string, error) {
	review, err := s.Open(ctx, id)
	if errors.Is(err, store.ErrNoReview) {
		return nil, push.ErrNotAsReviewed
	}
	if err != nil {
		return nil, err
	}
	if review.Missing() {
		return nil, store.ErrRedactionMissing
	}
	current, err := s.approval(ctx, id)
	if err != nil {
		return nil, err
	}
	if approval == "" || approval != current || review.Changed() {
		return nil, push.ErrNotAsReviewed
	}
	outputs := make(map[string]string, len(review.Sessions))
	for _, state := range review.Sessions {
		if state.set.Digest(store.NoRedactionChoices) != state.review.ChoicesDigest {
			return nil, push.ErrNotAsReviewed
		}
		outputs[state.ID] = state.review.OutputDigest
	}
	if review.Undecided() > 0 {
		return nil, ErrUndecided
	}
	return outputs, nil
}
