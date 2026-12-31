package privacyreview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionreview"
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
}

// Decide saves answers and returns the review with them. Either every answer is
// saved or none is, apart from the texts for every transcript, which go to the
// settings first.
func (s *Service) Decide(ctx context.Context, id string, answers []Answer) (Review, error) {
	review, err := s.Open(ctx, id)
	if err != nil {
		return Review{}, err
	}
	rules, before, err := s.rules()
	if err != nil {
		return Review{}, err
	}
	type change struct{ chosen, takenBack []store.RedactionChoice }
	changes := map[string]*change{}
	var always []string
	for _, answer := range answers {
		if answer.SessionID == "" {
			answer.SessionID = id
		}
		at := slices.IndexFunc(review.Sessions, func(state SessionState) bool { return state.ID == answer.SessionID })
		if at < 0 {
			return Review{}, ErrNoItem
		}
		state := review.Sessions[at]
		facts, err := s.copyFacts(ctx, ingest.SessionID(state.ID), state.review, rules, before)
		if err != nil {
			return Review{}, err
		}
		chosen, takenBack, err := facts.choicesFor(state, answer)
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
			if slices.ContainsFunc(texts, facts.holdsPassword) {
				return Review{}, ErrPasswordAlways
			}
			if len(texts) == 0 || texts[0] == "" || s.opts.SaveAlways == nil {
				return Review{}, errors.New("this item has no text to redact in every transcript; nothing was changed")
			}
			always = append(always, texts...)
		}
		if changes[state.ID] == nil {
			changes[state.ID] = &change{}
		}
		changes[state.ID].chosen = append(changes[state.ID].chosen, chosen...)
		changes[state.ID].takenBack = append(changes[state.ID].takenBack, takenBack...)
	}
	for _, text := range always {
		if err := s.opts.SaveAlways(ctx, text); err != nil {
			return Review{}, err
		}
	}
	for _, state := range review.Sessions {
		if change := changes[state.ID]; change != nil {
			if err := s.db.SaveRedactionChoices(ctx, ingest.SessionID(state.ID), state.review.GenerationID, change.chosen, change.takenBack, s.nowMs()); err != nil {
				return Review{}, err
			}
		}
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

// holdsPassword reports whether a text is or holds a possible password of the
// session.
func (f *copyFacts) holdsPassword(text string) bool {
	return slices.ContainsFunc(f.items, func(item Item) bool {
		return item.Group == GroupPasswords && slices.ContainsFunc(item.texts, func(password string) bool { return redactchoice.Holds(text, password) })
	})
}

// choicesFor turns an answer into what is saved, and into the earlier answers
// about the same thing, which it replaces.
func (f *copyFacts) choicesFor(state SessionState, answer Answer) (chosen, takenBack []store.RedactionChoice, err error) {
	switch {
	case answer.ItemID != "":
		at := slices.IndexFunc(state.Items, func(item Item) bool { return item.ID == answer.ItemID })
		if at < 0 {
			return nil, nil, ErrNoItem
		}
		return f.choicesForItem(state.Items[at], answer.Decision)
	case answer.Text != "":
		if strings.TrimSpace(answer.Text) == "" {
			return nil, nil, ErrBlankText
		}
		for _, item := range state.Items {
			if item.Group == GroupPasswords && slices.Contains(item.texts, answer.Text) {
				return f.choicesForItem(item, answer.Decision)
			}
		}
		places := f.placesOf(answer.Text)
		if len(places) == 0 {
			return nil, nil, ErrTextNotFound
		}
		return f.choicesForItem(Item{Text: answer.Text, texts: []string{answer.Text}, Places: places}, answer.Decision)
	case answer.Turn != nil:
		item := Item{turn: true}
		for index, at := range f.positions {
			// A tool call is inside its turn, so the message itself is enough.
			if at.Turn == *answer.Turn && at.ToolCallID == "" {
				item.Places = append(item.Places, f.place(index))
			}
		}
		if len(item.Places) == 0 {
			return nil, nil, ErrNoItem
		}
		return f.choicesForItem(item, answer.Decision)
	case slices.Contains([]store.ChoiceKind{store.ChoiceAllImages, store.ChoiceInstructions, store.ChoiceMemory}, answer.All):
		if answer.All == store.ChoiceAllImages {
			// An answer about every image replaces the answers about single ones.
			for _, item := range f.items {
				if item.Image != nil {
					takenBack = append(takenBack, store.RedactionChoice{Kind: store.ChoiceImage, Decision: store.DecisionRedact, Image: item.Image.ID})
				}
			}
		}
		chosen, own := one(store.RedactionChoice{Kind: answer.All}, answer.Decision)
		return chosen, append(takenBack, own...), nil
	}
	return nil, nil, ErrNoItem
}

func one(choice store.RedactionChoice, decision *store.Decision) (chosen, takenBack []store.RedactionChoice) {
	if decision == nil {
		choice.Decision = store.DecisionRedact
		return nil, []store.RedactionChoice{choice}
	}
	choice.Decision = *decision
	return []store.RedactionChoice{choice}, nil
}

func (f *copyFacts) choicesForItem(item Item, decision *store.Decision) (chosen, takenBack []store.RedactionChoice, err error) {
	add := func(choice store.RedactionChoice, decision *store.Decision) {
		c, b := one(choice, decision)
		chosen, takenBack = append(chosen, c...), append(takenBack, b...)
	}
	switch {
	case item.lost != nil:
		if decision == nil {
			return nil, nil, nil // it is not answered yet
		}
		takenBack = append(takenBack, *item.lost)
		if *decision == store.DecisionRedact {
			for _, place := range item.Places {
				chosen = append(chosen, store.RedactionChoice{Kind: store.ChoiceTurn, Decision: *decision, EntryIndex: place.EntryIndex})
			}
		}
	case item.Image != nil:
		add(store.RedactionChoice{Kind: store.ChoiceImage, Image: item.Image.ID}, decision)
	case item.turn:
		for _, place := range item.Places {
			add(store.RedactionChoice{Kind: store.ChoiceTurn, EntryIndex: place.EntryIndex}, decision)
		}
	default:
		wholeMessage := false
		for _, text := range item.texts {
			findingID, entryIndex, found := f.locate(item, text)
			finding := store.RedactionChoice{Kind: store.ChoiceFinding, FindingID: findingID, EntryIndex: entryIndex}
			written := store.RedactionChoice{Kind: store.ChoiceText, Text: text, EntryIndex: store.NoEntryIndex}
			if found {
				written.EntryIndex = entryIndex
			}
			password := item.Group == GroupPasswords || f.holdsPassword(text)
			if password && !found {
				// It does not read like this in any message, for example because
				// the rules took a part of it out.
				wholeMessage = true
				continue
			}
			// An answer replaces every earlier one about the same text.
			add(written, nil)
			if found {
				add(finding, nil)
			}
			redacts := decision != nil && *decision == store.DecisionRedact
			switch {
			case decision == nil, redacts && item.Group == GroupRedacted:
				// The rules redact it by themselves.
			case found && (password || !redacts):
				// The place is saved and not the text. That is the only way for a
				// possible password.
				add(finding, decision)
			default:
				add(written, decision)
			}
		}
		if wholeMessage && len(item.Places) == 0 {
			return nil, nil, ErrNoPlace
		}
		if wholeMessage {
			for _, place := range item.Places {
				add(store.RedactionChoice{Kind: store.ChoiceTurn, EntryIndex: place.EntryIndex}, decision)
			}
		}
	}
	return chosen, takenBack, nil
}

// locate names the first place of a text as a finding in a stored entry.
func (f *copyFacts) locate(item Item, text string) (findingID string, entryIndex int, ok bool) {
	for _, place := range item.Places {
		for _, entry := range f.entries {
			if entry.EntryIndex != place.EntryIndex {
				continue
			}
			for _, field := range store.AllEntryFields {
				for _, form := range redactchoice.WrittenForms(text) {
					if at := strings.Index(field.Of(entry), form); at >= 0 {
						return findings.Finding{Span: findings.Span{Offset: at, Length: len(form)}, Rule: item.rule()}.ID(string(field)), entry.EntryIndex, true
					}
				}
			}
		}
	}
	return "", 0, false
}

// Suggest saves what an agent proposes to redact and returns how many
// suggestions are new. Nothing is redacted: only the person decides.
func (s *Service) Suggest(ctx context.Context, sessionID string, agent string, suggestions []store.RedactionSuggestion) (int, error) {
	id, err := ingest.NewSessionID(sessionID)
	if err != nil {
		return 0, err
	}
	review, err := s.db.SessionReview(ctx, id)
	if err != nil {
		return 0, err
	}
	rules, policyDigest, err := s.rules()
	if err != nil {
		return 0, err
	}
	facts, err := s.copyFacts(ctx, id, review, rules, policyDigest)
	if err != nil {
		return 0, err
	}
	suggestions = slices.Clone(suggestions)
	for i := range suggestions {
		suggestions[i].Agent = agent
		switch suggestion := suggestions[i]; suggestion.Kind {
		case store.SuggestText:
			if strings.TrimSpace(suggestion.Text) == "" {
				return 0, fmt.Errorf("suggestion %d: %w; nothing was saved", i+1, ErrBlankText)
			}
			if len(facts.placesOf(suggestion.Text)) == 0 {
				return 0, fmt.Errorf("suggestion %d: %w; copy the text exactly; nothing was saved", i+1, ErrTextNotFound)
			}
		case store.SuggestImage:
			if !slices.ContainsFunc(facts.items, func(item Item) bool { return item.Image != nil && item.Image.ID == suggestion.Image }) {
				return 0, fmt.Errorf("suggestion %d: this image is not in the session; nothing was saved", i+1)
			}
		}
	}
	return s.db.AddRedactionSuggestions(ctx, id, review.GenerationID, suggestions, s.nowMs())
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
		if err := s.db.SetReviewOutput(ctx, ingest.SessionID(state.ID), policyDigest, state.choices, output); err != nil {
			return Result{}, err
		}
		result.Sessions = append(result.Sessions, publication)
	}
	result.Approval, err = s.approval(ctx, id)
	return result, err
}

func (s *Service) build(ctx context.Context, id string, rules Rules) (*push.Publication, string, error) {
	reviewed, err := push.LoadReviewedCopy(ctx, s.db, id, true)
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
// Every publish by hand asks it.
func HoldUndecided(choices redactchoice.Set, publication *push.Publication) (string, error) {
	undecided, err := UndecidedPasswords(choices, publication)
	switch {
	case err != nil || undecided == 0:
		return "", err
	case undecided == 1:
		return "1 possible password is in it, and you have not decided to redact or leave in; " + ListPasswords(string(publication.Metadata.SessionID)), nil
	}
	return fmt.Sprintf("%d possible passwords are in it, and you have not decided to redact or leave in; %s", undecided, ListPasswords(string(publication.Metadata.SessionID))), nil
}

// ListPasswords says how to see where the possible passwords of a session are.
func ListPasswords(sessionID string) string {
	return fmt.Sprintf("list with `peasant sessions review --session %s --details`", sessionID)
}

// UndecidedPasswords counts the possible passwords in a publication that the
// person did not leave in. One they redacted is not in it any more.
func UndecidedPasswords(choices redactchoice.Set, publication *push.Publication) (int, error) {
	check, err := privacycheck.Read(string(publication.Metadata.SessionID), publication, nil)
	if err != nil {
		return 0, err
	}
	undecided := 0
	for _, finding := range check.Findings {
		if finding.Advisory || !groupOf(privacycheck.DecisionOf(finding)).Blocks() {
			continue
		}
		missing := slices.ContainsFunc(finding.Texts, func(text string) bool { return !choices.Leaves(text, finding.Rule) })
		if len(finding.Texts) == 0 {
			missing = slices.ContainsFunc(finding.Places, func(place sessionreview.Place) bool { return !slices.Contains(choices.KeepTurns, place.EntryIndex) })
		}
		if missing {
			undecided++
		}
	}
	return undecided, nil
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
	if review.Lost() {
		return nil, store.ErrChoiceWithoutEntry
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
		if state.choices != state.review.ChoicesDigest {
			return nil, push.ErrNotAsReviewed
		}
		outputs[state.ID] = state.review.OutputDigest
	}
	if review.Undecided() > 0 {
		return nil, ErrUndecided
	}
	return outputs, nil
}
